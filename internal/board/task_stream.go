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

package board

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	meithealagent "github.com/defilantech/meitheal/pkg/agent"
	"github.com/defilantech/meitheal/pkg/agent/oai"
	"github.com/defilantech/meitheal/pkg/audit"
)

const (
	defaultTurnStreamPort   = 8082
	maxTaskStreamViewers    = 10
	taskStreamPollInterval  = 2 * time.Second
	taskStreamDialTimeout   = 3 * time.Second
	taskStreamKeepaliveTick = 25 * time.Second
)

type taskStreamMeta struct {
	Name          string `json:"name"`
	Namespace     string `json:"namespace"`
	Kind          string `json:"kind"`
	Phase         string `json:"phase"`
	Verdict       string `json:"verdict,omitempty"`
	AgentRef      string `json:"agentRef,omitempty"`
	Role          string `json:"role,omitempty"`
	Model         string `json:"model,omitempty"`
	AssignedNode  string `json:"assignedNode,omitempty"`
	Mode          string `json:"mode"`
	Message       string `json:"message,omitempty"`
	StartedAt     string `json:"startedAt,omitempty"`
	TranscriptRef string `json:"transcriptRef,omitempty"`
}

type taskStreamDone struct {
	Phase         string `json:"phase"`
	Verdict       string `json:"verdict,omitempty"`
	Summary       string `json:"summary,omitempty"`
	TranscriptRef string `json:"transcriptRef,omitempty"`
	TurnCount     int    `json:"turnCount,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
}

func (s *Server) acquireTaskViewer(taskName string) bool {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if s.taskViewers == nil {
		s.taskViewers = make(map[string]int)
	}
	limit := s.MaxTaskStreamViewers
	if limit <= 0 {
		limit = maxTaskStreamViewers
	}
	if s.taskViewers[taskName] >= limit {
		return false
	}
	s.taskViewers[taskName]++
	return true
}

func (s *Server) releaseTaskViewer(taskName string) {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if s.taskViewers == nil {
		return
	}
	if s.taskViewers[taskName] <= 1 {
		delete(s.taskViewers, taskName)
		return
	}
	s.taskViewers[taskName]--
}

func (s *Server) apiReader() client.Reader {
	if s.DirectReader != nil {
		return s.DirectReader
	}
	return s.Store.Client
}

func (s *Server) handleTaskStream(w http.ResponseWriter, r *http.Request) {
	taskName := strings.TrimSpace(r.PathValue("name"))
	if taskName == "" {
		writeJSONError(w, http.StatusBadRequest, "task name is required")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	var task meithealv1alpha1.AgenticTask
	key := types.NamespacedName{Namespace: s.Store.Namespace, Name: taskName}
	if err := s.Store.Client.Get(r.Context(), key, &task); err != nil {
		if apierrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "task not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if !s.acquireTaskViewer(task.Name) {
		writeJSONError(w, http.StatusTooManyRequests, "too many concurrent viewers for this task")
		return
	}
	defer s.releaseTaskViewer(task.Name)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	meta := s.buildTaskStreamMeta(r.Context(), &task)

	if isTerminalTaskPhase(task.Status.Phase) {
		meta.Mode = "replay"
		writeSSEJSON(w, flusher, "meta", meta)
		turnCount, truncated := s.replayTranscriptConfigMap(r.Context(), w, flusher, &task)
		writeSSEJSON(w, flusher, "done", taskStreamDone{
			Phase:         string(task.Status.Phase),
			Verdict:       string(task.Status.Verdict),
			Summary:       meithealagent.RedactSecrets(taskSummaryText(&task)),
			TranscriptRef: task.Status.TranscriptRef,
			TurnCount:     turnCount,
			Truncated:     truncated,
		})
		return
	}

	// Task is active (Pending / Scheduled / Running). Try proxying the live
	// agent TurnStream first; fall back cleanly to liveProgress + terminal
	// transcript replay if the agent stream is unavailable.
	if upstreamURL, err := s.resolveTaskStreamURL(r.Context(), &task); err == nil && upstreamURL != "" {
		if s.proxyLiveTaskStream(r.Context(), w, flusher, &task, meta, upstreamURL) {
			return
		}
	}

	s.streamTaskStatusFallback(r.Context(), w, flusher, &task, meta)
}

func (s *Server) buildTaskStreamMeta(ctx context.Context, task *meithealv1alpha1.AgenticTask) taskStreamMeta {
	meta := taskStreamMeta{
		Name:          task.Name,
		Namespace:     task.Namespace,
		Kind:          string(task.Spec.Kind),
		Phase:         string(task.Status.Phase),
		Verdict:       string(task.Status.Verdict),
		AssignedNode:  task.Status.AssignedNode,
		TranscriptRef: task.Status.TranscriptRef,
	}
	if task.Status.StartedAt != nil {
		meta.StartedAt = task.Status.StartedAt.UTC().Format(time.RFC3339)
	}
	if task.Spec.AgentRef != nil && task.Spec.AgentRef.Name != "" {
		meta.AgentRef = task.Spec.AgentRef.Name
		var ag meithealv1alpha1.Agent
		if err := s.Store.Client.Get(
			ctx, types.NamespacedName{Namespace: task.Namespace, Name: task.Spec.AgentRef.Name}, &ag,
		); err == nil {
			meta.Role = string(ag.Spec.Role)
			meta.Model = ag.Spec.Model
			if ag.Spec.ProviderConfig != nil && ag.Spec.ProviderConfig.Model != "" {
				meta.Model = ag.Spec.ProviderConfig.Model
			}
		}
	}
	return meta
}

func (s *Server) resolveTaskStreamURL(ctx context.Context, task *meithealv1alpha1.AgenticTask) (string, error) {
	if s.StreamEndpointResolver != nil {
		return s.StreamEndpointResolver(ctx, task)
	}
	port := s.TurnStreamPort
	if port <= 0 {
		port = defaultTurnStreamPort
	}
	taskKey := task.Namespace + "/" + task.Name
	q := url.Values{}
	q.Set("task", taskKey)

	// Job-mode coder tasks stream live directly from their Kubernetes Job Pod
	// when TurnStream is enabled inside the coder container.
	if jobName := strings.TrimSpace(task.Status.JobName); jobName != "" {
		var pods corev1.PodList
		if err := s.apiReader().List(ctx, &pods,
			client.InNamespace(task.Namespace),
			client.MatchingLabels{"job-name": jobName},
		); err == nil {
			for i := range pods.Items {
				p := &pods.Items[i]
				if p.Status.Phase == corev1.PodRunning && strings.TrimSpace(p.Status.PodIP) != "" {
					hostPort := net.JoinHostPort(strings.TrimSpace(p.Status.PodIP), strconv.Itoa(port))
					return fmt.Sprintf("http://%s/stream?%s", hostPort, q.Encode()), nil
				}
			}
		}
	}

	nodeName := strings.TrimSpace(task.Status.AssignedNode)
	if nodeName == "" {
		return "", nil
	}

	// Off-cluster FleetNodes advertise a TailscaleAddr; in-cluster agents use
	// the pod name as their FleetNode identity so we look up the Pod IP.
	var fn meithealv1alpha1.FleetNode
	if err := s.Store.Client.Get(ctx, types.NamespacedName{Name: nodeName}, &fn); err == nil {
		if addr := strings.TrimSpace(fn.Spec.TailscaleAddr); addr != "" {
			hostPort := net.JoinHostPort(addr, strconv.Itoa(port))
			return fmt.Sprintf("http://%s/stream?%s", hostPort, q.Encode()), nil
		}
	}

	var pod corev1.Pod
	if err := s.apiReader().Get(ctx, types.NamespacedName{Namespace: task.Namespace, Name: nodeName}, &pod); err == nil {
		if ip := strings.TrimSpace(pod.Status.PodIP); ip != "" {
			hostPort := net.JoinHostPort(ip, strconv.Itoa(port))
			return fmt.Sprintf("http://%s/stream?%s", hostPort, q.Encode()), nil
		}
	}
	return "", nil
}

func (s *Server) proxyLiveTaskStream(
	ctx context.Context,
	w http.ResponseWriter,
	flusher http.Flusher,
	task *meithealv1alpha1.AgenticTask,
	meta taskStreamMeta,
	upstreamURL string,
) bool {
	dialer := &net.Dialer{Timeout: taskStreamDialTimeout}
	httpClient := &http.Client{
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			ResponseHeaderTimeout: taskStreamDialTimeout,
		},
	}

	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()

	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, upstreamURL, nil)
	if err != nil {
		return false
	}
	if tok := strings.TrimSpace(s.TurnStreamToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := httpClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false
	}

	meta.Mode = "live"
	writeSSEJSON(w, flusher, "meta", meta)

	// Watch the AgenticTask status in the background so we close cleanly with
	// event: done the moment the task reaches a terminal phase.
	doneCh := make(chan meithealv1alpha1.AgenticTask, 1)
	go func() {
		ticker := time.NewTicker(taskStreamPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-streamCtx.Done():
				return
			case <-ticker.C:
				var fresh meithealv1alpha1.AgenticTask
				err := s.Store.Client.Get(
					streamCtx,
					types.NamespacedName{Namespace: task.Namespace, Name: task.Name},
					&fresh,
				)
				if err == nil && isTerminalTaskPhase(fresh.Status.Phase) {
					doneCh <- fresh
					// Give the final turn event a brief moment to flush from
					// the agent before closing the upstream connection.
					time.Sleep(300 * time.Millisecond)
					cancelStream()
					return
				}
			}
		}
	}()

	reader := bufio.NewReaderSize(resp.Body, 64*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			if _, werr := w.Write(line); werr != nil {
				return true
			}
			if len(line) == 1 && line[0] == '\n' {
				flusher.Flush()
			}
		}
		if readErr != nil {
			break
		}
	}

	select {
	case finished := <-doneCh:
		writeSSEJSON(w, flusher, "done", taskStreamDone{
			Phase:         string(finished.Status.Phase),
			Verdict:       string(finished.Status.Verdict),
			Summary:       meithealagent.RedactSecrets(taskSummaryText(&finished)),
			TranscriptRef: finished.Status.TranscriptRef,
		})
	default:
		// Client disconnected or upstream dropped mid-run; if the client is
		// still connected, check whether the task finished.
		if ctx.Err() == nil {
			var fresh meithealv1alpha1.AgenticTask
			if err := s.Store.Client.Get(
				ctx, types.NamespacedName{Namespace: task.Namespace, Name: task.Name}, &fresh,
			); err == nil && isTerminalTaskPhase(fresh.Status.Phase) {
				writeSSEJSON(w, flusher, "done", taskStreamDone{
					Phase:         string(fresh.Status.Phase),
					Verdict:       string(fresh.Status.Verdict),
					Summary:       meithealagent.RedactSecrets(taskSummaryText(&fresh)),
					TranscriptRef: fresh.Status.TranscriptRef,
				})
			}
		}
	}
	return true
}

func (s *Server) streamTaskStatusFallback(
	ctx context.Context,
	w http.ResponseWriter,
	flusher http.Flusher,
	initial *meithealv1alpha1.AgenticTask,
	meta taskStreamMeta,
) {
	meta.Mode = "status-only"
	meta.Message = "Live turn stream unavailable on this worker; streaming live task progress and will replay full transcript on completion."
	writeSSEJSON(w, flusher, "meta", meta)

	var lastTurn int32
	var lastTokens int64
	var lastTool string
	emitProgress := func(t *meithealv1alpha1.AgenticTask) {
		if t.Status.LiveProgress == nil {
			return
		}
		lp := t.Status.LiveProgress
		if lp.CurrentTurn == lastTurn && lp.OutputTokens == lastTokens && lp.LastTool == lastTool {
			return
		}
		lastTurn, lastTokens, lastTool = lp.CurrentTurn, lp.OutputTokens, lp.LastTool
		writeSSEJSON(w, flusher, "progress", map[string]any{
			"turn":     lp.CurrentTurn,
			"tokens":   lp.OutputTokens,
			"lastTool": lp.LastTool,
			"phase":    string(t.Status.Phase),
			"at":       time.Now().UTC().Format(time.RFC3339),
		})
	}
	emitProgress(initial)

	pollTicker := time.NewTicker(taskStreamPollInterval)
	defer pollTicker.Stop()
	keepalive := time.NewTicker(taskStreamKeepaliveTick)
	defer keepalive.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case <-pollTicker.C:
			var fresh meithealv1alpha1.AgenticTask
			err := s.Store.Client.Get(
				ctx, types.NamespacedName{Namespace: initial.Namespace, Name: initial.Name}, &fresh,
			)
			if err != nil {
				if apierrors.IsNotFound(err) {
					writeSSEJSON(w, flusher, "done", taskStreamDone{Phase: "Deleted"})
					return
				}
				continue
			}
			emitProgress(&fresh)
			if isTerminalTaskPhase(fresh.Status.Phase) {
				turnCount, truncated := s.replayTranscriptConfigMap(ctx, w, flusher, &fresh)
				writeSSEJSON(w, flusher, "done", taskStreamDone{
					Phase:         string(fresh.Status.Phase),
					Verdict:       string(fresh.Status.Verdict),
					Summary:       meithealagent.RedactSecrets(taskSummaryText(&fresh)),
					TranscriptRef: fresh.Status.TranscriptRef,
					TurnCount:     turnCount,
					Truncated:     truncated,
				})
				return
			}
		}
	}
}

func (s *Server) replayTranscriptConfigMap(
	ctx context.Context,
	w http.ResponseWriter,
	flusher http.Flusher,
	task *meithealv1alpha1.AgenticTask,
) (int, bool) {
	cm, err := s.findTranscriptConfigMap(ctx, task)
	if err != nil || cm == nil {
		return 0, false
	}
	raw, ok := cm.Data["transcript.json"]
	if !ok || strings.TrimSpace(raw) == "" {
		return 0, false
	}
	var doc meithealagent.TranscriptDoc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return 0, false
	}
	turns := groupTranscriptTurns(task.Namespace+"/"+task.Name, doc.Messages)
	for _, ev := range turns {
		if err := writeSSEData(w, flusher, ev); err != nil {
			return doc.TurnCount, doc.Truncated
		}
	}
	return doc.TurnCount, doc.Truncated
}

func (s *Server) findTranscriptConfigMap(
	ctx context.Context, task *meithealv1alpha1.AgenticTask,
) (*corev1.ConfigMap, error) {
	reader := s.apiReader()
	if ref := strings.TrimSpace(task.Status.TranscriptRef); ref != "" {
		var cm corev1.ConfigMap
		if err := reader.Get(ctx, types.NamespacedName{Namespace: task.Namespace, Name: ref}, &cm); err == nil {
			return &cm, nil
		}
	}
	var list corev1.ConfigMapList
	err := reader.List(
		ctx,
		&list,
		client.InNamespace(task.Namespace),
		client.MatchingLabels{"meitheal.dev/transcript-of": audit.SafeLabelValue(task.Name)},
	)
	if err != nil || len(list.Items) == 0 {
		return nil, err
	}
	sort.Slice(list.Items, func(i, j int) bool {
		return list.Items[i].CreationTimestamp.Time.After(list.Items[j].CreationTimestamp.Time)
	})
	return &list.Items[0], nil
}

// groupTranscriptTurns turns a flat saved TranscriptDoc into TurnEvent frames
// matching the live TurnStream wire shape (assistant message + its tool results
// per turn), with secrets scrubbed before emitting.
func groupTranscriptTurns(taskKey string, msgs []oai.Message) []meithealagent.TurnEvent {
	var turns []meithealagent.TurnEvent
	var cur []oai.Message
	turnNum := 0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		turnNum++
		turns = append(turns, meithealagent.TurnEvent{
			TaskKey:  taskKey,
			Turn:     turnNum,
			Messages: scrubTranscriptMessages(cur),
		})
		cur = nil
	}

	for _, m := range msgs {
		switch m.Role {
		case oai.RoleSystem:
			// Surface truncation markers, skip the huge boilerplate system prompt.
			if strings.HasPrefix(strings.TrimSpace(m.Content), "[transcript truncated:") {
				flush()
				cur = append(cur, m)
				flush()
			}
		case oai.RoleUser:
			// Skip initial prompt if no assistant turn has started yet; surface
			// mid-run feedback messages (e.g. coder gate feedback).
			if turnNum > 0 || len(cur) > 0 {
				cur = append(cur, m)
			}
		case oai.RoleAssistant:
			flush()
			cur = append(cur, m)
		default:
			cur = append(cur, m)
		}
	}
	flush()
	return turns
}

func scrubTranscriptMessages(msgs []oai.Message) []oai.Message {
	cp := make([]oai.Message, len(msgs))
	for i, m := range msgs {
		m.Content = meithealagent.RedactSecrets(m.Content)
		m.ReasoningContent = meithealagent.RedactSecrets(m.ReasoningContent)
		if len(m.ToolCalls) > 0 {
			tcs := make([]oai.ToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				tc.Function.Arguments = meithealagent.RedactSecrets(tc.Function.Arguments)
				tcs[j] = tc
			}
			m.ToolCalls = tcs
		}
		cp[i] = m
	}
	return cp
}

func isTerminalTaskPhase(phase meithealv1alpha1.AgenticTaskPhase) bool {
	return phase == meithealv1alpha1.AgenticTaskPhaseSucceeded ||
		phase == meithealv1alpha1.AgenticTaskPhaseFailed
}

func taskSummaryText(task *meithealv1alpha1.AgenticTask) string {
	if task.Status.Result != nil && len(task.Status.Result.Raw) > 0 {
		var res struct {
			Summary string `json:"summary"`
		}
		if err := json.Unmarshal(task.Status.Result.Raw, &res); err == nil && strings.TrimSpace(res.Summary) != "" {
			return res.Summary
		}
	}
	if task.Status.FailureReason != "" {
		return string(task.Status.FailureReason)
	}
	return ""
}

func writeSSEJSON(w http.ResponseWriter, flusher http.Flusher, event string, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	flusher.Flush()
}

func writeSSEData(w http.ResponseWriter, flusher http.Flusher, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}
