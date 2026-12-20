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
	"github.com/defilantech/meitheal/pkg/agent/githubpr"
)

type fakeWorkloadCIClient struct {
	pr            *githubpr.Result
	ciBySHA       map[string]githubpr.CommitCIStatus
	logsByJobID   map[int64]string
	commitSubject string
	readyCalls    []string
	ensureCalls   int
	ensureTitle   string
	ensureBody    string
	updateCalls   int
	updatedTitle  string
	updatedBody   string
}

func (f *fakeWorkloadCIClient) EnsurePR(_ context.Context, _, _, _, _, title, body string, draft bool, _ string) (*githubpr.Result, error) {
	f.ensureCalls++
	f.ensureTitle = title
	f.ensureBody = body
	if f.pr == nil {
		f.pr = &githubpr.Result{
			URL:     "https://github.com/defilantech/infercost/pull/200",
			Number:  200,
			NodeID:  "PR_kwDO200",
			Draft:   draft,
			Created: true,
		}
	}
	return f.pr, nil
}

func (f *fakeWorkloadCIClient) FindPRByHead(_ context.Context, _, _, _, _ string) (*githubpr.Result, error) {
	return f.pr, nil
}

func (f *fakeWorkloadCIClient) HeadCommitSubject(_ context.Context, _, _, _, _ string) string {
	return f.commitSubject
}

func (f *fakeWorkloadCIClient) UpdatePRDetails(_ context.Context, _, _, _, title, body, _ string) (string, error) {
	f.updateCalls++
	f.updatedTitle = title
	f.updatedBody = body
	if f.pr != nil {
		return f.pr.URL, nil
	}
	return "", nil
}

func (f *fakeWorkloadCIClient) FetchCommitCIStatus(_ context.Context, _, _, sha, _ string) (githubpr.CommitCIStatus, error) {
	return f.ciBySHA[sha], nil
}

func (f *fakeWorkloadCIClient) FetchActionsJobLogTail(_ context.Context, _, _ string, jobID int64, _ string, _ int) (string, error) {
	return f.logsByJobID[jobID], nil
}

func (f *fakeWorkloadCIClient) MarkPRReadyForReview(_ context.Context, nodeID, _ string) error {
	f.readyCalls = append(f.readyCalls, nodeID)
	if f.pr != nil {
		f.pr.Draft = false
	}
	return nil
}

