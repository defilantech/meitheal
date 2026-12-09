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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/agent/repo"
)

func runGitTestCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

type fenceTestCodeHost struct {
	ensureCalls int
	lastBody    string
	lastTitle   string
	prURL       string
}

func (f *fenceTestCodeHost) ResolveCloneURL(slug string) string {
	return "https://github.com/" + slug + ".git"
}

func (f *fenceTestCodeHost) EnsureChangeRequest(
	_ context.Context, _, _, _, title, body string, _ bool,
) (string, bool, error) {
	f.ensureCalls++
	f.lastTitle = title
	f.lastBody = body
	if f.prURL == "" {
		return "https://github.com/defilantech/meitheal/pull/99", true, nil
	}
	return f.prURL, true, nil
}

func (f *fenceTestCodeHost) PullRequestUpdate(_ context.Context, _, _, _ string) (string, error) {
	return f.prURL, nil
}

func (f *fenceTestCodeHost) HeadCommitSubject(_ context.Context, _, _ string) (string, error) {
	return "feat(api): wire planner PR body", nil
}

func TestVerifyClaimOwnership_FencesStalePushOnRealBareRemote(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := meithealv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}

	claimedAt := metav1.NewTime(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	claimedTask := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "task-sleep-1",
			Namespace: "meitheal-system",
			UID:       types.UID("uid-1"),
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind: meithealv1alpha1.AgenticTaskKindIssueFix,
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:  "defilantech/meitheal",
				Issue: 77,
			},
		},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Attempt:      1,
			Phase:        meithealv1alpha1.AgenticTaskPhaseRunning,
			AssignedNode: "macbook-m5",
			ClaimedAt:    &claimedAt,
		},
	}

	// Simulate claim expiry + re-dispatch to another node (attempt 2).
	newClaimedAt := metav1.NewTime(claimedAt.Add(3 * time.Minute))
	liveTask := claimedTask.DeepCopy()
	liveTask.Status.Attempt = 2
	liveTask.Status.AssignedNode = "studio-m4"
	liveTask.Status.ClaimedAt = &newClaimedAt

	k8sClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(liveTask).
		Build()

	// Set up a real bare git remote and a workspace with an uncommitted edit.
	bareDir := t.TempDir()
	runGitTestCmd(t, bareDir, "init", "--bare", "-b", "main")

	workDir := t.TempDir()
	runGitTestCmd(t, workDir, "clone", bareDir, ".")
	runGitTestCmd(t, workDir, "config", "user.email", "test@defilan.dev")
	runGitTestCmd(t, workDir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("init\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTestCmd(t, workDir, "add", "README.md")
	runGitTestCmd(t, workDir, "commit", "-m", "init")
	runGitTestCmd(t, workDir, "push", "origin", "main")

	branch := "meitheal/wl-sleep/issue-77"
	runGitTestCmd(t, workDir, "checkout", "-b", branch)
	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("stale laptop edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	executor := &NativeAgentLoopExecutor{
		Client:          k8sClient,
		CommitAuthor:    repo.Identity{Name: "Test", Email: "test@defilan.dev"},
		CommitCommitter: repo.Identity{Name: "Test", Email: "test@defilan.dev"},
	}

	// Direct ownership check returns ErrClaimLost.
	if err := executor.verifyClaimOwnership(ctx, claimedTask); !errors.Is(err, ErrClaimLost) {
		t.Fatalf("expected ErrClaimLost, got %v", err)
	}

	// commitPushAttempt must abort BEFORE git push -> zero remote branch created.
	agent := &meithealv1alpha1.Agent{
		Spec: meithealv1alpha1.AgentSpec{Role: meithealv1alpha1.AgentRoleCoder},
	}
	lr := &LoopResult{
		Turns: 3,
		Terminal: &ToolResult{
			Verdict:       "GO",
			Summary:       "done",
			CommitMessage: "fix: stale laptop commit\n\nFixes #77",
		},
	}
	_, _, res := executor.commitPushAttempt(
		ctx, logr.Discard(), agent, claimedTask,
		workDir, branch, "main", nil,
		false, false,
		time.Now(), corev1.ObjectReference{Name: "cm"}, lr,
	)
	if res == nil || res.Verdict != meithealv1alpha1.AgenticTaskVerdictIncomplete {
		t.Fatalf("expected INCOMPLETE claim-lost result, got %+v", res)
	}
	if res.Extra["claimLost"] != true {
		t.Fatalf("expected extra.claimLost=true, got %+v", res.Extra)
	}

	// Confirm zero refs for the stale branch reached the bare remote.
	refs := runGitTestCmd(t, bareDir, "for-each-ref", "--format=%(refname:short)")
	if strings.Contains(refs, branch) {
		t.Fatalf("stale laptop pushed %q to remote despite losing claim; refs=%q", branch, refs)
	}
}

func TestOpenPullRequest_ClaimLostAbortsBeforeCodeHost(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := meithealv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}

	claimedAt := metav1.NewTime(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	claimedTask := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "task-pr-fence",
			Namespace: "meitheal-system",
			UID:       types.UID("uid-pr-1"),
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind: meithealv1alpha1.AgenticTaskKindReview,
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:   "defilantech/meitheal",
				Issue:  88,
				Branch: "meitheal/wl-88/issue-88",
			},
		},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Attempt:      1,
			Phase:        meithealv1alpha1.AgenticTaskPhaseRunning,
			AssignedNode: "macbook-m5",
			ClaimedAt:    &claimedAt,
		},
	}

	// Task was re-claimed by another node before PR creation.
	liveTask := claimedTask.DeepCopy()
	liveTask.Status.Attempt = 2
	liveTask.Status.AssignedNode = "studio-m4"

	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(liveTask).Build()
	ch := &fenceTestCodeHost{}
	executor := &NativeAgentLoopExecutor{Client: k8sClient, CodeHost: ch}

	_, err := executor.openPullRequest(
		ctx, claimedTask, &repo.Auth{Token: "tok"}, t.TempDir(),
		"LGTM", nil, true, "",
	)
	if !errors.Is(err, ErrClaimLost) {
		t.Fatalf("expected ErrClaimLost, got %v", err)
	}
	if ch.ensureCalls != 0 {
		t.Fatalf("expected 0 EnsureChangeRequest calls when claim lost, got %d", ch.ensureCalls)
	}
}

