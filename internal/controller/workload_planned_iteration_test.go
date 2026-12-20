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

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

func TestParsePlannedReviewStep_RejectsIssueBatchAndEscalation(t *testing.T) {
	tests := []struct {
		step    string
		wantIdx int
		wantK   int
		wantOK  bool
	}{
		{"review-0", 0, 0, true},
		{"review-1", 1, 0, true},
		{"review-0-r1", 0, 1, true},
		{"review-2-r3", 2, 3, true},
		{"review-109-0", 0, 0, false},
		{"review-109-0-r1", 0, 0, false},
		{"review-109-esc-0", 0, 0, false},
		{"review-0-r0", 0, 0, false},
		{"review-0-rr", 0, 0, false},
		{"code-litellm", 0, 0, false},
	}
	for _, tc := range tests {
		idx, k, ok := parsePlannedReviewStep(tc.step)
		if ok != tc.wantOK || idx != tc.wantIdx || k != tc.wantK {
			t.Errorf("parsePlannedReviewStep(%q) = (%d, %d, %v), want (%d, %d, %v)",
				tc.step, idx, k, ok, tc.wantIdx, tc.wantK, tc.wantOK)
		}
	}
}

func TestPlannedWorkloadReviewIterationLifecycle(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = meithealv1alpha1.AddToScheme(scheme)

	maxRev := int32(1)
	branch := "meitheal/story-1/slice-litellm-scraper"
	wl := &meithealv1alpha1.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "story-1", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.WorkloadSpec{
			Intent:              "Add LiteLLM scraper",
			Repo:                "defilantech/infercost",
			BaseBranch:          "main",
			PlannerAgentRef:     &corev1.LocalObjectReference{Name: "org-pm-planner"},
			CoderAgentRef:       &corev1.LocalObjectReference{Name: "org-coder"},
			ReviewerAgentRefs:   []corev1.LocalObjectReference{{Name: "org-reviewer"}},
			MaxReviewIterations: &maxRev,
		},
		Status: meithealv1alpha1.WorkloadStatus{
			Phase: meithealv1alpha1.WorkloadPhaseDispatched,
			Tasks: []corev1.ObjectReference{
				{Name: "story-1-code-litellm-scraper", Namespace: "meitheal-system"},
				{Name: "story-1-review-0", Namespace: "meitheal-system"},
			},
		},
	}
	t0 := metav1.NewTime(time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC))
	codeTask := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "story-1-code-litellm-scraper",
			Namespace: "meitheal-system",
			Labels:    map[string]string{labelWorkload: "story-1", labelStep: "code-litellm-scraper"},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind:     meithealv1alpha1.AgenticTaskKindIssueFix,
			AgentRef: &corev1.LocalObjectReference{Name: "org-coder"},
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:       "defilantech/infercost",
				Branch:     branch,
				OwnedFiles: []string{"internal/scraper/litellm.go"},
			},
		},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Phase:      meithealv1alpha1.AgenticTaskPhaseSucceeded,
			Verdict:    meithealv1alpha1.AgenticTaskVerdictGo,
			Branch:     branch,
			CommitSHA:  "sha-initial",
			FinishedAt: &t0,
		},
	}
	review0 := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "story-1-review-0",
			Namespace: "meitheal-system",
			Labels:    map[string]string{labelWorkload: "story-1", labelStep: "review-0"},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind:     meithealv1alpha1.AgenticTaskKindReview,
			AgentRef: &corev1.LocalObjectReference{Name: "org-reviewer"},
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:            "defilantech/infercost",
				Branch:          branch,
				BaseBranch:      "main",
				OpenPullRequest: true,
			},
		},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Phase:      meithealv1alpha1.AgenticTaskPhaseSucceeded,
			Verdict:    meithealv1alpha1.AgenticTaskVerdictNoGo,
			FinishedAt: &t0,
			Result: &runtime.RawExtension{
				Raw: []byte(`{"summary":"Missing Apache 2.0 header on new Go files","extra":{"modelExtra":{"findings":[{"file":"internal/scraper/litellm.go","line":1,"severity":"blocking","text":"Missing Apache 2.0 boilerplate header"}]}}}`),
			},
		},
	}
	coderAgent := &meithealv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "org-coder", Namespace: "meitheal-system"},
	}
	reviewerAgent := &meithealv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "org-reviewer", Namespace: "meitheal-system"},
	}

	kc := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&meithealv1alpha1.Workload{}, &meithealv1alpha1.AgenticTask{}).
		WithObjects(wl, codeTask, review0, coderAgent, reviewerAgent).
		Build()

	r := &WorkloadReconciler{Client: kc, Scheme: scheme}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "story-1", Namespace: "meitheal-system"}}

	// 1. review-0 NO-GO triggers revise-r1 + review-0-r1 instead of failing Workload.
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile 1 failed: %v", err)
	}
	var got meithealv1alpha1.Workload
	_ = kc.Get(context.Background(), req.NamespacedName, &got)
	if got.Status.Phase != meithealv1alpha1.WorkloadPhaseDispatched {
		t.Fatalf("expected Workload to remain Dispatched during review iteration, got %s", got.Status.Phase)
	}
	if got.Status.ReviewIterations != 1 {
		t.Fatalf("expected ReviewIterations=1, got %d", got.Status.ReviewIterations)
	}

	var reviseTask meithealv1alpha1.AgenticTask
	if err := kc.Get(context.Background(), types.NamespacedName{Name: "story-1-revise-r1", Namespace: "meitheal-system"}, &reviseTask); err != nil {
		t.Fatalf("expected story-1-revise-r1 created: %v", err)
	}
	if reviseTask.Spec.Payload.ReviseFromBranch != branch ||
		reviseTask.Spec.Payload.Branch != branch ||
		reviseTask.Spec.Payload.BranchStrategy != meithealv1alpha1.BranchStrategyRebase ||
		!reviseTask.Spec.Payload.AllowOverwrite {
		t.Fatalf("unexpected revise-r1 branch config: %+v", reviseTask.Spec.Payload)
	}
	if len(reviseTask.Spec.Payload.OwnedFiles) != 0 {
		t.Fatalf("revise-r1 must not lock OwnedFiles so reviewer-requested companion edits succeed, got %v", reviseTask.Spec.Payload.OwnedFiles)
	}
	if !strings.Contains(reviseTask.Spec.Payload.Prompt, "Missing Apache 2.0 header") {
		t.Fatalf("expected reviewer summary in revise-r1 prompt, got:\n%s", reviseTask.Spec.Payload.Prompt)
	}

	var review1 meithealv1alpha1.AgenticTask
	if err := kc.Get(context.Background(), types.NamespacedName{Name: "story-1-review-0-r1", Namespace: "meitheal-system"}, &review1); err != nil {
		t.Fatalf("expected story-1-review-0-r1 created: %v", err)
	}
	if len(review1.Spec.DependsOn) != 1 || review1.Spec.DependsOn[0] != "story-1-revise-r1" {
		t.Fatalf("expected review-0-r1 to depend on story-1-revise-r1, got %v", review1.Spec.DependsOn)
	}

	// 2. revise-r1 and review-0-r1 both succeed GO -> round 0 NO-GO is superseded -> Completed.
	t1 := metav1.NewTime(t0.Add(3 * time.Minute))
	reviseTask.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
	reviseTask.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictGo
	reviseTask.Status.Branch = branch
	reviseTask.Status.CommitSHA = "sha-revised"
	reviseTask.Status.FinishedAt = &t1
	if err := kc.Status().Update(context.Background(), &reviseTask); err != nil {
		t.Fatal(err)
	}
	review1.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
	review1.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictGo
	review1.Status.FinishedAt = &t1
	if err := kc.Status().Update(context.Background(), &review1); err != nil {
		t.Fatal(err)
	}

	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile 2 failed: %v", err)
	}
	_ = kc.Get(context.Background(), req.NamespacedName, &got)
	if got.Status.Phase != meithealv1alpha1.WorkloadPhaseCompleted {
		t.Fatalf("expected Completed once revise-r1 and review-0-r1 pass GO, got %s (incomplete=%d failed=%d)",
			got.Status.Phase, got.Status.IncompleteTasks, got.Status.FailedTasks)
	}
	if got.Status.HeadSHA != "sha-revised" {
		t.Fatalf("expected HeadSHA=sha-revised, got %q", got.Status.HeadSHA)
	}
}