func TestWorkloadCIFullFeedbackLoopAndReadyForReview(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = meithealv1alpha1.AddToScheme(scheme)

	waitCI := true
	maxCI := int32(1)
	wl := &meithealv1alpha1.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "story-ci", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.WorkloadSpec{
			Intent:          "Add node power headroom",
			Repo:            "defilantech/infercost",
			BaseBranch:      "main",
			CoderAgentRef:   &corev1.LocalObjectReference{Name: "coder"},
			WaitForCI:       &waitCI,
			MaxCIIterations: &maxCI,
		},
		Status: meithealv1alpha1.WorkloadStatus{
			Phase: meithealv1alpha1.WorkloadPhaseDispatched,
			Tasks: []corev1.ObjectReference{{Name: "story-ci-code-1", Namespace: "meitheal-system"}},
		},
	}
	t0 := metav1.NewTime(time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC))
	codeTask := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "story-ci-code-1",
			Namespace: "meitheal-system",
			Labels:    map[string]string{labelWorkload: "story-ci", labelStep: "code-1"},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind:     meithealv1alpha1.AgenticTaskKindIssueFix,
			AgentRef: &corev1.LocalObjectReference{Name: "coder"},
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:       "defilantech/infercost",
				OwnedFiles: []string{"internal/controller/costprofile_controller.go"},
			},
		},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Phase:      meithealv1alpha1.AgenticTaskPhaseSucceeded,
			Verdict:    meithealv1alpha1.AgenticTaskVerdictGo,
			Branch:     "meitheal/story-ci/slice-1",
			CommitSHA:  "sha-attempt-1",
			FinishedAt: &t0,
		},
	}

	fakeCI := &fakeWorkloadCIClient{
		commitSubject: "feat(controller): add node power headroom",
		ciBySHA: map[string]githubpr.CommitCIStatus{
			"sha-attempt-1": {State: githubpr.CIPending, TotalChecks: 2, PendingCount: 1},
			"sha-attempt-2": {State: githubpr.CIPassed, TotalChecks: 2},
		},
		logsByJobID: map[int64]string{
			555: "FAIL: TestPowerHeadroom expected 40.0 got 39.5",
		},
	}

	kc := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&meithealv1alpha1.Workload{}, &meithealv1alpha1.AgenticTask{}).
		WithObjects(wl, codeTask).
		Build()

	r := &WorkloadReconciler{
		Client:         kc,
		Scheme:         scheme,
		CIClient:       fakeCI,
		CIPollInterval: 5 * time.Second,
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "story-ci", Namespace: "meitheal-system"}}

	// 1. Pending CI opens Draft PR and holds Workload in VerifyingCI with RequeueAfter.
	res, err := r.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatalf("reconcile 1 failed: %v", err)
	}
	if res.RequeueAfter != 5*time.Second {
		t.Fatalf("expected 5s requeue while CI pending, got %v", res.RequeueAfter)
	}
	var got meithealv1alpha1.Workload
	_ = kc.Get(context.Background(), req.NamespacedName, &got)
	if got.Status.Phase != meithealv1alpha1.WorkloadPhaseVerifyingCI || got.Status.PullRequestURL == "" || fakeCI.ensureCalls != 1 {
		t.Fatalf("expected VerifyingCI with Draft PR opened, got phase=%s pr=%q ensureCalls=%d", got.Status.Phase, got.Status.PullRequestURL, fakeCI.ensureCalls)
	}
	if fakeCI.ensureTitle != "feat(controller): add node power headroom" {
		t.Fatalf("expected Draft PR title from HeadCommitSubject, got %q", fakeCI.ensureTitle)
	}
	for _, want := range []string{"## What", "## Why", "## How", "## Verification"} {
		if !strings.Contains(fakeCI.ensureBody, want) {
			t.Fatalf("expected structured Draft PR body containing %q, got:\n%s", want, fakeCI.ensureBody)
		}
	}

	// 2. CI fails on sha-attempt-1 -> operator fetches job log and emits story-ci-cifix-1.
	fakeCI.ciBySHA["sha-attempt-1"] = githubpr.CommitCIStatus{
		State:       githubpr.CIFailed,
		TotalChecks: 2,
		FailedChecks: []githubpr.FailedCICheck{
			{Name: "test", JobID: 555, Conclusion: "failure", Summary: "unit test failed"},
		},
	}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile 2 failed: %v", err)
	}
	_ = kc.Get(context.Background(), req.NamespacedName, &got)
	if got.Status.Phase != meithealv1alpha1.WorkloadPhaseDispatched || got.Status.CIState != ciStateFixing || got.Status.CIIteration != 1 {
		t.Fatalf("expected Dispatched/Fixing iter 1, got phase=%s ciState=%s iter=%d", got.Status.Phase, got.Status.CIState, got.Status.CIIteration)
	}
	var fixTask meithealv1alpha1.AgenticTask
	if err := kc.Get(context.Background(), types.NamespacedName{Name: "story-ci-cifix-1", Namespace: "meitheal-system"}, &fixTask); err != nil {
		t.Fatalf("expected story-ci-cifix-1 task created: %v", err)
	}
	if fixTask.Spec.Payload.ReviseFromBranch != "meitheal/story-ci/slice-1" ||
		fixTask.Spec.Payload.BranchStrategy != meithealv1alpha1.BranchStrategyRebase ||
		!fixTask.Spec.Payload.AllowOverwrite {
		t.Fatalf("unexpected cifix branch strategy: %+v", fixTask.Spec.Payload)
	}
	if !strings.Contains(fixTask.Spec.Payload.Prompt, "TestPowerHeadroom expected 40.0") {
		t.Fatalf("expected failing Actions job log in cifix prompt, got:\n%s", fixTask.Spec.Payload.Prompt)
	}

	// 3. cifix-1 succeeds with sha-attempt-2, CI passes -> PR marked Ready, Workload Completed.
	t1 := metav1.NewTime(t0.Add(2 * time.Minute))
	fixTask.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
	fixTask.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictGo
	fixTask.Status.Branch = "meitheal/story-ci/slice-1"
	fixTask.Status.CommitSHA = "sha-attempt-2"
	fixTask.Status.FinishedAt = &t1
	if err := kc.Status().Update(context.Background(), &fixTask); err != nil {
		t.Fatal(err)
	}

	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile 3 failed: %v", err)
	}
	_ = kc.Get(context.Background(), req.NamespacedName, &got)
	if got.Status.Phase != meithealv1alpha1.WorkloadPhaseCompleted || got.Status.CIState != ciStatePassed {
		t.Fatalf("expected Completed/Passed, got phase=%s ciState=%s", got.Status.Phase, got.Status.CIState)
	}
	if len(fakeCI.readyCalls) != 1 || fakeCI.readyCalls[0] != "PR_kwDO200" {
		t.Fatalf("expected MarkPRReadyForReview(PR_kwDO200), got %v", fakeCI.readyCalls)
	}
	if fakeCI.updateCalls != 1 {
		t.Fatalf("expected UpdatePRDetails refresh before MarkPRReadyForReview, got %d calls", fakeCI.updateCalls)
	}
	if fakeCI.updatedTitle != "feat(controller): add node power headroom" {
		t.Fatalf("unexpected refreshed PR title: %q", fakeCI.updatedTitle)
	}
	if !strings.Contains(fakeCI.updatedBody, "all 2 CI check(s) passed") || !strings.Contains(fakeCI.updatedBody, "1 automatic CI-fix iteration(s)") {
		t.Fatalf("expected final CI pass note in refreshed PR body, got:\n%s", fakeCI.updatedBody)
	}
}

