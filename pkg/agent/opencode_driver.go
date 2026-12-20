/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/agent/oai"
)

const (
	openCodeProviderID          = "meitheal"
	openCodeStartupTimeout      = 15 * time.Second
	defaultLiveProgressInterval = 5 * time.Second
	defaultDecisionPollInterval = 2 * time.Second
	openCodePolicyDenyUnlisted  = "deny-unlisted"
	openCodePolicyAsk           = "ask"
)

// executeAgentLoop dispatches through the pluggable RunnerRegistry based on
// effectiveRuntime(task, agent) (task/board override -> Agent.spec.runtime ->
// native).
func (e *NativeAgentLoopExecutor) executeAgentLoop(
	ctx context.Context,
	task *meithealv1alpha1.AgenticTask,
	agent *meithealv1alpha1.Agent,
	endpoint providerEndpoint,
	workspace, userPrompt string,
	loop *Loop,
	cfg LoopConfig,
	log logr.Logger,
) (*LoopResult, error) {
	reg := e.Runners
	if reg == nil {
		reg = NewRunnerRegistry(nativeLoopRunner{}, openCodeRunner{exec: e})
	}
	runner, err := reg.Resolve(effectiveRuntime(task, agent))
	if err != nil {
		return nil, err
	}
	return runner.Run(ctx, RunnerRequest{
		Task:       task,
		Agent:      agent,
		Endpoint:   endpoint,
		Workspace:  workspace,
		UserPrompt: userPrompt,
		Loop:       loop,
		LoopConfig: cfg,
		Log:        log,
	})
}

// OpenCodeDriver drives a loopback `opencode serve` process over its HTTP/SSE
// API for one AgenticTask. It owns explicit /agent and /model selection,
// deny-by-default permission evaluation, throttled AgenticTask LiveProgress
// updates, live TurnStream turn/progress callbacks, universal VerifyTerminal
// gate retries, and Decision-backed form.created relays.
type OpenCodeDriver struct {
	// Client writes Decision CRs and LiveProgress status patches. Optional in
	// standalone unit tests that do not exercise Kubernetes relays.
	Client client.Client

	// HTTPClient performs requests to opencode serve. Defaults to a client
	// with no overall timeout so SSE streams stay open for long runs.
	HTTPClient *http.Client

	// ServerURL overrides spawning a local `opencode serve` binary, pointing
	// the driver directly at an already-running server (used by wire-contract
	// tests).
	ServerURL string

	// OpenCodeBin optionally overrides the default "opencode" binary path when
	// Agent.spec.openCode.binaryPath is unset (for example "/meitheal-bin/opencode"
	// injected into a repo-owned dev container).
	OpenCodeBin string

	// OnTurn streams completed OpenCode messages (thoughts, tool calls, tool
	// outputs) to Meitheal's live TurnStream server.
	OnTurn func(turn int, msgs []oai.Message)

	// OnProgress emits live decoding/token heartbeat updates to TurnStream.
	OnProgress func(turn int, progress oai.Progress)

	// VerifyTerminal runs Meitheal's universal terminal verification gates
	// (ownedFiles scope, git hygiene, repo check hook) when OpenCode settles
	// on session.idle; failures are fed back into the same session up to
	// MaxVerifyRetries times.
	VerifyTerminal TerminalVerifier

	// MaxVerifyRetries caps how many gate-failure fix messages are sent back
	// to OpenCode before terminating with INCOMPLETE (CODER-GATE-FAILED).
	MaxVerifyRetries int

	// LiveProgressInterval throttles AgenticTask.status.liveProgress patches.
	// Defaults to 5s.
	LiveProgressInterval time.Duration

	// DecisionPollInterval controls how often the driver checks a parked
	// Decision CR for a human resolution. Defaults to 2s.
	DecisionPollInterval time.Duration
}

func (d *OpenCodeDriver) httpClient() *http.Client {
	if d.HTTPClient != nil {
		return d.HTTPClient
	}
	return &http.Client{}
}

func (d *OpenCodeDriver) progressInterval() time.Duration {
	if d.LiveProgressInterval > 0 {
		return d.LiveProgressInterval
	}
	return defaultLiveProgressInterval
}

