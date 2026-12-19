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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

const (
	maxAPIRequestBytes     = 1 << 20
	cancelAnnotationKey    = "meitheal.dev/cancel-requested"
	boardLabelKey          = "meitheal.dev/board"
	boardIssueLabelKey     = "meitheal.dev/issue"
	defaultLandingPageHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Meitheal Command Center</title></head>
<body style="font-family:system-ui,sans-serif;background:#0f172a;color:#e2e8f0;padding:2rem;">
<h1>Meitheal Command Center API</h1>
<p>API endpoints live at <code>/api/board</code>, <code>/api/events</code> (SSE), and <code>/api/fleet</code>.</p>
</body></html>`
)

// Server exposes the Meitheal Command Center HTTP API, SSE stream, and embedded UI.
type Server struct {
	Store        *Store
	DirectReader client.Reader
	Broker       *EventBroker
	Auth         AuthConfig
	UIHandler    http.Handler

	// Live agent TurnStream proxy configuration.
	TurnStreamToken        string
	TurnStreamPort         int
	MaxTaskStreamViewers   int
	StreamEndpointResolver func(ctx context.Context, task *meithealv1alpha1.AgenticTask) (string, error)

	streamMu    sync.Mutex
	taskViewers map[string]int
}

// Handler builds the root http.Handler with open health probes and
// authenticated + CSRF-protected /api/* routes.
func (s *Server) Handler() http.Handler {
	if s.Broker == nil {
		s.Broker = NewEventBroker(defaultCoalesceWindow)
	}

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	root.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	// Session exchange endpoint allows the browser SPA to swap a pasted Bearer
	// token for an HttpOnly SameSite=Strict cookie so native EventSource('/api/events')
	// never puts tokens into query strings or server logs.
	root.HandleFunc("POST /api/auth/session", s.handleAuthSession)
	root.HandleFunc("DELETE /api/auth/session", s.handleAuthLogout)

	api := http.NewServeMux()
	api.HandleFunc("GET /api/board", s.handleGetBoard)
	api.HandleFunc("GET /api/events", s.handleEvents)
	api.HandleFunc("GET /api/fleet", s.handleGetFleet)
	api.HandleFunc("GET /api/tasks/{name}/stream", s.handleTaskStream)
	api.HandleFunc("POST /api/boards/{board}/issues/{num}/plan", s.handleDispatchPlan)
	api.HandleFunc("POST /api/initiatives", s.handleCreateInitiative)
	api.HandleFunc("POST /api/initiatives/{name}/pause", s.handleSetInitiativePaused(true))
	api.HandleFunc("POST /api/initiatives/{name}/resume", s.handleSetInitiativePaused(false))
	api.HandleFunc("POST /api/decisions/{name}/answer", s.handleAnswerDecision)
	api.HandleFunc("POST /api/workloads/{name}/cancel", s.handleCancelWorkload)
	api.HandleFunc("POST /api/workloads/{name}/revise", s.handleReviseWorkload)

	root.Handle("/api/", authMiddleware(s.Auth, api))

	if s.UIHandler != nil {
		root.Handle("/", s.UIHandler)
	} else {
		root.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(defaultLandingPageHTML))
		})
	}
	return root
}

func (s *Server) handleAuthSession(w http.ResponseWriter, r *http.Request) {
	if err := checkCSRF(s.Auth, r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	if s.Auth.Mode != AuthModeToken {
		writeJSON(w, http.StatusOK, map[string]any{"mode": s.Auth.Mode, "authenticated": true})
		return
	}
	tok := extractBearerToken(r)
	if tok == "" {
		var body struct {
			Token string `json:"token"`
		}
		if err := decodeJSON(r, &body); err == nil {
			tok = strings.TrimSpace(body.Token)
		}
	}
	if !constantTimeEqual(tok, s.Auth.Token) {
		writeJSONError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    s.Auth.Token,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if err := checkCSRF(s.Auth, r); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": false})
}

func (s *Server) handleGetBoard(w http.ResponseWriter, r *http.Request) {
	snap, err := s.Store.Snapshot(r.Context(), r.URL.Query().Get("board"), s.Auth.ReadOnly)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleGetFleet(w http.ResponseWriter, r *http.Request) {
	fleet, agents, err := s.Store.FleetSnapshot(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"fleet":  fleet,
		"agents": agents,
	})
}

type dispatchPlanRequest struct {
	PlannerMode         string `json:"plannerMode"`
	RequirePlanApproval *bool  `json:"requirePlanApproval,omitempty"`
}

func (s *Server) handleDispatchPlan(w http.ResponseWriter, r *http.Request) {
	if s.Auth.ReadOnly {
		writeJSONError(w, http.StatusForbidden, "board server is running in --readonly mode")
		return
	}
	boardName := r.PathValue("board")
	numRaw := r.PathValue("num")
	num64, err := strconv.ParseInt(numRaw, 10, 32)
	if err != nil || num64 <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid issue number")
		return
	}
	issueNum := int32(num64)

	var req dispatchPlanRequest
	if err := decodeJSONOptional(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.PlannerMode))
	if mode == "" {
		mode = "local"
	}
	if mode != "local" && mode != "escalation" {
		writeJSONError(w, http.StatusBadRequest, "plannerMode must be 'local' or 'escalation'")
		return
	}

	var board meithealv1alpha1.RepositoryBoard
	if err := s.Store.Client.Get(
		r.Context(),
		types.NamespacedName{Namespace: s.Store.Namespace, Name: boardName},
		&board,
	); err != nil {
		if apierrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "repository board not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	plannerRef := board.Spec.Defaults.PlannerAgentRef.DeepCopy()
	allowCloud := false
	if mode == "escalation" {
		if !board.Spec.Defaults.CloudPlannersAllowed() {
			writeJSONError(w, http.StatusForbidden,
				"escalation cloud planner is disabled on this RepositoryBoard (allowCloudPlanners=false)")
			return
		}
		if board.Spec.Defaults.EscalationPlannerAgentRef == nil ||
			board.Spec.Defaults.EscalationPlannerAgentRef.Name == "" {
			writeJSONError(w, http.StatusBadRequest,
				"board has no escalationPlannerAgentRef configured")
			return
		}
		plannerRef = board.Spec.Defaults.EscalationPlannerAgentRef.DeepCopy()
		allowCloud = true
	}

	title := fmt.Sprintf("Issue #%d", issueNum)
	for _, iss := range board.Status.Issues {
		if iss.Number == issueNum && strings.TrimSpace(iss.Title) != "" {
			title = fmt.Sprintf("Issue #%d: %s", issueNum, iss.Title)
			break
		}
	}

	requireApproval := board.Spec.Defaults.RequirePlanApproval
	if req.RequirePlanApproval != nil {
		requireApproval = req.RequirePlanApproval
	}

	wlName := workloadNameForDispatch(board.Name, issueNum, s.Store.now())
	wl := &meithealv1alpha1.Workload{
		ObjectMeta: metav1.ObjectMeta{
			Name:      wlName,
			Namespace: board.Namespace,
			Labels: map[string]string{
				boardLabelKey:      board.Name,
				boardIssueLabelKey: strconv.Itoa(int(issueNum)),
			},
			Annotations: map[string]string{
				"meitheal.dev/dispatched-by": ActorFromContext(r.Context()),
			},
		},
		Spec: meithealv1alpha1.WorkloadSpec{
			Intent:                      title,
			Repo:                        board.Spec.Repo,
			BaseBranch:                  board.Spec.EffectiveDefaultBranch(),
			Issues:                      []int32{issueNum},
			BoardRef:                    &corev1.LocalObjectReference{Name: board.Name},
			GateProfile:                 board.Spec.GateProfile.DeepCopy(),
			ScanGate:                    board.Spec.ScanGate.DeepCopy(),
			PlannerAgentRef:             plannerRef,
			EscalationPlannerAgentRef:   board.Spec.Defaults.EscalationPlannerAgentRef.DeepCopy(),
			AllowCloudPlanners:          &allowCloud,
			CoderAgentRef:               board.Spec.Defaults.CoderAgentRef.DeepCopy(),
			RevisionCoderAgentRef:       board.Spec.Defaults.RevisionCoderAgentRef.DeepCopy(),
			EscalationCoderAgentRef:     board.Spec.Defaults.EscalationCoderAgentRef.DeepCopy(),
			VerifierAgentRef:            board.Spec.Defaults.VerifierAgentRef.DeepCopy(),
			ReviewerAgentRefs:           append([]corev1.LocalObjectReference(nil), board.Spec.Defaults.ReviewerAgentRefs...),
			EscalationReviewerAgentRefs: append([]corev1.LocalObjectReference(nil), board.Spec.Defaults.EscalationReviewerAgentRefs...),
			IntegrateAgentRef:           board.Spec.Defaults.IntegrateAgentRef.DeepCopy(),
			ReconcileAgentRef:           board.Spec.Defaults.ReconcileAgentRef.DeepCopy(),
			MaxReviewIterations:         board.Spec.Defaults.MaxReviewIterations,
			RequirePlanApproval:         requireApproval,
			OpenPullRequest:             board.Spec.Defaults.OpenPullRequest,
			VerdictPolicy:               board.Spec.Defaults.VerdictPolicy.DeepCopy(),
		},
	}

	if err := s.Store.Client.Create(r.Context(), wl); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("create workload: %v", err))
		return
	}
	s.Broker.Notify()
	writeJSON(w, http.StatusCreated, map[string]any{
		"workload":    wl.Name,
		"namespace":   wl.Namespace,
		"plannerMode": mode,
	})
}

type answerDecisionRequest struct {
	Answer     string                          `json:"answer"`
	Note       string                          `json:"note,omitempty"`
	EditedPlan *meithealv1alpha1.SlicePlanSpec `json:"editedPlan,omitempty"`
}

func (s *Server) handleAnswerDecision(w http.ResponseWriter, r *http.Request) {
	if s.Auth.ReadOnly {
		writeJSONError(w, http.StatusForbidden, "board server is running in --readonly mode")
		return
	}
	decName := r.PathValue("name")
	var req answerDecisionRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Answer = strings.TrimSpace(req.Answer)
	if req.Answer == "" {
		writeJSONError(w, http.StatusBadRequest, "answer is required")
		return
	}

	var dec meithealv1alpha1.Decision
	key := types.NamespacedName{Namespace: s.Store.Namespace, Name: decName}
	if err := s.Store.Client.Get(r.Context(), key, &dec); err != nil {
		if apierrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "decision not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if dec.Spec.Resolution != nil {
		writeJSONError(w, http.StatusConflict, "decision is already answered")
		return
	}

	patch := client.MergeFrom(dec.DeepCopy())
	now := metav1.NewTime(s.Store.now())
	dec.Spec.Resolution = &meithealv1alpha1.DecisionResolution{
		Answer:     req.Answer,
		Note:       strings.TrimSpace(req.Note),
		AnsweredBy: ActorFromContext(r.Context()),
		AnsweredAt: &now,
		EditedPlan: req.EditedPlan.DeepCopy(),
	}
	if err := s.Store.Client.Patch(r.Context(), &dec, patch); err != nil {
		if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
			writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("patch decision: %v", err))
		return
	}
	s.Broker.Notify()
	writeJSON(w, http.StatusOK, map[string]any{
		"name":       dec.Name,
		"answer":     req.Answer,
		"answeredBy": dec.Spec.Resolution.AnsweredBy,
	})
}

func (s *Server) handleCancelWorkload(w http.ResponseWriter, r *http.Request) {
	if s.Auth.ReadOnly {
		writeJSONError(w, http.StatusForbidden, "board server is running in --readonly mode")
		return
	}
	wlName := r.PathValue("name")
	var wl meithealv1alpha1.Workload
	key := types.NamespacedName{Namespace: s.Store.Namespace, Name: wlName}
	if err := s.Store.Client.Get(r.Context(), key, &wl); err != nil {
		if apierrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "workload not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	patch := client.MergeFrom(wl.DeepCopy())
	if wl.Annotations == nil {
		wl.Annotations = make(map[string]string)
	}
	wl.Annotations[cancelAnnotationKey] = "true"
	wl.Annotations["meitheal.dev/cancelled-by"] = ActorFromContext(r.Context())
	if err := s.Store.Client.Patch(r.Context(), &wl, patch); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("cancel workload: %v", err))
		return
	}
	s.Broker.Notify()
	writeJSON(w, http.StatusOK, map[string]any{
		"workload":  wl.Name,
		"cancelled": true,
	})
}

type reviseWorkloadRequest struct {
	Note string `json:"note,omitempty"`
}

func (s *Server) handleReviseWorkload(w http.ResponseWriter, r *http.Request) {
	if s.Auth.ReadOnly {
		writeJSONError(w, http.StatusForbidden, "board server is running in --readonly mode")
		return
	}
	wlName := r.PathValue("name")
	var req reviseWorkloadRequest
	if err := decodeJSONOptional(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	var orig meithealv1alpha1.Workload
	key := types.NamespacedName{Namespace: s.Store.Namespace, Name: wlName}
	if err := s.Store.Client.Get(r.Context(), key, &orig); err != nil {
		if apierrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "workload not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	revName := fmt.Sprintf("%s-rev-%d", trimForSuffix(orig.Name, 15), s.Store.now().Unix()%100000)
	intent := orig.Spec.Intent
	if note := strings.TrimSpace(req.Note); note != "" {
		intent = intent + "\n\nRevision note: " + note
	}
	revSpec := *orig.Spec.DeepCopy()
	revSpec.Intent = intent
	revSpec.ReviseExistingBranch = true
	revSpec.AllowOverwrite = true

	rev := &meithealv1alpha1.Workload{
		ObjectMeta: metav1.ObjectMeta{
			Name:      revName,
			Namespace: orig.Namespace,
			Labels:    orig.Labels,
			Annotations: map[string]string{
				"meitheal.dev/revised-from": orig.Name,
				"meitheal.dev/revised-by":   ActorFromContext(r.Context()),
			},
		},
		Spec: revSpec,
	}
	if err := s.Store.Client.Create(r.Context(), rev); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("create revision workload: %v", err))
		return
	}
	s.Broker.Notify()
	writeJSON(w, http.StatusCreated, map[string]any{
		"workload":    rev.Name,
		"revisedFrom": orig.Name,
	})
}

type createInitiativeRequest struct {
	Board              string   `json:"board"`
	Title              string   `json:"title"`
	Goal               string   `json:"goal"`
	Constraints        []string `json:"constraints,omitempty"`
	RequirePRDApproval *bool    `json:"requirePRDApproval,omitempty"`
}

func (s *Server) handleCreateInitiative(w http.ResponseWriter, r *http.Request) {
	if s.Auth.ReadOnly {
		writeJSONError(w, http.StatusForbidden, "board server is running in --readonly mode")
		return
	}
	var req createInitiativeRequest
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Board = strings.TrimSpace(req.Board)
	req.Title = strings.TrimSpace(req.Title)
	req.Goal = strings.TrimSpace(req.Goal)
	if req.Board == "" || req.Title == "" || req.Goal == "" {
		writeJSONError(w, http.StatusBadRequest, "board, title, and goal are required")
		return
	}

	var board meithealv1alpha1.RepositoryBoard
	boardKey := types.NamespacedName{Namespace: s.Store.Namespace, Name: req.Board}
	if err := s.Store.Client.Get(r.Context(), boardKey, &board); err != nil {
		if apierrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, fmt.Sprintf("repository board %q not found", req.Board))
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	name := initiativeNameFor(req.Board, req.Title, s.Store.now())
	initObj := &meithealv1alpha1.Initiative{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: s.Store.Namespace,
			Labels: map[string]string{
				boardLabelKey: board.Name,
			},
			Annotations: map[string]string{
				"meitheal.dev/created-by": ActorFromContext(r.Context()),
			},
		},
		Spec: meithealv1alpha1.InitiativeSpec{
			BoardRef:    corev1.LocalObjectReference{Name: board.Name},
			Title:       req.Title,
			Goal:        req.Goal,
			Constraints: req.Constraints,
			AutonomyPolicy: meithealv1alpha1.InitiativeAutonomyPolicy{
				RequirePRDApproval: req.RequirePRDApproval,
			},
		},
	}
	if err := s.Store.Client.Create(r.Context(), initObj); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("create initiative: %v", err))
		return
	}
	s.Broker.Notify()
	writeJSON(w, http.StatusCreated, map[string]any{
		"initiative": initObj.Name,
		"board":      board.Name,
	})
}

func (s *Server) handleSetInitiativePaused(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Auth.ReadOnly {
			writeJSONError(w, http.StatusForbidden, "board server is running in --readonly mode")
			return
		}
		name := r.PathValue("name")
		var initObj meithealv1alpha1.Initiative
		key := types.NamespacedName{Namespace: s.Store.Namespace, Name: name}
		if err := s.Store.Client.Get(r.Context(), key, &initObj); err != nil {
			if apierrors.IsNotFound(err) {
				writeJSONError(w, http.StatusNotFound, "initiative not found")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		patch := client.MergeFrom(initObj.DeepCopy())
		initObj.Spec.Paused = paused
		if err := s.Store.Client.Patch(r.Context(), &initObj, patch); err != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("patch initiative: %v", err))
			return
		}
		s.Broker.Notify()
		writeJSON(w, http.StatusOK, map[string]any{
			"initiative": initObj.Name,
			"paused":     paused,
		})
	}
}

func initiativeNameFor(boardName, title string, now time.Time) string {
	var slug strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			slug.WriteRune(r)
			lastDash = false
		case !lastDash && slug.Len() > 0:
			slug.WriteByte('-')
			lastDash = true
		}
		if slug.Len() >= 28 {
			break
		}
	}
	s := strings.Trim(slug.String(), "-")
	if s == "" {
		s = "goal"
	}
	suffix := fmt.Sprintf("-%s-%d", s, now.Unix()%100000)
	return trimForSuffix(boardName, len(suffix)) + suffix
}

func workloadNameForDispatch(boardName string, issueNum int32, now time.Time) string {
	suffix := fmt.Sprintf("-i%d-%d", issueNum, now.Unix()%100000)
	return trimForSuffix(boardName, len(suffix)) + suffix
}

func trimForSuffix(base string, suffixLen int) string {
	maxBase := 63 - suffixLen
	if maxBase < 1 {
		return "wl"
	}
	if len(base) > maxBase {
		base = base[:maxBase]
	}
	base = strings.TrimRight(base, "-")
	if base == "" {
		return "wl"
	}
	return base
}

func decodeJSON(r *http.Request, out any) error {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(io.LimitReader(r.Body, maxAPIRequestBytes))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid JSON payload: %w", err)
	}
	return nil
}

func decodeJSONOptional(r *http.Request, out any) error {
	defer func() { _ = r.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(r.Body, maxAPIRequestBytes))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("invalid JSON payload: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