func TestWorkloadCIBudgetExhaustedStaysDraftAndFails(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = meithealv1alpha1.AddToScheme(scheme)

	waitCI := true
	maxCI := int32(0)
	wl := &meithealv1alpha1.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "story-fail", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.WorkloadSpec{
			Intent:          "Broken patch",
			Repo:            "defilantech/infercost",
			BaseBranch:      "main",
			CoderAgentRef:   &corev1.LocalObjectReference{Name: "coder"},
			WaitForCI:       &waitCI,
			MaxCIIterations: &maxCI,
		},
		Status: meithealv1alpha1.WorkloadStatus{
			Phase: meithealv1alpha1.WorkloadPhaseDispatched,
			Tasks: []corev1.ObjectReference{{Name: "story-fail-code-1", Namespace: "meitheal-system"}},
		},
	}
	codeTask := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "story-fail-code-1",
			Namespace: "meitheal-system",
			Labels:    map[string]string{labelWorkload: "story-fail", labelStep: "code-1"},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{Kind: meithealv1alpha1.AgenticTaskKindIssueFix},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Phase:     meithealv1alpha1.AgenticTaskPhaseSucceeded,
			Verdict:   meithealv1alpha1.AgenticTaskVerdictGo,
			Branch:    "meitheal/story-fail/slice-1",
			CommitSHA: "sha-broken",
		},
	}

	fakeCI := &fakeWorkloadCIClient{
		ciBySHA: map[string]githubpr.CommitCIStatus{
			"sha-broken": {
				State:        githubpr.CIFailed,
				TotalChecks:  1,
				FailedChecks: []githubpr.FailedCICheck{{Name: "lint", Conclusion: "failure"}},
			},
		},
	}

	kc := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&meithealv1alpha1.Workload{}, &meithealv1alpha1.AgenticTask{}).
		WithObjects(wl, codeTask).
		Build()
	r := &WorkloadReconciler{Client: kc, Scheme: scheme, CIClient: fakeCI}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "story-fail", Namespace: "meitheal-system"}}

	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	var got meithealv1alpha1.Workload
	_ = kc.Get(context.Background(), req.NamespacedName, &got)
	if got.Status.Phase != meithealv1alpha1.WorkloadPhaseFailed || got.Status.CIState != ciStateFailed {
		t.Fatalf("expected Failed/Failed, got phase=%s ciState=%s", got.Status.Phase, got.Status.CIState)
	}
	if len(fakeCI.readyCalls) != 0 {
		t.Fatalf("failing PR must stay Draft and never call MarkPRReadyForReview, got %v", fakeCI.readyCalls)
	}
}