func (d *OpenCodeDriver) decisionPollInterval() time.Duration {
	if d.DecisionPollInterval > 0 {
		return d.DecisionPollInterval
	}
	return defaultDecisionPollInterval
}

// Run executes userPrompt inside workspace against endpoint via `opencode serve`
// and returns a LoopResult compatible with NativeAgentLoopExecutor's post-loop
// guards, transcript writer, and planner/coder finalizers.
func (d *OpenCodeDriver) Run(
	ctx context.Context,
	task *meithealv1alpha1.AgenticTask,
	agent *meithealv1alpha1.Agent,
	endpoint providerEndpoint,
	workspace, userPrompt string,
	log logr.Logger,
) (*LoopResult, error) {
	oc := agent.Spec.OpenCode
	if oc == nil {
		// Allow board/task-level runtime override to opencode-serve without
		// requiring every Agent CR to duplicate openCode defaults.
		defaultProfile := "build"
		if agent.Spec.Role == meithealv1alpha1.AgentRolePlanner || agent.Spec.Role == meithealv1alpha1.AgentRoleReviewer {
			defaultProfile = "plan"
		}
		oc = &meithealv1alpha1.OpenCodeSpec{AgentProfile: defaultProfile}
	} else if strings.TrimSpace(oc.AgentProfile) == "" {
		return nil, fmt.Errorf("opencode-serve runtime requires spec.openCode.agentProfile")
	}

	modelID := strings.TrimSpace(oc.ModelAlias)
	if modelID == "" {
		modelID = strings.TrimSpace(endpoint.modelName)
	}
	if modelID == "" {
		modelID = strings.TrimSpace(agent.Spec.Model)
	}

	baseURL := strings.TrimRight(d.ServerURL, "/")
	if baseURL == "" {
		procURL, cleanup, err := d.spawnServer(ctx, agent, oc, endpoint, modelID, workspace, log)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		baseURL = procURL
	}

	return d.driveSession(ctx, baseURL, task, agent, oc, modelID, workspace, userPrompt, log)
}

func (d *OpenCodeDriver) spawnServer(
	ctx context.Context,
	agent *meithealv1alpha1.Agent,
	oc *meithealv1alpha1.OpenCodeSpec,
	endpoint providerEndpoint,
	modelID, workspace string,
	log logr.Logger,
) (string, func(), error) {
	bin := strings.TrimSpace(oc.BinaryPath)
	if bin == "" {
		bin = strings.TrimSpace(d.OpenCodeBin)
	}
	if bin == "" {
		bin = "opencode"
	}
	if oc.ExpectedVersion != "" {
		out, err := exec.CommandContext(ctx, bin, "--version").CombinedOutput()
		if err != nil {
			return "", nil, fmt.Errorf("check opencode version (%s --version): %w: %s",
				bin, err, strings.TrimSpace(string(out)))
		}
		if !strings.Contains(string(out), oc.ExpectedVersion) {
			return "", nil, fmt.Errorf("opencode version mismatch: want %q, got %q",
				oc.ExpectedVersion, strings.TrimSpace(string(out)))
		}
	}

	cfgDir, cfgPath, err := writeOpenCodeConfig(agent.Spec.Provider, endpoint, modelID)
	if err != nil {
		return "", nil, err
	}

	port, err := pickLoopbackPort()
	if err != nil {
		_ = os.RemoveAll(cfgDir)
		return "", nil, err
	}

	cmd := exec.CommandContext(ctx, bin, "serve", "--hostname", "127.0.0.1", "--port", fmt.Sprintf("%d", port))
	cmd.Dir = workspace
	cmd.Env = append(os.Environ(),
		"OPENCODE_CONFIG="+cfgPath,
		"XDG_CONFIG_HOME="+cfgDir,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(cfgDir)
		return "", nil, fmt.Errorf("start opencode serve: %w", err)
	}

	cleanup := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		_ = os.RemoveAll(cfgDir)
	}

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	if err := d.waitForHealth(ctx, baseURL); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("opencode serve did not become healthy: %w (stderr: %s)",
			err, strings.TrimSpace(stderr.String()))
	}
	log.V(1).Info("opencode serve ready", "url", baseURL, "profile", oc.AgentProfile)
	return baseURL, cleanup, nil
}