func TestPlannedWorkloadReviewIterationBudgetExhaustedFails(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = meithealv1alpha1.AddToScheme(scheme)

	maxRev := int32(1)
	branch := "meitheal/story-2/slice-crd"
	wl := &meithealv1alpha1.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "story-2", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.WorkloadSpec{
			Intent:              "Add CRD fields",
			Repo:                "defilantech/infercost",
			BaseBranch:          "main",
			PlannerAgentRef:     &corev1.LocalObjectReference{Name: "org-pm-planner"},
			CoderAgentRef:       &corev1.LocalObjectReference{Name: "org-coder"},
			ReviewerAgentRefs:   []corev1.LocalObjectReference{{Name: "org-reviewer"}},
			MaxReviewIterations: &maxRev,
		},
		Status: meithealv1alpha1.WorkloadStatus{
			Phase: meithealv1alpha1.WorkloadPhaseDispatched,
		},
	}
	codeTask := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "story-2-code-crd",
			Namespace: "meitheal-system",
			Labels:    map[string]string{labelWorkload: "story-2", labelStep: "code-crd"},
		},
		Spec:   meithealv1alpha1.AgenticTaskSpec{Kind: meithealv1alpha1.AgenticTaskKindIssueFix},
		Status: meithealv1alpha1.AgenticTaskStatus{Phase: meithealv1alpha1.AgenticTaskPhaseSucceeded, Verdict: meithealv1alpha1.AgenticTaskVerdictGo, Branch: branch, CommitSHA: "sha-1"},
	}
	revise1 := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "story-2-revise-r1",
			Namespace: "meitheal-system",
			Labels:    map[string]string{labelWorkload: "story-2", labelStep: "revise-r1"},
		},
		Spec:   meithealv1alpha1.AgenticTaskSpec{Kind: meithealv1alpha1.AgenticTaskKindIssueFix},
		Status: meithealv1alpha1.AgenticTaskStatus{Phase: meithealv1alpha1.AgenticTaskPhaseSucceeded, Verdict: meithealv1alpha1.AgenticTaskVerdictGo, Branch: branch, CommitSHA: "sha-2"},
	}
	review1 := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "story-2-review-0-r1",
			Namespace: "meitheal-system",
			Labels:    map[string]string{labelWorkload: "story-2", labelStep: "review-0-r1"},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind:    meithealv1alpha1.AgenticTaskKindReview,
			Payload: meithealv1alpha1.AgenticTaskPayload{Branch: branch},
		},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Phase:   meithealv1alpha1.AgenticTaskPhaseSucceeded,
			Verdict: meithealv1alpha1.AgenticTaskVerdictNoGo,
		},
	}

	kc := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&meithealv1alpha1.Workload{}, &meithealv1alpha1.AgenticTask{}).
		WithObjects(wl, codeTask, revise1, review1).
		Build()

	r := &WorkloadReconciler{Client: kc, Scheme: scheme}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "story-2", Namespace: "meitheal-system"}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	var got meithealv1alpha1.Workload
	_ = kc.Get(context.Background(), req.NamespacedName, &got)
	if got.Status.Phase != meithealv1alpha1.WorkloadPhaseFailed {
		t.Fatalf("expected Failed when MaxReviewIterations=1 exhausted, got %s", got.Status.Phase)
	}
	var revise2 meithealv1alpha1.AgenticTask
	if err := kc.Get(context.Background(), types.NamespacedName{Name: "story-2-revise-r2", Namespace: "meitheal-system"}, &revise2); err == nil {
		t.Fatalf("must not create revise-r2 beyond MaxReviewIterations=1")
	}
}