func TestWorkloadCIPrefersCoderAuthoredPRBodyAndPreservesAcrossCIFix(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = meithealv1alpha1.AddToScheme(scheme)

	waitCI := true
	wl := &meithealv1alpha1.Workload{
		ObjectMeta: metav1.ObjectMeta{Name: "story-authored", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.WorkloadSpec{
			Intent:        "Raw long intent string that should not become the PR title",
			Repo:          "defilantech/infercost",
			BaseBranch:    "main",
			Issues:        []int32{109},
			CoderAgentRef: &corev1.LocalObjectReference{Name: "coder"},
			WaitForCI:     &waitCI,
		},
		Status: meithealv1alpha1.WorkloadStatus{
			Phase: meithealv1alpha1.WorkloadPhaseDispatched,
			Tasks: []corev1.ObjectReference{
				{Name: "story-authored-code-1", Namespace: "meitheal-system"},
				{Name: "story-authored-cifix-1", Namespace: "meitheal-system"},
			},
		},
	}
	t0 := metav1.NewTime(time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC))
	t1 := metav1.NewTime(t0.Add(3 * time.Minute))

	codeTask := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "story-authored-code-1",
			Namespace: "meitheal-system",
			Labels:    map[string]string{labelWorkload: "story-authored", labelStep: "code-1"},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{Kind: meithealv1alpha1.AgenticTaskKindIssueFix},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Phase:      meithealv1alpha1.AgenticTaskPhaseSucceeded,
			Verdict:    meithealv1alpha1.AgenticTaskVerdictGo,
			Branch:     "meitheal/story-authored/slice-1",
			CommitSHA:  "sha-v1",
			FinishedAt: &t0,
			Result: &runtime.RawExtension{
				Raw: []byte(`{"summary":"implemented headroom","extra":{"modelExtra":{"prTitle":"feat(controller): compute node power headroom","prBody":"## What\n\nWires headroom into CostProfileReconciler.\n\n## Why\n\nNeeded for capacity alerts.\n\n## How\n\nAdded readNodePower and gauge updates."}}}`),
			},
		},
	}
	cifixTask := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "story-authored-cifix-1",
			Namespace: "meitheal-system",
			Labels:    map[string]string{labelWorkload: "story-authored", labelStep: "cifix-1"},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{Kind: meithealv1alpha1.AgenticTaskKindIssueFix},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Phase:      meithealv1alpha1.AgenticTaskPhaseSucceeded,
			Verdict:    meithealv1alpha1.AgenticTaskVerdictGo,
			Branch:     "meitheal/story-authored/slice-1",
			CommitSHA:  "sha-v2",
			FinishedAt: &t1,
			Result: &runtime.RawExtension{
				Raw: []byte(`{"summary":"fixed revive lint warning","extra":{"modelExtra":{"prTitle":"fix(lint): drop unused param","prBody":"## What\n\nOnly dropped unused param."}}}`),
			},
		},
	}

	fakeCI := &fakeWorkloadCIClient{
		commitSubject: "fix(lint): rename shadowed variable",
		ciBySHA: map[string]githubpr.CommitCIStatus{
			"sha-v2": {State: githubpr.CIPassed, TotalChecks: 6},
		},
	}
	kc := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&meithealv1alpha1.Workload{}, &meithealv1alpha1.AgenticTask{}).
		WithObjects(wl, codeTask, cifixTask).
		Build()
	r := &WorkloadReconciler{Client: kc, Scheme: scheme, CIClient: fakeCI}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "story-authored", Namespace: "meitheal-system"}}

	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if fakeCI.ensureTitle != "feat(controller): compute node power headroom" {
		t.Fatalf("expected coder prTitle to win over cifix commit subject, got %q", fakeCI.ensureTitle)
	}
	for _, want := range []string{
		"## What",
		"Wires headroom into CostProfileReconciler.",
		"## Why",
		"## How",
		"### CI Verification",
		"all 6 CI check(s) passed",
		"Fixes #109",
	} {
		if !strings.Contains(fakeCI.updatedBody, want) {
			t.Fatalf("refreshed PR body missing %q:\n%s", want, fakeCI.updatedBody)
		}
	}
}
