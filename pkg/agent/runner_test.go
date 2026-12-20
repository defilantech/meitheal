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
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-logr/logr"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/agent/oai"
)

func TestRunnerRegistryAndTaskOverride(t *testing.T) {
	reg := NewRunnerRegistry(nativeLoopRunner{}, openCodeRunner{})
	r, err := reg.Resolve("")
	if err != nil || r.Name() != meithealv1alpha1.ExecutorRuntimeNative {
		t.Fatalf("empty runtime should resolve to native, got r=%v err=%v", r, err)
	}
	r, err = reg.Resolve(meithealv1alpha1.ExecutorRuntimeOpenCodeServe)
	if err != nil || r.Name() != meithealv1alpha1.ExecutorRuntimeOpenCodeServe {
		t.Fatalf("opencode-serve should resolve, got r=%v err=%v", r, err)
	}
	if _, err := reg.Resolve("unknown-runtime"); err == nil {
		t.Fatalf("expected error for unknown runtime")
	}

	task := &meithealv1alpha1.AgenticTask{
		Spec: meithealv1alpha1.AgenticTaskSpec{Runtime: meithealv1alpha1.ExecutorRuntimeOpenCodeServe},
	}
	ag := &meithealv1alpha1.Agent{
		Spec: meithealv1alpha1.AgentSpec{Runtime: meithealv1alpha1.ExecutorRuntimeNative},
	}
	if got := effectiveRuntime(task, ag); got != meithealv1alpha1.ExecutorRuntimeOpenCodeServe {
		t.Fatalf("task runtime override must win over agent runtime, got %q", got)
	}
}

func TestWriteOpenCodeConfigIncludesAuthHeaderAndProvider(t *testing.T) {
	dir, cfgPath, err := writeOpenCodeConfig(
		meithealv1alpha1.AgentProviderCloudProxy,
		providerEndpoint{
			baseURL:    "http://meitheal-org.default.svc:8080/v1",
			authHeader: "Bearer test-token",
		},
		"qwen3.5-coder",
	)
	if err != nil {
		t.Fatalf("writeOpenCodeConfig failed: %v", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"Authorization": "Bearer test-token"`) {
		t.Fatalf("expected Authorization header in opencode.json, got:\n%s", string(raw))
	}
	if !strings.Contains(string(raw), `"@ai-sdk/openai-compatible"`) {
		t.Fatalf("expected openai-compatible npm pkg, got:\n%s", string(raw))
	}
}

func TestOpenCodeDriverStreamsTurnsAndRetriesUniversalGate(t *testing.T) {
	var msgCount atomic.Int32
	eventCh := make(chan string, 16)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			_, _ = w.Write([]byte(`{"id":"sess-1"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/session/sess-1":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost &&
			(r.URL.Path == "/api/session/sess-1/agent" || r.URL.Path == "/api/session/sess-1/model"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/event":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			flusher.Flush()
			for {
				select {
				case <-r.Context().Done():
					return
				case ev, ok := <-eventCh:
					if !ok {
						return
					}
					_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
					flusher.Flush()
				}
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-1/message":
			n := msgCount.Add(1)
			w.WriteHeader(http.StatusOK)
			if n == 1 {
				toolEv := `{"type":"message.part.updated","sessionID":"sess-1","properties":` +
					`{"part":{"id":"p1","callID":"c1","type":"tool","tool":"bash",` +
					`"state":{"status":"completed","input":{"command":"cargo test"},"output":"ok"}}}}`
				textEv := `{"type":"message.part.updated","sessionID":"sess-1",` +
					`"properties":{"part":{"type":"text","text":"first attempt"}}}`
				eventCh <- toolEv
				eventCh <- textEv
				eventCh <- `{"type":"session.idle","sessionID":"sess-1"}`
			} else {
				fixedEv := `{"type":"message.part.updated","sessionID":"sess-1",` +
					`"properties":{"part":{"type":"text","text":"fixed after gate"}}}`
				eventCh <- fixedEv
				eventCh <- `{"type":"session.idle","sessionID":"sess-1"}`
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer func() {
		close(eventCh)
		srv.Close()
	}()

	var streamedTurns [][]oai.Message
	verifyCalls := 0
	driver := &OpenCodeDriver{
		ServerURL:        srv.URL,
		MaxVerifyRetries: 2,
		OnTurn: func(_ int, msgs []oai.Message) {
			streamedTurns = append(streamedTurns, msgs)
		},
		VerifyTerminal: func(_ context.Context, _ *ToolResult, _ []oai.Message) (bool, string, error) {
			verifyCalls++
			if verifyCalls == 1 {
				return false, "lint failed: fix formatting", nil
			}
			return true, "", nil
		},
	}

	task := &meithealv1alpha1.AgenticTask{}
	ag := &meithealv1alpha1.Agent{
		Spec: meithealv1alpha1.AgentSpec{
			Role:    meithealv1alpha1.AgentRoleCoder,
			Runtime: meithealv1alpha1.ExecutorRuntimeOpenCodeServe,
		},
	}

	ep := providerEndpoint{baseURL: "http://llm"}
	res, err := driver.Run(context.Background(), task, ag, ep, t.TempDir(), "fix bug", logr.Discard())
	if err != nil {
		t.Fatalf("OpenCodeDriver.Run failed: %v", err)
	}
	if res.Terminal == nil || res.Terminal.Verdict != "GO" {
		b, _ := json.Marshal(res.Terminal)
		t.Fatalf("expected GO after gate retry, got %s", string(b))
	}
	if verifyCalls != 2 || msgCount.Load() != 2 {
		t.Fatalf("expected 2 verify calls and 2 messages, got verify=%d msgs=%d", verifyCalls, msgCount.Load())
	}
	if len(streamedTurns) < 2 {
		t.Fatalf("expected live tool + feedback turns streamed via OnTurn, got %d", len(streamedTurns))
	}
}