func writeOpenCodeConfig(
	provider meithealv1alpha1.AgentProvider,
	endpoint providerEndpoint,
	modelID string,
) (string, string, error) {
	dir, err := os.MkdirTemp("", "meitheal-opencode-*")
	if err != nil {
		return "", "", fmt.Errorf("create opencode temp config dir: %w", err)
	}
	opts := map[string]any{
		"baseURL": endpoint.baseURL,
	}
	if endpoint.apiKey != "" {
		opts["apiKey"] = endpoint.apiKey
	}
	if endpoint.authHeader != "" {
		opts["headers"] = map[string]string{
			"Authorization": endpoint.authHeader,
		}
	}
	npmPkg := "@ai-sdk/openai-compatible"
	if provider == meithealv1alpha1.AgentProviderAnthropic {
		npmPkg = "@ai-sdk/anthropic"
	}
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{
			openCodeProviderID: map[string]any{
				"npm":     npmPkg,
				"name":    "Meitheal Gateway",
				"options": opts,
				"models": map[string]any{
					modelID: map[string]any{"name": modelID},
				},
			},
		},
		"model": openCodeProviderID + "/" + modelID,
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", "", fmt.Errorf("marshal opencode config: %w", err)
	}
	cfgPath := filepath.Join(dir, "opencode.json")
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", "", fmt.Errorf("write opencode config: %w", err)
	}
	return dir, cfgPath, nil
}

func pickLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("allocate loopback port: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func (d *OpenCodeDriver) waitForHealth(ctx context.Context, baseURL string) error {
	deadline := time.Now().Add(openCodeStartupTimeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, path := range []string{"/api/health", "/health"} {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
			if err != nil {
				continue
			}
			resp, err := d.httpClient().Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					return nil
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("timed out after %s", openCodeStartupTimeout)
}

type sseEnvelope struct {
	Type       string          `json:"type"`
	SessionID  string          `json:"sessionID,omitempty"`
	Properties json.RawMessage `json:"properties,omitempty"`
}

func (d *OpenCodeDriver) driveSession(
	ctx context.Context,
	baseURL string,
	task *meithealv1alpha1.AgenticTask,
	agent *meithealv1alpha1.Agent,
	oc *meithealv1alpha1.OpenCodeSpec,
	modelID, workspace, userPrompt string,
	log logr.Logger,
) (*LoopResult, error) {
	// 1. Create fresh session and guarantee teardown.
	sessionID, err := d.createSession(ctx, baseURL)
	if err != nil {
		return nil, err
	}
	defer func() {
		delCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = d.deleteSession(delCtx, baseURL, sessionID)
	}()

	// 2. Explicitly select agent profile and model (never rely on server defaults).
	if err := d.postJSON(ctx, baseURL+"/api/session/"+sessionID+"/agent",
		map[string]any{"agent": oc.AgentProfile}); err != nil {
		return nil, fmt.Errorf("select opencode agent %q: %w", oc.AgentProfile, err)
	}
	if modelID != "" {
		if err := d.postJSON(ctx, baseURL+"/api/session/"+sessionID+"/model",
			map[string]any{"providerID": openCodeProviderID, "modelID": modelID}); err != nil {
			return nil, fmt.Errorf("select opencode model %q: %w", modelID, err)
		}
	}

	// 3. Connect SSE stream BEFORE posting the prompt so zero events race.
	sseCtx, cancelSSE := context.WithCancel(ctx)
	defer cancelSSE()
	events, sseErrs, err := d.openEventStream(sseCtx, baseURL)
	if err != nil {
		return nil, err
	}

	// 4. Dispatch the task prompt.
	if err := d.postJSON(ctx, baseURL+"/api/session/"+sessionID+"/message", map[string]any{
		"parts": []map[string]any{{"type": "text", "text": userPrompt}},
	}); err != nil {
		return nil, fmt.Errorf("send opencode prompt: %w", err)
	}

	// 5. Consume events until session.idle, session.error, or cancellation.
	state := &openCodeRunState{
		sessionID: sessionID,
		transcript: []oai.Message{
			{Role: "user", Content: userPrompt},
		},
	}
	return d.consumeEvents(ctx, baseURL, task, agent, oc, workspace, state, events, sseErrs, log)
}

type openCodeRunState struct {
	sessionID        string
	turns            int32
	outputTokens     int64
	lastTool         string
	lastProgress     time.Time
	finalText        strings.Builder
	reasoningBuf     strings.Builder
	transcript       []oai.Message
	emittedToolCalls map[string]bool
	verifyAttempts   int
	gateFailed       bool
	gateOutput       string
	formSeq          int
}

func (d *OpenCodeDriver) consumeEvents(
	ctx context.Context,
	baseURL string,
	task *meithealv1alpha1.AgenticTask,
	agent *meithealv1alpha1.Agent,
	oc *meithealv1alpha1.OpenCodeSpec,
	workspace string,
	st *openCodeRunState,
	events <-chan sseEnvelope,
	sseErrs <-chan error,
	log logr.Logger,
) (*LoopResult, error) {
	for {
		select {
		case <-ctx.Done():
			return st.toLoopResult("INCOMPLETE", "context cancelled: "+ctx.Err().Error()), ctx.Err()
		case err, ok := <-sseErrs:
			if ok && err != nil {
				return st.toLoopResult("INCOMPLETE", err.Error()), err
			}
		case ev, ok := <-events:
			if !ok {
				return st.toLoopResult("GO", strings.TrimSpace(st.finalText.String())), nil
			}
			if !eventMatchesSession(ev, st.sessionID) {
				continue
			}
			done, verdict, summary, err := d.handleEvent(ctx, baseURL, task, agent, oc, workspace, st, ev, log)
			if err != nil {
				return st.toLoopResult("INCOMPLETE", err.Error()), err
			}
			if done {
				return st.toLoopResult(verdict, summary), nil
			}
		}
	}
}

func (st *openCodeRunState) toLoopResult(verdict, summary string) *LoopResult {
	turns := int(st.turns)
	if turns == 0 {
		turns = 1
	}
	if summary != "" {
		st.transcript = append(st.transcript, oai.Message{Role: "assistant", Content: summary})
	}
	extra := map[string]any{
		"runtime":      string(meithealv1alpha1.ExecutorRuntimeOpenCodeServe),
		"outputTokens": st.outputTokens,
	}
	if st.gateFailed {
		extra["outcome"] = "CODER-GATE-FAILED"
		extra["gateAttempts"] = st.verifyAttempts
		extra["gateOutput"] = st.gateOutput
	}
	return &LoopResult{
		Transcript: st.transcript,
		Turns:      turns,
		Terminal: &ToolResult{
			Verdict: verdict,
			Summary: summary,
			Extra:   extra,
		},
	}
}

func eventMatchesSession(ev sseEnvelope, sessionID string) bool {
	if ev.SessionID != "" {
		return ev.SessionID == sessionID
	}
	if len(ev.Properties) == 0 {
		return true
	}
	var probe struct {
		SessionID string `json:"sessionID"`
	}
	if json.Unmarshal(ev.Properties, &probe) == nil && probe.SessionID != "" {
		return probe.SessionID == sessionID
	}
	return true
}

func (d *OpenCodeDriver) handleEvent(
	ctx context.Context,
	baseURL string,
	task *meithealv1alpha1.AgenticTask,
	agent *meithealv1alpha1.Agent,
	oc *meithealv1alpha1.OpenCodeSpec,
	workspace string,
	st *openCodeRunState,
	ev sseEnvelope,
	log logr.Logger,
) (done bool, verdict, summary string, err error) {
	switch ev.Type {
	case "permission.asked", "permission.updated":
		return false, "", "", d.handlePermission(ctx, baseURL, task, agent, oc, workspace, st, ev.Properties, log)

	case "form.created":
		return false, "", "", d.handleFormCreated(ctx, baseURL, task, st, ev.Properties, log)

	case "message.part.updated":
		d.handlePartUpdated(ctx, task, st, ev.Properties)
		return false, "", "", nil

	case "message.updated":
		var msg struct {
			Info struct {
				Role   string `json:"role"`
				Tokens struct {
					Output int64 `json:"output"`
				} `json:"tokens"`
			} `json:"info"`
		}
		if json.Unmarshal(ev.Properties, &msg) == nil && msg.Info.Role == "assistant" {
			st.turns++
			st.outputTokens += msg.Info.Tokens.Output
			if d.OnProgress != nil {
				d.OnProgress(int(st.turns), oai.Progress{Tokens: int(st.outputTokens)})
			}
			d.maybePatchLiveProgress(ctx, task, st, nil, false)
		}
		return false, "", "", nil

	case "session.idle":
		return d.handleSessionIdle(ctx, baseURL, task, st, log)

	case "session.error":
		var se struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(ev.Properties, &se)
		msg := strings.TrimSpace(se.Error)
		if msg == "" {
			msg = "opencode session error"
		}
		return true, "INCOMPLETE", msg, nil
	}
	return false, "", "", nil
}

func (d *OpenCodeDriver) handlePartUpdated(
	ctx context.Context,
	task *meithealv1alpha1.AgenticTask,
	st *openCodeRunState,
	raw json.RawMessage,
) {
	var part struct {
		Part struct {
			ID     string `json:"id"`
			CallID string `json:"callID"`
			Type   string `json:"type"`
			Text   string `json:"text"`
			Tool   string `json:"tool"`
			State  struct {
				Status string          `json:"status"`
				Input  json.RawMessage `json:"input"`
				Output string          `json:"output"`
				Error  string          `json:"error"`
			} `json:"state"`
		} `json:"part"`
		Delta string `json:"delta"`
	}
	if json.Unmarshal(raw, &part) == nil {
		switch part.Part.Type {
		case "text":
			if part.Delta != "" {
				st.finalText.WriteString(part.Delta)
			} else if part.Part.Text != "" {
				st.finalText.Reset()
				st.finalText.WriteString(part.Part.Text)
			}
		case "reasoning":
			if part.Delta != "" {
				st.reasoningBuf.WriteString(part.Delta)
			} else if part.Part.Text != "" {
				st.reasoningBuf.Reset()
				st.reasoningBuf.WriteString(part.Part.Text)
			}
		case "tool":
			if part.Part.Tool != "" {
				st.lastTool = part.Part.Tool
			}
			d.recordCompletedOpenCodeTool(st, part.Part.ID, part.Part.CallID, part.Part.Tool,
				part.Part.State.Status, part.Part.State.Input, part.Part.State.Output, part.Part.State.Error)
		}
	}
	if d.OnProgress != nil {
		d.OnProgress(int(st.turns), oai.Progress{Tokens: int(st.outputTokens)})
	}
	d.maybePatchLiveProgress(ctx, task, st, nil, false)
}

func (d *OpenCodeDriver) recordCompletedOpenCodeTool(
	st *openCodeRunState,
	partID, callID, toolName, status string,
	input json.RawMessage,
	output, errText string,
) {
	callKey := callID
	if callKey == "" {
		callKey = partID
	}
	stLower := strings.ToLower(strings.TrimSpace(status))
	if callKey == "" || (stLower != "completed" && stLower != "error") {
		return
	}
	if st.emittedToolCalls == nil {
		st.emittedToolCalls = map[string]bool{}
	}
	if st.emittedToolCalls[callKey] {
		return
	}
	st.emittedToolCalls[callKey] = true
	args := string(input)
	if args == "" {
		args = "{}"
	}
	toolOut := output
	if errText != "" {
		if toolOut != "" {
			toolOut += "\n"
		}
		toolOut += errText
	}
	turnMsgs := []oai.Message{
		{
			Role:    "assistant",
			Content: strings.TrimSpace(st.reasoningBuf.String()),
			ToolCalls: []oai.ToolCall{{
				ID:   callKey,
				Type: "function",
				Function: oai.ToolCallFunction{
					Name:      toolName,
					Arguments: args,
				},
			}},
		},
		{
			Role:       "tool",
			Name:       toolName,
			ToolCallID: callKey,
			Content:    toolOut,
		},
	}
	st.reasoningBuf.Reset()
	st.transcript = append(st.transcript, turnMsgs...)
	if d.OnTurn != nil {
		turnNum := int(st.turns)
		if turnNum == 0 {
			turnNum = 1
		}
		d.OnTurn(turnNum, turnMsgs)
	}
}

func (d *OpenCodeDriver) handleSessionIdle(
	ctx context.Context,
	baseURL string,
	task *meithealv1alpha1.AgenticTask,
	st *openCodeRunState,
	log logr.Logger,
) (done bool, verdict, summary string, err error) {
	summary = strings.TrimSpace(st.finalText.String())
	if d.VerifyTerminal != nil {
		pass, feedback, verr := d.VerifyTerminal(ctx, &ToolResult{Verdict: "GO", Summary: summary}, st.transcript)
		if verr == nil && !pass {
			st.verifyAttempts++
			st.gateOutput = feedback
			maxRetries := d.MaxVerifyRetries
			if maxRetries <= 0 {
				maxRetries = coderGateMaxRetries
			}
			if st.verifyAttempts <= maxRetries {
				log.Info("opencode universal gate failed; sending feedback back to session",
					"attempt", st.verifyAttempts, "maxRetries", maxRetries)
				st.finalText.Reset()
				feedbackMsg := oai.Message{Role: "user", Content: feedback}
				st.transcript = append(st.transcript, feedbackMsg)
				if d.OnTurn != nil {
					d.OnTurn(int(st.turns)+1, []oai.Message{feedbackMsg})
				}
				msgURL := baseURL + "/api/session/" + st.sessionID + "/message"
				if perr := d.postJSON(ctx, msgURL, map[string]any{
					"parts": []map[string]any{{"type": "text", "text": feedback}},
				}); perr != nil {
					return false, "", "", fmt.Errorf("send gate feedback to opencode: %w", perr)
				}
				return false, "", "", nil
			}
			st.gateFailed = true
			d.maybePatchLiveProgress(ctx, task, st, nil, true)
			return true, "INCOMPLETE",
				fmt.Sprintf("verification gate did not pass after %d fix attempt(s); not landing a failing GO",
					maxRetries), nil
		}
	}
	if summary != "" && d.OnTurn != nil {
		d.OnTurn(int(st.turns)+1, []oai.Message{{Role: "assistant", Content: summary}})
	}
	d.maybePatchLiveProgress(ctx, task, st, nil, true)
	return true, "GO", summary, nil
}

type openCodePermissionReq struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Tool     string `json:"tool"`
	Title    string `json:"title"`
	Pattern  string `json:"pattern"`
	Metadata struct {
		Path string `json:"path"`
	} `json:"metadata"`
}

func (d *OpenCodeDriver) handlePermission(
	ctx context.Context,
	baseURL string,
	task *meithealv1alpha1.AgenticTask,
	agent *meithealv1alpha1.Agent,
	oc *meithealv1alpha1.OpenCodeSpec,
	workspace string,
	st *openCodeRunState,
	raw json.RawMessage,
	log logr.Logger,
) error {
	var req openCodePermissionReq
	if err := json.Unmarshal(raw, &req); err != nil || req.ID == "" {
		return nil
	}
	policy := oc.PermissionPolicy
	if policy == "" {
		policy = openCodePolicyDenyUnlisted
	}

	reply := "reject"
	if policy == openCodePolicyAsk {
		answer, err := d.parkAndWaitDecision(ctx, task, st,
			fmt.Sprintf("Approve opencode permission (%s): %s", req.toolName(), req.Title),
			map[string]string{
				"permissionID": req.ID,
				"permission":   string(raw),
			},
			[]string{"allow", "deny"},
		)
		if err != nil {
			return err
		}
		if answer.Answer == "allow" {
			reply = "once"
		}
	} else if evaluateOpenCodePermission(agent.Spec.Tools, workspace, req) {
		reply = "once"
	}

	log.V(1).Info("replied to opencode permission", "id", req.ID, "tool", req.toolName(), "reply", reply)
	url := fmt.Sprintf("%s/api/session/%s/permissions/%s", baseURL, st.sessionID, req.ID)
	return d.postJSON(ctx, url, map[string]any{"response": reply})
}

func (r openCodePermissionReq) toolName() string {
	if r.Tool != "" {
		return r.Tool
	}
	return r.Type
}

// evaluateOpenCodePermission enforces deny-by-default permission evaluation:
// only tools explicitly mapped in Agent.spec.tools are eligible, and any
// referenced path must resolve strictly inside workspace without touching .git.
func evaluateOpenCodePermission(allowedTools []string, workspace string, req openCodePermissionReq) bool {
	allowed := make(map[string]bool, len(allowedTools))
	for _, t := range allowedTools {
		allowed[t] = true
	}

	tool := strings.ToLower(strings.TrimSpace(req.toolName()))
	var permitted bool
	switch tool {
	case "read", "read_file", "grep", "glob", "list", "ls":
		permitted = allowed["read_file"] || allowed["grep"] || allowed["glob"] || allowed["list_files"]
	case "edit", "write", "write_file", "str_replace", "patch":
		permitted = allowed["write_file"] || allowed["str_replace"]
	case "bash", "shell":
		permitted = allowed["bash"]
	default:
		// Unlisted or external/network permission kinds are always denied.
		return false
	}
	if !permitted {
		return false
	}

	// Verify path confinement when a path or pattern is present.
	for _, candidate := range []string{req.Metadata.Path, req.Pattern} {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		if tool == "bash" || tool == "shell" {
			// Reject shell patterns referencing parent traversal or .git directly.
			if strings.Contains(candidate, "..") || strings.Contains(candidate, "/.git") {
				return false
			}
			continue
		}
		if !isPathWithinWorkspace(workspace, candidate) {
			return false
		}
	}
	return true
}

func isPathWithinWorkspace(workspace, target string) bool {
	if strings.ContainsRune(target, 0) {
		return false
	}
	absRoot, err := filepath.Abs(workspace)
	if err != nil {
		return false
	}
	resolved := target
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(absRoot, resolved)
	}
	absTarget, err := filepath.Abs(resolved)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == ".git" {
			return false
		}
	}
	return true
}

