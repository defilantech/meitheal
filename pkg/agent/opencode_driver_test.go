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
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

type fakeOpenCodeState struct {
	mu              sync.Mutex
	selectedAgent   string
	selectedModel   string
	permReplies     map[string]string
	formReplies     map[string]string
	sessionDeleted  bool
	ssePromptSentCh chan struct{}
	permDoneCh      chan struct{}
	formDoneCh      chan struct{}
}

func newFakeOpenCodeServer() (*httptest.Server, *fakeOpenCodeState) {
	st := &fakeOpenCodeState{
		permReplies:     map[string]string{},
		formReplies:     map[string]string{},
		ssePromptSentCh: make(chan struct{}),
		permDoneCh:      make(chan struct{}, 2),
		formDoneCh:      make(chan struct{}, 1),
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"sess-42"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-42/agent":
			var body struct {
				Agent string `json:"agent"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			st.mu.Lock()
			st.selectedAgent = body.Agent
			st.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-42/model":
			var body struct {
				ProviderID string `json:"providerID"`
				ModelID    string `json:"modelID"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			st.mu.Lock()
			st.selectedModel = body.ProviderID + "/" + body.ModelID
			st.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-42/message":
			w.WriteHeader(http.StatusAccepted)
			close(st.ssePromptSentCh)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/session/sess-42/permissions/"):
			permID := strings.TrimPrefix(r.URL.Path, "/api/session/sess-42/permissions/")
			var body struct {
				Response string `json:"response"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			st.mu.Lock()
			st.permReplies[permID] = body.Response
			st.mu.Unlock()
			st.permDoneCh <- struct{}{}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-42/form":
			var body struct {
				FormID string `json:"formID"`
				Answer string `json:"answer"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			st.mu.Lock()
			st.formReplies[body.FormID] = body.Answer
			st.mu.Unlock()
			st.formDoneCh <- struct{}{}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/session/sess-42":
			st.mu.Lock()
			st.sessionDeleted = true
			st.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/event":
			st.streamEvents(w)
		default:
			http.NotFound(w, r)
		}
	}))
	return srv, st
}

func (st *fakeOpenCodeState) streamEvents(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no flusher", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	<-st.ssePromptSentCh
	send := func(frame string) {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
		flusher.Flush()
	}

	// 1. Allowed workspace read permission -> driver must reply "once".
	send(`{"type":"permission.asked","sessionID":"sess-42",` +
		`"properties":{"id":"perm-ok","tool":"read","metadata":{"path":"pkg/a.go"}}}`)
	// 2. Disallowed traversal write permission -> driver must reply "reject".
	send(`{"type":"permission.asked","sessionID":"sess-42",` +
		`"properties":{"id":"perm-bad","tool":"edit","metadata":{"path":"../etc/passwd"}}}`)
	<-st.permDoneCh
	<-st.permDoneCh

	// 3. Turn + tool + output tokens progress event.
	send(`{"type":"message.part.updated","sessionID":"sess-42",` +
		`"properties":{"part":{"type":"tool","tool":"read_file"}}}`)
	send(`{"type":"message.updated","sessionID":"sess-42",` +
		`"properties":{"info":{"role":"assistant","tokens":{"output":512}}}}`)

	// 4. Mid-run form.created -> driver parks Decision CR and waits for human answer.
	send(`{"type":"form.created","sessionID":"sess-42",` +
		`"properties":{"id":"form-1","title":"Keep fail-closed default?","options":["yes","no"]}}`)
	<-st.formDoneCh

	// 5. Final text + session.idle.
	send(`{"type":"message.part.updated","sessionID":"sess-42",` +
		`"properties":{"part":{"type":"text"},` +
		`"delta":"contract: Keep fail-closed.\nslices:\n  - name: s1\n    files: [pkg/a.go]\n    task: Done."}}`)
	send(`{"type":"session.idle","sessionID":"sess-42","properties":{}}`)
}

