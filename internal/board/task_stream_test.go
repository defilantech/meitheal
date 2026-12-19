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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	meithealagent "github.com/defilantech/meitheal/pkg/agent"
	"github.com/defilantech/meitheal/pkg/agent/oai"
)

func newTaskStreamTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	sch := runtime.NewScheme()
	if err := corev1.AddToScheme(sch); err != nil {
		t.Fatalf("add corev1: %v", err)
	}
	if err := meithealv1alpha1.AddToScheme(sch); err != nil {
		t.Fatalf("add meitheal v1alpha1: %v", err)
	}
	return sch
}

type sseFrame struct {
	Event string
	Data  string
}

func readSSEFrame(t *testing.T, r *bufio.Reader) sseFrame {
	t.Helper()
	var frame sseFrame
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE frame: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if frame.Event != "" || frame.Data != "" {
				return frame
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if ev, ok := strings.CutPrefix(line, "event: "); ok {
			frame.Event = ev
		} else if d, ok := strings.CutPrefix(line, "data: "); ok {
			frame.Data = d
		}
	}
}

// TestTaskStream_ProxiesRealAgentTurnStreamWithAuth feeds real TurnStreamServer
// bytes (with Bearer auth + secret redaction + ?task= filtering) through
// board.Server so both sides of the wire contract are pinned together.
func TestTaskStream_ProxiesRealAgentTurnStreamWithAuth(t *testing.T) {
	ts := meithealagent.NewTurnStream(8)
	ts.BeginTask("meitheal-system/story-1-code")
	ts.PublishForTask("meitheal-system/story-1-code", 1, []oai.Message{
		{
			Role:             oai.RoleAssistant,
			ReasoningContent: "checking files",
			ToolCalls: []oai.ToolCall{{
				ID:       "call-1",
				Function: oai.ToolCallFunction{Name: "read_file", Arguments: `{"path":"api/types.go"}`},
			}},
		},
		{
			Role:    oai.RoleTool,
			Name:    "read_file",
			Content: "token ghp_1234567890abcdefghij123456 should be scrubbed",
		},
	})

	const streamSecret = "shared-turn-stream-token" //nolint:gosec // G101: synthetic test token
	upstream := httptest.NewServer(ts.HandlerWithAuth(streamSecret))
	defer upstream.Close()

	task := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{Name: "story-1-code", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind:     meithealv1alpha1.AgenticTaskKindIssueFix,
			AgentRef: &corev1.LocalObjectReference{Name: "org-coder"},
		},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Phase:        meithealv1alpha1.AgenticTaskPhaseRunning,
			AssignedNode: "meitheal-org-agent-0",
		},
	}
	ag := &meithealv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "org-coder", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.AgentSpec{
			Role:  meithealv1alpha1.AgentRoleCoder,
			Model: "coder",
		},
	}

	c := fake.NewClientBuilder().WithScheme(newTaskStreamTestScheme(t)).WithObjects(task, ag).Build()
	srv := &Server{
		Store:           &Store{Client: c, Namespace: "meitheal-system"},
		Auth:            AuthConfig{Mode: AuthModeNone, ReadOnly: true},
		TurnStreamToken: streamSecret,
		StreamEndpointResolver: func(_ context.Context, tk *meithealv1alpha1.AgenticTask) (string, error) {
			return upstream.URL + "?task=" + tk.Namespace + "/" + tk.Name, nil
		},
	}
	boardSrv := httptest.NewServer(srv.Handler())
	defer boardSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, boardSrv.URL+"/api/tasks/story-1-code/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect board stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d (%s), want 200", resp.StatusCode, string(body))
	}

	r := bufio.NewReader(resp.Body)
	metaFrame := readSSEFrame(t, r)
	if metaFrame.Event != "meta" {
		t.Fatalf("first event = %q, want meta", metaFrame.Event)
	}
	var meta taskStreamMeta
	if err := json.Unmarshal([]byte(metaFrame.Data), &meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	if meta.Mode != "live" || meta.Role != "coder" || meta.Model != "coder" {
		t.Errorf("unexpected meta: %+v", meta)
	}

	turnFrame := readSSEFrame(t, r)
	var ev meithealagent.TurnEvent
	if err := json.Unmarshal([]byte(turnFrame.Data), &ev); err != nil {
		t.Fatalf("decode replayed turn: %v", err)
	}
	if ev.Turn != 1 || len(ev.Messages) != 2 {
		t.Fatalf("unexpected turn event: %+v", ev)
	}
	if strings.Contains(ev.Messages[1].Content, "ghp_1234567890") {
		t.Errorf("secret leaked through board proxy: %q", ev.Messages[1].Content)
	}
	if !strings.Contains(ev.Messages[1].Content, "[REDACTED]") {
		t.Errorf("expected redacted marker, got %q", ev.Messages[1].Content)
	}

	// Publish a live turn and ensure it streams through immediately.
	ts.PublishForTask("meitheal-system/story-1-code", 2, []oai.Message{{
		Role:    oai.RoleAssistant,
		Content: "all tests green",
	}})
	liveFrame := readSSEFrame(t, r)
	var ev2 meithealagent.TurnEvent
	if err := json.Unmarshal([]byte(liveFrame.Data), &ev2); err != nil {
		t.Fatalf("decode live turn: %v", err)
	}
	if ev2.Turn != 2 || ev2.Messages[0].Content != "all tests green" {
		t.Errorf("unexpected live turn: %+v", ev2)
	}
}