type openCodeFormEvent struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Options []string `json:"options,omitempty"`
}

func (d *OpenCodeDriver) handleFormCreated(
	ctx context.Context,
	baseURL string,
	task *meithealv1alpha1.AgenticTask,
	st *openCodeRunState,
	raw json.RawMessage,
	log logr.Logger,
) error {
	var form openCodeFormEvent
	if err := json.Unmarshal(raw, &form); err != nil || form.ID == "" {
		return nil
	}
	summary := strings.TrimSpace(form.Title)
	if summary == "" {
		summary = fmt.Sprintf("opencode question (%s)", form.ID)
	}

	res, err := d.parkAndWaitDecision(ctx, task, st, summary, map[string]string{
		"formID":     form.ID,
		"formSchema": string(raw),
	}, form.Options)
	if err != nil {
		return err
	}

	log.V(1).Info("relaying human decision to opencode form", "formID", form.ID, "answer", res.Answer)
	url := fmt.Sprintf("%s/api/session/%s/form", baseURL, st.sessionID)
	return d.postJSON(ctx, url, map[string]any{
		"formID": form.ID,
		"answer": res.Answer,
		"note":   res.Note,
	})
}

func (d *OpenCodeDriver) parkAndWaitDecision(
	ctx context.Context,
	task *meithealv1alpha1.AgenticTask,
	st *openCodeRunState,
	summary string,
	evidence map[string]string,
	options []string,
) (*meithealv1alpha1.DecisionResolution, error) {
	if d.Client == nil {
		return nil, fmt.Errorf("opencode form/decision requires Kubernetes client to park Decision CR")
	}
	st.formSeq++
	decName := fmt.Sprintf("%s-form-%d", task.Name, st.formSeq)

	var wlRef *corev1.LocalObjectReference
	if wlName := workloadOwnerName(task); wlName != "" {
		wlRef = &corev1.LocalObjectReference{Name: wlName}
	}
	labels := map[string]string{}
	if wlRef != nil {
		labels["meitheal.dev/workload"] = wlRef.Name
	}

	dec := &meithealv1alpha1.Decision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      decName,
			Namespace: task.Namespace,
			Labels:    labels,
		},
		Spec: meithealv1alpha1.DecisionSpec{
			WorkloadRef: wlRef,
			TaskRef:     &corev1.LocalObjectReference{Name: task.Name},
			Repo:        task.Spec.Payload.Repo,
			Issue:       task.Spec.Payload.Issue,
			Stage:       string(task.Spec.Kind),
			Kind:        meithealv1alpha1.DecisionKindOpenCodeForm,
			Summary:     summary,
			Evidence:    evidence,
			Options:     options,
		},
	}
	if err := d.Client.Create(ctx, dec); err != nil {
		return nil, fmt.Errorf("create opencode-form Decision %s: %w", decName, err)
	}

	d.maybePatchLiveProgress(ctx, task, st, &corev1.LocalObjectReference{Name: decName}, true)
	defer d.maybePatchLiveProgress(ctx, task, st, nil, true)

	ticker := time.NewTicker(d.decisionPollInterval())
	defer ticker.Stop()

	key := types.NamespacedName{Namespace: task.Namespace, Name: decName}
	for {
		var cur meithealv1alpha1.Decision
		if err := d.Client.Get(ctx, key, &cur); err == nil && cur.Spec.Resolution != nil {
			res := cur.Spec.Resolution.DeepCopy()
			patch := client.MergeFrom(cur.DeepCopy())
			now := metav1.Now()
			cur.Status.Phase = meithealv1alpha1.DecisionPhaseApplied
			cur.Status.AppliedAt = &now
			_ = d.Client.Status().Patch(ctx, &cur, patch)
			return res, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (d *OpenCodeDriver) maybePatchLiveProgress(
	ctx context.Context,
	task *meithealv1alpha1.AgenticTask,
	st *openCodeRunState,
	waitingRef *corev1.LocalObjectReference,
	force bool,
) {
	if d.Client == nil || task == nil || task.Name == "" {
		return
	}
	now := time.Now()
	if !force && !st.lastProgress.IsZero() && now.Sub(st.lastProgress) < d.progressInterval() {
		return
	}
	st.lastProgress = now

	var cur meithealv1alpha1.AgenticTask
	key := types.NamespacedName{Namespace: task.Namespace, Name: task.Name}
	if err := d.Client.Get(ctx, key, &cur); err != nil {
		return
	}
	patch := client.MergeFrom(cur.DeepCopy())
	ts := metav1.NewTime(now.UTC())
	cur.Status.LiveProgress = &meithealv1alpha1.TaskLiveProgress{
		CurrentTurn:        st.turns,
		OutputTokens:       st.outputTokens,
		LastTool:           st.lastTool,
		LastEventAt:        &ts,
		WaitingDecisionRef: waitingRef,
	}
	_ = d.Client.Status().Patch(ctx, &cur, patch)
}

func (d *OpenCodeDriver) createSession(ctx context.Context, baseURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/session", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("create opencode session: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("create opencode session: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID == "" {
		return "", fmt.Errorf("create opencode session: missing id in %q", string(body))
	}
	return out.ID, nil
}

func (d *OpenCodeDriver) deleteSession(ctx context.Context, baseURL, sessionID string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, baseURL+"/api/session/"+sessionID, nil)
	if err != nil {
		return err
	}
	resp, err := d.httpClient().Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (d *OpenCodeDriver) postJSON(ctx context.Context, url string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("POST %s: HTTP %d: %s", url, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (d *OpenCodeDriver) openEventStream(
	ctx context.Context, baseURL string,
) (<-chan sseEnvelope, <-chan error, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/event", nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	//nolint:bodyclose // closed by the SSE reader goroutine below on EOF or ctx cancel.
	resp, err := d.httpClient().Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("open opencode SSE stream: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, nil, fmt.Errorf("open opencode SSE stream: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	events := make(chan sseEnvelope, 32)
	errs := make(chan error, 1)
	go func() {
		defer close(events)
		defer close(errs)
		defer func() { _ = resp.Body.Close() }()

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		var dataLines []string
		flush := func() {
			if len(dataLines) == 0 {
				return
			}
			raw := strings.Join(dataLines, "\n")
			dataLines = dataLines[:0]
			var ev sseEnvelope
			if json.Unmarshal([]byte(raw), &ev) == nil && ev.Type != "" {
				select {
				case events <- ev:
				case <-ctx.Done():
				}
			}
		}
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				flush()
				continue
			}
			if data, ok := strings.CutPrefix(line, "data:"); ok {
				dataLines = append(dataLines, strings.TrimSpace(data))
			}
		}
		flush()
		if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
			errs <- err
		}
	}()
	return events, errs, nil
}