func TestOpenCodeDriver_WireContract(t *testing.T) {
	workspace := t.TempDir()
	srv, st := newFakeOpenCodeServer()
	defer srv.Close()

	scheme := runtime.NewScheme()
	if err := meithealv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}
	task := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{Name: "task-oc-1", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind: meithealv1alpha1.AgenticTaskKindPlan,
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:  "defilantech/meitheal",
				Issue: 42,
			},
		},
	}
	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&meithealv1alpha1.AgenticTask{}, &meithealv1alpha1.Decision{}).
		WithObjects(task).
		Build()

	agent := &meithealv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "planner-oc", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.AgentSpec{
			Role:    meithealv1alpha1.AgentRolePlanner,
			Runtime: meithealv1alpha1.ExecutorRuntimeOpenCodeServe,
			Model:   "dsv41",
			Tools:   []string{"read_file", "grep", "submit_result"},
			OpenCode: &meithealv1alpha1.OpenCodeSpec{
				AgentProfile:     "plan",
				PermissionPolicy: "deny-unlisted",
			},
		},
	}

	driver := &OpenCodeDriver{
		Client:               k8sClient,
		ServerURL:            srv.URL,
		LiveProgressInterval: time.Millisecond,
		DecisionPollInterval: 10 * time.Millisecond,
	}

	// Simulate human answering the parked Decision CR asynchronously.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	decKey := types.NamespacedName{Namespace: "meitheal-system", Name: "task-oc-1-form-1"}
	go func() {
		for ctx.Err() == nil {
			var dec meithealv1alpha1.Decision
			if err := k8sClient.Get(ctx, decKey, &dec); err == nil && dec.Spec.Resolution == nil {
				dec.Spec.Resolution = &meithealv1alpha1.DecisionResolution{
					Answer:     "yes",
					AnsweredBy: "chris",
				}
				_ = k8sClient.Update(ctx, &dec)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	loopRes, err := driver.Run(
		ctx, task, agent,
		providerEndpoint{baseURL: "http://gateway.local/v1", modelName: "dsv41"},
		workspace, "Plan issue #42", logr.Discard(),
	)
	if err != nil {
		t.Fatalf("driver.Run failed: %v", err)
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	if st.selectedAgent != "plan" {
		t.Fatalf("expected /agent 'plan', got %q", st.selectedAgent)
	}
	if st.selectedModel != "meitheal/dsv41" {
		t.Fatalf("expected /model 'meitheal/dsv41', got %q", st.selectedModel)
	}
	if st.permReplies["perm-ok"] != "once" {
		t.Fatalf("expected workspace read perm-ok='once', got %q", st.permReplies["perm-ok"])
	}
	if st.permReplies["perm-bad"] != "reject" {
		t.Fatalf("expected traversal edit perm-bad='reject', got %q", st.permReplies["perm-bad"])
	}
	if st.formReplies["form-1"] != "yes" {
		t.Fatalf("expected form-1 reply 'yes', got %q", st.formReplies["form-1"])
	}
	if !st.sessionDeleted {
		t.Fatalf("expected DELETE /api/session/sess-42 on teardown")
	}
	if loopRes.Terminal == nil || !strings.Contains(loopRes.Terminal.Summary, "Keep fail-closed") {
		t.Fatalf("unexpected terminal result: %+v", loopRes.Terminal)
	}

	var dec meithealv1alpha1.Decision
	if err := k8sClient.Get(ctx, decKey, &dec); err != nil {
		t.Fatalf("get Decision: %v", err)
	}
	if dec.Status.Phase != meithealv1alpha1.DecisionPhaseApplied {
		t.Fatalf("expected Decision Phase=Applied, got %s", dec.Status.Phase)
	}

	var updatedTask meithealv1alpha1.AgenticTask
	taskKey := types.NamespacedName{Namespace: "meitheal-system", Name: "task-oc-1"}
	if err := k8sClient.Get(ctx, taskKey, &updatedTask); err != nil {
		t.Fatalf("get AgenticTask: %v", err)
	}
	if updatedTask.Status.LiveProgress == nil || updatedTask.Status.LiveProgress.OutputTokens != 512 {
		t.Fatalf("expected LiveProgress OutputTokens=512, got %+v", updatedTask.Status.LiveProgress)
	}
}

func TestEvaluateOpenCodePermission(t *testing.T) {
	ws := t.TempDir()
	readOnlyTools := []string{"read_file", "grep", "submit_result"}
	coderTools := []string{"read_file", "write_file", "str_replace", "bash", "submit_result"}

	tests := []struct {
		name  string
		tools []string
		req   openCodePermissionReq
		want  bool
	}{
		{
			name:  "read inside workspace allowed for read-only agent",
			tools: readOnlyTools,
			req:   openCodePermissionReq{Tool: "read", Pattern: "pkg/a.go"},
			want:  true,
		},
		{
			name:  "edit denied for read-only planner agent",
			tools: readOnlyTools,
			req:   openCodePermissionReq{Tool: "edit", Pattern: "pkg/a.go"},
			want:  false,
		},
		{
			name:  "edit inside workspace allowed for coder agent",
			tools: coderTools,
			req:   openCodePermissionReq{Tool: "edit", Pattern: "pkg/a.go"},
			want:  true,
		},
		{
			name:  "edit targeting .git denied even for coder agent",
			tools: coderTools,
			req:   openCodePermissionReq{Tool: "edit", Pattern: ".git/config"},
			want:  false,
		},
		{
			name:  "absolute path outside workspace denied",
			tools: coderTools,
			req:   openCodePermissionReq{Tool: "read", Pattern: filepath.Join(filepath.Dir(ws), "outside.txt")},
			want:  false,
		},
		{
			name:  "unknown external tool denied by default",
			tools: coderTools,
			req:   openCodePermissionReq{Tool: "webfetch", Pattern: "https://evil.example"},
			want:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := evaluateOpenCodePermission(tc.tools, ws, tc.req); got != tc.want {
				t.Fatalf("evaluateOpenCodePermission = %v, want %v", got, tc.want)
			}
		})
	}
}
