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
	"bytes"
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
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

func newBoardTestServer(t *testing.T, auth AuthConfig, objs ...client.Object) (*Server, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := meithealv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	fixedNow := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	srv := &Server{
		Store: &Store{
			Client:    cl,
			Namespace: "meitheal-system",
			Now:       func() time.Time { return fixedNow },
		},
		Broker: NewEventBroker(20 * time.Millisecond),
		Auth:   auth,
	}
	return srv, cl
}

func TestValidateAuthAndBind(t *testing.T) {
	cases := []struct {
		name    string
		cfg     AuthConfig
		listen  string
		wantErr bool
	}{
		{
			name:    "auth=none rejects 0.0.0.0",
			cfg:     AuthConfig{Mode: AuthModeNone},
			listen:  "0.0.0.0:8090",
			wantErr: true,
		},
		{
			name:    "auth=none rejects wildcard :8090",
			cfg:     AuthConfig{Mode: AuthModeNone},
			listen:  ":8090",
			wantErr: true,
		},
		{
			name:    "auth=none rejects non-loopback IP",
			cfg:     AuthConfig{Mode: AuthModeNone},
			listen:  "10.0.0.5:8090",
			wantErr: true,
		},
		{
			name:    "auth=none permits 127.0.0.1",
			cfg:     AuthConfig{Mode: AuthModeNone},
			listen:  "127.0.0.1:8090",
			wantErr: false,
		},
		{
			name:    "auth=none permits ipv6 loopback",
			cfg:     AuthConfig{Mode: AuthModeNone},
			listen:  "[::1]:8090",
			wantErr: false,
		},
		{
			name:    "auth=token rejects empty token",
			cfg:     AuthConfig{Mode: AuthModeToken},
			listen:  "0.0.0.0:8090",
			wantErr: true,
		},
		{
			name:    "auth=token allows non-loopback with token",
			cfg:     AuthConfig{Mode: AuthModeToken, Token: "board-secret-val"},
			listen:  "0.0.0.0:8090",
			wantErr: false,
		},
		{
			name:    "auth=proxy rejects empty header",
			cfg:     AuthConfig{Mode: AuthModeProxy},
			listen:  "0.0.0.0:8090",
			wantErr: true,
		},
		{
			name:    "auth=proxy allows non-loopback with header",
			cfg:     AuthConfig{Mode: AuthModeProxy, ProxyHeader: "X-Auth-Request-User"},
			listen:  "0.0.0.0:8090",
			wantErr: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAuthAndBind(tc.cfg, tc.listen)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestAuthCSRFAndSessionCookie(t *testing.T) {
	const testSecret = "unit-test-bearer-value"
	srv, _ := newBoardTestServer(t, AuthConfig{Mode: AuthModeToken, Token: testSecret})
	h := srv.Handler()

	// Health probe stays open without auth.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz expected 200, got %d", rec.Code)
	}

	// Unauthenticated /api/board must return 401.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/board", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/board expected 401, got %d", rec.Code)
	}

	// Cross-site POST with valid token must be blocked with 403 CSRF.
	req := httptest.NewRequest(http.MethodPost, "/api/boards/llmkube/issues/1/plan", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+testSecret)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST expected 403, got %d", rec.Code)
	}

	// Mismatched Origin header must be blocked with 403 CSRF.
	req = httptest.NewRequest(http.MethodPost, "/api/boards/llmkube/issues/1/plan", strings.NewReader(`{}`))
	req.Host = "board.internal:8090"
	req.Header.Set("Authorization", "Bearer "+testSecret)
	req.Header.Set("Origin", "https://attacker.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("mismatched Origin POST expected 403, got %d", rec.Code)
	}

	// Session exchange sets HttpOnly SameSite=Strict cookie usable on /api/board.
	req = httptest.NewRequest(http.MethodPost, "/api/auth/session", strings.NewReader(`{"token":"`+testSecret+`"}`))
	req.Host = "board.internal:8090"
	req.Header.Set("Origin", "http://board.internal:8090")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("session exchange expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected HttpOnly SameSite=Strict cookie, got %+v", cookies)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/board", nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("cookie-authenticated /api/board expected 200, got %d", rec.Code)
	}
}