func TestOpenPullRequest_UsesStructuredPlanPRBodyWhenActivePlanPresent(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := meithealv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}

	wl := &meithealv1alpha1.Workload{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "wl-planned-91",
			Namespace: "meitheal-system",
		},
		Status: meithealv1alpha1.WorkloadStatus{
			PlannerModel: "qwen3-8b-local",
			ActivePlan: &meithealv1alpha1.SlicePlanSpec{
				Contract: "Add structured PR descriptions for planner-driven Workloads.",
				Slices: []meithealv1alpha1.PlannedSlice{
					{
						Name:         "pr-renderer",
						Files:        []string{"pkg/agent/githubpr/structured.go"},
						RequiredTest: "TestStructuredPRBody_DeterministicNoTemplateHTML",
					},
				},
			},
		},
	}

	claimedAt := metav1.NewTime(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	task := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "task-review-91",
			Namespace: "meitheal-system",
			UID:       types.UID("uid-91"),
			Labels:    map[string]string{"meitheal.dev/workload": wl.Name},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind: meithealv1alpha1.AgenticTaskKindReview,
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:   "defilantech/meitheal",
				Issue:  91,
				Branch: "meitheal/wl-planned-91/issue-91",
			},
		},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Attempt:      1,
			Phase:        meithealv1alpha1.AgenticTaskPhaseRunning,
			AssignedNode: "studio-m4",
			ClaimedAt:    &claimedAt,
		},
	}

	// Put a messy repo PR template in the workspace to verify StructuredPRBody bypasses it.
	workDir := t.TempDir()
	tplDir := filepath.Join(workDir, ".github")
	if err := os.MkdirAll(tplDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(tplDir, "PULL_REQUEST_TEMPLATE.md"),
		[]byte("<!-- raw comment -->\n- [ ] unchecked box\n"), 0o600,
	); err != nil {
		t.Fatal(err)
	}

	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(wl, task).Build()
	ch := &fenceTestCodeHost{}
	executor := &NativeAgentLoopExecutor{Client: k8sClient, CodeHost: ch}

	url, err := executor.openPullRequest(
		ctx, task, &repo.Auth{Token: "tok"}, workDir,
		"All slices verified against unit tests.", nil, true, "",
	)
	if err != nil {
		t.Fatalf("openPullRequest failed: %v", err)
	}
	if url == "" || ch.ensureCalls != 1 {
		t.Fatalf("expected 1 PR created, got url=%q calls=%d", url, ch.ensureCalls)
	}
	if strings.Contains(ch.lastBody, "<!--") || strings.Contains(ch.lastBody, "- [ ]") {
		t.Fatalf("structured PR body leaked template HTML/checkboxes:\n%s", ch.lastBody)
	}
	for _, want := range []string{
		"## What",
		"Add structured PR descriptions for planner-driven Workloads.",
		"## Slices & Files",
		"`pkg/agent/githubpr/structured.go`",
		"Fixes #91",
		"Assisted-by:",
	} {
		if !strings.Contains(ch.lastBody, want) {
			t.Fatalf("structured PR body missing %q:\n%s", want, ch.lastBody)
		}
	}
}

func TestVerifyClaimOwnership_AbortsWhenTaskCancelledTerminal(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := meithealv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}

	claimedAt := metav1.NewTime(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	claimedTask := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "task-cancel-fence",
			Namespace: "meitheal-system",
			UID:       types.UID("uid-cancel-1"),
		},
		Status: meithealv1alpha1.AgenticTaskStatus{
			Attempt:      1,
			Phase:        meithealv1alpha1.AgenticTaskPhaseRunning,
			AssignedNode: "gb10-ring",
			ClaimedAt:    &claimedAt,
		},
	}

	// Operator cancelled the Workload -> live task marked Failed on same node/attempt.
	liveTask := claimedTask.DeepCopy()
	liveTask.Status.Phase = meithealv1alpha1.AgenticTaskPhaseFailed

	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(liveTask).Build()
	executor := &NativeAgentLoopExecutor{Client: k8sClient}

	if err := executor.verifyClaimOwnership(ctx, claimedTask); !errors.Is(err, ErrClaimLost) {
		t.Fatalf("expected ErrClaimLost when live task is terminal Failed, got %v", err)
	}
}