// TestTaskStream_ReplaysTerminalTranscriptConfigMap verifies finished tasks
// stream saved TranscriptDoc turns in the exact same wire shape and close with
// event: done.
func TestTaskStream_ReplaysTerminalTranscriptConfigMap(t *testing.T) {
	task := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "story-2-review-0",
			Namespace: "meitheal-system",
			UID:       "uid-story-2",
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{Kind: meithealv1alpha1.AgenticTaskKindReview},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Phase:   meithealv1alpha1.AgenticTaskPhaseSucceeded,
			Verdict: meithealv1alpha1.AgenticTaskVerdictGo,
			Result:  &runtime.RawExtension{Raw: []byte(`{"summary":"Looks great"}`)},
		},
	}

	c := fake.NewClientBuilder().WithScheme(newTaskStreamTestScheme(t)).WithObjects(task).Build()
	ref, err := meithealagent.WriteTranscript(context.Background(), c, task, &meithealagent.LoopResult{
		Turns: 1,
		Transcript: []oai.Message{
			{Role: oai.RoleSystem, Content: "system prompt"},
			{Role: oai.RoleUser, Content: "review diff"},
			{
				Role:             oai.RoleAssistant,
				ReasoningContent: "verified tests pass",
				Content:          "Approved with Authorization: Bearer secret-review-tok",
			},
			{Role: oai.RoleTool, Name: "submit_result", Content: "accepted"},
		},
	})
	if err != nil {
		t.Fatalf("WriteTranscript: %v", err)
	}
	task.Status.TranscriptRef = ref.Name
	if err := c.Update(context.Background(), task); err != nil {
		t.Fatalf("update task transcriptRef: %v", err)
	}

	srv := &Server{
		Store: &Store{Client: c, Namespace: "meitheal-system"},
		Auth:  AuthConfig{Mode: AuthModeNone},
	}
	boardSrv := httptest.NewServer(srv.Handler())
	defer boardSrv.Close()

	resp, err := http.Get(boardSrv.URL + "/api/tasks/story-2-review-0/stream")
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	r := bufio.NewReader(resp.Body)
	metaFrame := readSSEFrame(t, r)
	if metaFrame.Event != "meta" || !strings.Contains(metaFrame.Data, `"mode":"replay"`) {
		t.Fatalf("expected replay meta frame, got %+v", metaFrame)
	}

	turnFrame := readSSEFrame(t, r)
	var ev meithealagent.TurnEvent
	if err := json.Unmarshal([]byte(turnFrame.Data), &ev); err != nil {
		t.Fatalf("decode transcript turn: %v", err)
	}
	if ev.Turn != 1 || len(ev.Messages) != 2 {
		t.Fatalf("expected 1 grouped turn with assistant+tool messages, got %+v", ev)
	}
	if strings.Contains(ev.Messages[0].Content, "secret-review-tok") {
		t.Errorf("transcript replay leaked bearer token: %q", ev.Messages[0].Content)
	}

	doneFrame := readSSEFrame(t, r)
	if doneFrame.Event != "done" || !strings.Contains(doneFrame.Data, `"verdict":"GO"`) {
		t.Fatalf("expected done frame with GO verdict, got %+v", doneFrame)
	}
}

func TestTaskStream_EnforcesViewerLimit(t *testing.T) {
	ts := meithealagent.NewTurnStream(4)
	upstream := httptest.NewServer(ts.Handler())
	defer upstream.Close()

	task := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{Name: "busy-task", Namespace: "meitheal-system"},
		Status:     meithealv1alpha1.AgenticTaskStatus{Phase: meithealv1alpha1.AgenticTaskPhaseRunning},
	}
	c := fake.NewClientBuilder().WithScheme(newTaskStreamTestScheme(t)).WithObjects(task).Build()
	srv := &Server{
		Store:                &Store{Client: c, Namespace: "meitheal-system"},
		Auth:                 AuthConfig{Mode: AuthModeNone},
		MaxTaskStreamViewers: 1,
		StreamEndpointResolver: func(_ context.Context, _ *meithealv1alpha1.AgenticTask) (string, error) {
			return upstream.URL, nil
		},
	}
	boardSrv := httptest.NewServer(srv.Handler())
	defer boardSrv.Close()

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	req1, _ := http.NewRequestWithContext(ctx1, http.MethodGet, boardSrv.URL+"/api/tasks/busy-task/stream", nil)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("viewer 1: %v", err)
	}
	defer func() { _ = resp1.Body.Close() }()
	_ = readSSEFrame(t, bufio.NewReader(resp1.Body)) // wait until meta frame proves slot acquired

	resp2, err := http.Get(boardSrv.URL + "/api/tasks/busy-task/stream")
	if err != nil {
		t.Fatalf("viewer 2: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Errorf("second viewer status = %d, want 429", resp2.StatusCode)
	}
}