func TestDispatchPlanCloudGateAndDecisionAnswer(t *testing.T) {
	allowTrue := true
	allowFalse := false
	boardLocalOnly := &meithealv1alpha1.RepositoryBoard{
		ObjectMeta: metav1.ObjectMeta{Name: "dluth", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.RepositoryBoardSpec{
			Repo: "defilantech/dluth",
			Defaults: meithealv1alpha1.RepositoryBoardDefaults{
				PlannerAgentRef:           &corev1.LocalObjectReference{Name: "planner-local"},
				EscalationPlannerAgentRef: &corev1.LocalObjectReference{Name: "planner-neon"},
				AllowCloudPlanners:        &allowFalse,
				CoderAgentRef:             &corev1.LocalObjectReference{Name: "coder-local"},
			},
		},
		Status: meithealv1alpha1.RepositoryBoardStatus{
			Issues: []meithealv1alpha1.SyncedIssue{
				{Number: 12, Title: "Optimize KV cache"},
			},
		},
	}
	boardWithNeon := &meithealv1alpha1.RepositoryBoard{
		ObjectMeta: metav1.ObjectMeta{Name: "llmkube", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.RepositoryBoardSpec{
			Repo: "defilantech/LLMKube",
			Defaults: meithealv1alpha1.RepositoryBoardDefaults{
				PlannerAgentRef:           &corev1.LocalObjectReference{Name: "planner-local"},
				EscalationPlannerAgentRef: &corev1.LocalObjectReference{Name: "planner-neon"},
				AllowCloudPlanners:        &allowTrue,
				CoderAgentRef:             &corev1.LocalObjectReference{Name: "coder-local"},
			},
		},
		Status: meithealv1alpha1.RepositoryBoardStatus{
			Issues: []meithealv1alpha1.SyncedIssue{
				{Number: 400, Title: "Design multi-node scheduler"},
			},
		},
	}
	dec := &meithealv1alpha1.Decision{
		ObjectMeta: metav1.ObjectMeta{Name: "dec-plan-1", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.DecisionSpec{
			Kind:    meithealv1alpha1.DecisionKindPlanApproval,
			Repo:    "defilantech/dluth",
			Issue:   12,
			Summary: "Approve 1-slice plan",
			Options: []string{"approve", "abort"},
		},
	}

	srv, cl := newBoardTestServer(t, AuthConfig{
		Mode:        AuthModeProxy,
		ProxyHeader: "X-Auth-Request-User",
	}, boardLocalOnly, boardWithNeon, dec)
	h := srv.Handler()

	// Escalation on local-only board MUST return 403 Forbidden (fail-closed).
	req := httptest.NewRequest(http.MethodPost, "/api/boards/dluth/issues/12/plan",
		strings.NewReader(`{"plannerMode":"escalation"}`))
	req.Header.Set("X-Auth-Request-User", "chris@defilan.dev")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("escalation on allowCloudPlanners=false board expected 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// Local dispatch on dluth succeeds and creates a Workload with AllowCloudPlanners=false.
	req = httptest.NewRequest(http.MethodPost, "/api/boards/dluth/issues/12/plan",
		strings.NewReader(`{"plannerMode":"local"}`))
	req.Header.Set("X-Auth-Request-User", "chris@defilan.dev")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("local plan dispatch expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Workload string `json:"workload"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	var wl meithealv1alpha1.Workload
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: "meitheal-system", Name: created.Workload}, &wl); err != nil {
		t.Fatalf("created workload missing: %v", err)
	}
	if wl.Spec.PlannerAgentRef.Name != "planner-local" || wl.Spec.AllowCloudPlanners == nil || *wl.Spec.AllowCloudPlanners {
		t.Fatalf("unexpected local workload planner config: %+v", wl.Spec)
	}

	// Escalation dispatch on board with allowCloudPlanners=true selects planner-neon.
	req = httptest.NewRequest(http.MethodPost, "/api/boards/llmkube/issues/400/plan",
		strings.NewReader(`{"plannerMode":"escalation"}`))
	req.Header.Set("X-Auth-Request-User", "chris@defilan.dev")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("escalation dispatch expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	// Answering a Decision stamps ResolvedBy from authenticated proxy identity.
	bodyBytes, _ := json.Marshal(answerDecisionRequest{
		Answer: "approve",
		EditedPlan: &meithealv1alpha1.SlicePlanSpec{
			Contract: "Edited contract",
			Slices:   []meithealv1alpha1.PlannedSlice{{Name: "s1", Files: []string{"crates/dluth-core/src/lib.rs"}}},
		},
	})
	req = httptest.NewRequest(http.MethodPost, "/api/decisions/dec-plan-1/answer", bytes.NewReader(bodyBytes))
	req.Header.Set("X-Auth-Request-User", "chris@defilan.dev")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("answer decision expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var freshDec meithealv1alpha1.Decision
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: "meitheal-system", Name: "dec-plan-1"}, &freshDec); err != nil {
		t.Fatal(err)
	}
	if freshDec.Spec.Resolution == nil || freshDec.Spec.Resolution.AnsweredBy != "chris@defilan.dev" ||
		freshDec.Spec.Resolution.EditedPlan == nil || freshDec.Spec.Resolution.EditedPlan.Contract != "Edited contract" {
		t.Fatalf("unexpected decision resolution: %+v", freshDec.Spec.Resolution)
	}

	// Re-answering returns 409 Conflict.
	req = httptest.NewRequest(http.MethodPost, "/api/decisions/dec-plan-1/answer", strings.NewReader(`{"answer":"abort"}`))
	req.Header.Set("X-Auth-Request-User", "chris@defilan.dev")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("re-answering expected 409, got %d", rec.Code)
	}
}

func TestReadOnlyRejectsMutations(t *testing.T) {
	srv, _ := newBoardTestServer(t, AuthConfig{Mode: AuthModeNone, ReadOnly: true})
	h := srv.Handler()
	for _, path := range []string{
		"/api/boards/dluth/issues/1/plan",
		"/api/decisions/dec-1/answer",
		"/api/workloads/wl-1/cancel",
		"/api/workloads/wl-1/revise",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"answer":"approve"}`)))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("readonly POST %s expected 403, got %d", path, rec.Code)
		}
	}
}

func TestProjectBoardSnapshotColumnsAndFleet(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	freshHB := metav1.NewTime(now.Add(-10 * time.Second))
	staleHB := metav1.NewTime(now.Add(-10 * time.Minute))

	snap := ProjectBoardSnapshot(RawClusterState{
		Now: now,
		Boards: []meithealv1alpha1.RepositoryBoard{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "llmkube", Namespace: "meitheal-system"},
				Spec:       meithealv1alpha1.RepositoryBoardSpec{Repo: "defilantech/LLMKube"},
				Status: meithealv1alpha1.RepositoryBoardStatus{
					Issues: []meithealv1alpha1.SyncedIssue{
						{Number: 1, Title: "Backlog issue"},
						{Number: 2, Title: "Planning issue"},
						{Number: 3, Title: "Approval issue"},
						{Number: 4, Title: "Building issue"},
						{Number: 5, Title: "Review issue"},
						{Number: 6, Title: "PR Ready issue"},
					},
				},
			},
		},
		Workloads: []meithealv1alpha1.Workload{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "wl-2"},
				Spec:       meithealv1alpha1.WorkloadSpec{Repo: "defilantech/LLMKube", Issues: []int32{2}},
				Status:     meithealv1alpha1.WorkloadStatus{Phase: meithealv1alpha1.WorkloadPhasePlanning},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "wl-3"},
				Spec:       meithealv1alpha1.WorkloadSpec{Repo: "defilantech/LLMKube", Issues: []int32{3}},
				Status:     meithealv1alpha1.WorkloadStatus{Phase: meithealv1alpha1.WorkloadPhasePlanned},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "wl-4"},
				Spec:       meithealv1alpha1.WorkloadSpec{Repo: "defilantech/LLMKube", Issues: []int32{4}},
				Status:     meithealv1alpha1.WorkloadStatus{Phase: meithealv1alpha1.WorkloadPhaseDispatched},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "wl-5"},
				Spec:       meithealv1alpha1.WorkloadSpec{Repo: "defilantech/LLMKube", Issues: []int32{5}},
				Status:     meithealv1alpha1.WorkloadStatus{Phase: meithealv1alpha1.WorkloadPhaseDispatched},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "wl-6"},
				Spec:       meithealv1alpha1.WorkloadSpec{Repo: "defilantech/LLMKube", Issues: []int32{6}},
				Status: meithealv1alpha1.WorkloadStatus{
					Phase:          meithealv1alpha1.WorkloadPhaseCompleted,
					PullRequestURL: "https://github.com/defilantech/LLMKube/pull/99",
				},
			},
		},
		Tasks: []meithealv1alpha1.AgenticTask{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "wl-4-code", Labels: map[string]string{"meitheal.dev/workload": "wl-4"}},
				Spec:       meithealv1alpha1.AgenticTaskSpec{Kind: meithealv1alpha1.AgenticTaskKindIssueFix},
				Status:     meithealv1alpha1.AgenticTaskStatus{Phase: meithealv1alpha1.AgenticTaskPhaseRunning, AssignedNode: "gb10-ring"},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "wl-5-review", Labels: map[string]string{"meitheal.dev/workload": "wl-5"}},
				Spec:       meithealv1alpha1.AgenticTaskSpec{Kind: meithealv1alpha1.AgenticTaskKindReview},
				Status:     meithealv1alpha1.AgenticTaskStatus{Phase: meithealv1alpha1.AgenticTaskPhaseRunning, AssignedNode: "strix-halo"},
			},
		},
		FleetNodes: []meithealv1alpha1.FleetNode{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "gb10-ring"},
				Status:     meithealv1alpha1.FleetNodeStatus{Phase: meithealv1alpha1.FleetNodePhaseReady, LastHeartbeatTime: &freshHB},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "macbook-m5", Labels: map[string]string{"always-on": "false"}},
				Status:     meithealv1alpha1.FleetNodeStatus{Phase: meithealv1alpha1.FleetNodePhaseReady, LastHeartbeatTime: &staleHB},
			},
		},
	})

	for _, col := range []Column{
		ColumnBacklog, ColumnPlanning, ColumnPlanApproval,
		ColumnBuilding, ColumnVerifyReview, ColumnPRReady,
	} {
		if snap.Counts[col] != 1 {
			t.Fatalf("expected 1 card in column %q, got %d (counts=%+v)", col, snap.Counts[col], snap.Counts)
		}
	}
	if len(snap.Fleet.Nodes) != 2 || !snap.Fleet.Nodes[0].Online || snap.Fleet.Nodes[0].ActiveTasks != 1 ||
		snap.Fleet.Nodes[1].Online || snap.Fleet.Nodes[1].AlwaysOn {
		t.Fatalf("unexpected fleet projection: %+v", snap.Fleet.Nodes)
	}
}

func TestSSEEventsStreamInitialAndCoalescedUpdate(t *testing.T) {
	srv, _ := newBoardTestServer(t, AuthConfig{Mode: AuthModeNone})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	scanner := bufio.NewScanner(resp.Body)
	readEvent := func() string {
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				return strings.TrimPrefix(line, "data: ")
			}
		}
		t.Fatalf("SSE stream ended prematurely: %v", scanner.Err())
		return ""
	}

	first := readEvent()
	var snap BoardSnapshot
	if err := json.Unmarshal([]byte(first), &snap); err != nil {
		t.Fatalf("invalid initial SSE snapshot: %v", err)
	}

	// Trigger burst notifications; broker coalesces and pushes a second event.
	srv.Broker.Notify()
	srv.Broker.Notify()
	second := readEvent()
	if err := json.Unmarshal([]byte(second), &snap); err != nil {
		t.Fatalf("invalid second SSE snapshot: %v", err)
	}
}

func TestProjectAgentsNilProviderConfig(t *testing.T) {
	agents := projectAgents([]meithealv1alpha1.Agent{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "local-verifier"},
			Spec: meithealv1alpha1.AgentSpec{
				Role:     meithealv1alpha1.AgentRoleVerifier,
				Provider: meithealv1alpha1.AgentProviderLocal,
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "local-coder"},
			Spec: meithealv1alpha1.AgentSpec{
				Role:     meithealv1alpha1.AgentRoleCoder,
				Provider: meithealv1alpha1.AgentProviderLocal,
				Model:    "qwen4-35b-a3b",
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "proxy-coder"},
			Spec: meithealv1alpha1.AgentSpec{
				Role:     meithealv1alpha1.AgentRoleCoder,
				Provider: meithealv1alpha1.AgentProviderCloudProxy,
				Model:    "fallback-label",
				ProviderConfig: &meithealv1alpha1.ProviderConfig{
					BaseURL: "http://meitheal-org-router-proxy.default.svc.cluster.local:8080/v1",
					Model:   "coder",
				},
			},
		},
	})
	if len(agents) != 3 {
		t.Fatalf("expected 3 agents, got %d", len(agents))
	}
	if agents[0].Name != "local-coder" || agents[0].Model != "qwen4-35b-a3b" {
		t.Fatalf("unexpected local-coder projection: %+v", agents[0])
	}
	if agents[1].Name != "local-verifier" || agents[1].Model != "" {
		t.Fatalf("unexpected local-verifier projection: %+v", agents[1])
	}
	if agents[2].Name != "proxy-coder" || agents[2].Model != "coder" {
		t.Fatalf("unexpected proxy-coder projection: %+v", agents[2])
	}
}

func TestCreateAndPauseInitiativeAPI(t *testing.T) {
	board := &meithealv1alpha1.RepositoryBoard{
		ObjectMeta: metav1.ObjectMeta{Name: "socair", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.RepositoryBoardSpec{
			Repo: "defilantech/socair",
		},
	}
	srv, cl := newBoardTestServer(t, AuthConfig{
		Mode:        AuthModeProxy,
		ProxyHeader: "X-Forwarded-Preferred-Username",
	}, board)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Create Initiative via POST /api/initiatives.
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/initiatives", strings.NewReader(`{
		"board":"socair",
		"title":"Air-gapped OCI export",
		"goal":"Export and verify bundles offline",
		"constraints":["Zero network calls"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Preferred-Username", "chris")
	req.Header.Set("Origin", ts.URL)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 201 Created, got %d: %s", resp.StatusCode, string(body))
	}
	var created struct {
		Initiative string `json:"initiative"`
		Board      string `json:"board"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.Initiative == "" || created.Board != "socair" {
		t.Fatalf("unexpected create response: %+v", created)
	}

	// Verify Initiative appears in GET /api/board snapshot.
	getReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/board", nil)
	getReq.Header.Set("X-Forwarded-Preferred-Username", "chris")
	getResp, err := ts.Client().Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = getResp.Body.Close() }()
	var snap BoardSnapshot
	if err := json.NewDecoder(getResp.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Initiatives) != 1 || snap.Initiatives[0].Title != "Air-gapped OCI export" {
		t.Fatalf("expected 1 projected initiative, got %+v", snap.Initiatives)
	}

	// Pause Initiative via POST /api/initiatives/{name}/pause.
	pauseReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/initiatives/"+created.Initiative+"/pause", strings.NewReader("{}"))
	pauseReq.Header.Set("X-Forwarded-Preferred-Username", "chris")
	pauseReq.Header.Set("Origin", ts.URL)
	pauseResp, err := ts.Client().Do(pauseReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = pauseResp.Body.Close()
	if pauseResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on pause, got %d", pauseResp.StatusCode)
	}

	var stored meithealv1alpha1.Initiative
	if err := cl.Get(context.Background(), types.NamespacedName{Name: created.Initiative, Namespace: "meitheal-system"}, &stored); err != nil {
		t.Fatal(err)
	}
	if !stored.Spec.Paused {
		t.Fatal("expected stored Initiative spec.paused=true")
	}
}

func TestProjectLLMKubeFleet_FiltersToWiredAndAttributesLiveJobs(t *testing.T) {
	router := LLMKubeService{
		Kind:  "ModelRouter",
		Name:  "meitheal-org",
		Ready: true,
		Phase: "Ready",
		routerBackends: map[string]string{
			"pm-qwen4-dluth":      "qwen4-35b-a3b-dluth",
			"planner-dsv41-dluth": "dsv41-1214-dluth",
		},
		routerRules: []llmkubeRouterRule{
			{models: []string{"pm"}, backends: []string{"pm-qwen4-dluth"}},
			{models: []string{"coder"}, backends: []string{"planner-dsv41-dluth", "pm-qwen4-dluth"}},
		},
		routerHealthy: map[string]bool{
			"pm-qwen4-dluth":      true,
			"planner-dsv41-dluth": true,
		},
	}
	raw := []LLMKubeService{
		router,
		{Kind: "InferenceService", Name: "qwen4-35b-a3b-dluth", Ready: true, Phase: "Ready"},
		{Kind: "InferenceService", Name: "dsv41-1214-dluth", Ready: true, Phase: "Ready"},
		{Kind: "InferenceService", Name: "old-bench-stopped", Ready: false, Phase: "Stopped"},
		{Kind: "InferenceService", Name: "unused-ready-demo", Ready: true, Phase: "Ready"},
	}
	agents := []meithealv1alpha1.Agent{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "org-pm"},
			Spec: meithealv1alpha1.AgentSpec{
				Role: meithealv1alpha1.AgentRoleProductManager,
				ProviderConfig: &meithealv1alpha1.ProviderConfig{
					BaseURL: "http://meitheal-org-router-proxy.default.svc.cluster.local:8080/v1",
					Model:   "pm",
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "org-coder"},
			Spec: meithealv1alpha1.AgentSpec{
				Role: meithealv1alpha1.AgentRoleCoder,
				ProviderConfig: &meithealv1alpha1.ProviderConfig{
					BaseURL: "http://meitheal-org-router-proxy.default.svc.cluster.local:8080/v1",
					Model:   "coder",
				},
			},
		},
	}
	tasks := []meithealv1alpha1.AgenticTask{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "socair-story-1-code-manifests"},
			Spec: meithealv1alpha1.AgenticTaskSpec{
				AgentRef: &corev1.LocalObjectReference{Name: "org-coder"},
			},
			Status: meithealv1alpha1.AgenticTaskStatus{
				Phase: meithealv1alpha1.AgenticTaskPhaseRunning,
			},
		},
	}

	got := projectLLMKubeFleet(raw, agents, tasks)
	if len(got) != 3 {
		t.Fatalf("expected only 3 wired services (router + 2 backends), got %d: %+v", len(got), got)
	}
	byName := make(map[string]LLMKubeService, len(got))
	for _, s := range got {
		byName[s.Name] = s
	}
	if _, leaked := byName["old-bench-stopped"]; leaked {
		t.Fatal("stale stopped benchmark service must be filtered out")
	}
	if _, leaked := byName["unused-ready-demo"]; leaked {
		t.Fatal("unreferenced ready service must be filtered out when agents are wired")
	}
	dsv := byName["dsv41-1214-dluth"]
	if len(dsv.ActiveJobs) != 1 || dsv.ActiveJobs[0].TaskName != "socair-story-1-code-manifests" {
		t.Fatalf("expected live coder task attributed to dsv41-1214-dluth, got %+v", dsv.ActiveJobs)
	}
	if len(byName["meitheal-org"].ActiveJobs) != 1 {
		t.Fatalf("expected live job also attributed to ModelRouter/meitheal-org, got %+v", byName["meitheal-org"].ActiveJobs)
	}
	if len(byName["qwen4-35b-a3b-dluth"].ActiveJobs) != 0 {
		t.Fatalf("idle qwen4 service should have 0 active jobs, got %+v", byName["qwen4-35b-a3b-dluth"].ActiveJobs)
	}
}