func TestEnsureQAWaiverDecisionIncludesQASummaryAndEvidence(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = meithealv1alpha1.AddToScheme(scheme)

	initObj := &meithealv1alpha1.Initiative{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "init-109",
			Namespace: "meitheal-system",
			UID:       types.UID("uid-init-109"),
		},
		Spec: meithealv1alpha1.InitiativeSpec{
			Title:    "InferCost #109",
			BoardRef: corev1.LocalObjectReference{Name: "infercost"},
		},
		Status: meithealv1alpha1.InitiativeStatus{Repo: "defilantech/infercost"},
	}
	qaTask := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{Name: "init-109-qa", Namespace: "meitheal-system"},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Phase:   meithealv1alpha1.AgenticTaskPhaseSucceeded,
			Verdict: meithealv1alpha1.AgenticTaskVerdictNoGo,
			Result: &runtime.RawExtension{
				Raw: []byte(`{"summary":"gofmt/vet/build/test were not executed before turns exhausted","extra":{"modelExtra":{"issueAsk":"Re-run go test ./... with envtest"}}}`),
			},
		},
	}

	kc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(initObj, qaTask).Build()
	r := &InitiativeReconciler{Client: kc, Scheme: scheme}
	dec, err := r.ensureQAWaiverDecision(context.Background(), initObj, qaTask)
	if err != nil {
		t.Fatalf("ensureQAWaiverDecision failed: %v", err)
	}
	if !strings.Contains(dec.Spec.Summary, "gofmt/vet/build/test were not executed") {
		t.Fatalf("expected QA summary in Decision.Spec.Summary, got %q", dec.Spec.Summary)
	}
	if dec.Spec.Evidence["issueAsk"] != "Re-run go test ./... with envtest" {
		t.Fatalf("expected issueAsk in Decision.Spec.Evidence, got %+v", dec.Spec.Evidence)
	}
}
