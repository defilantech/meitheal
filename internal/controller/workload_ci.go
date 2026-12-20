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
	"fmt"
	"math"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	meithealmetrics "github.com/defilantech/meitheal/internal/metrics"
	"github.com/defilantech/meitheal/pkg/agent/githubpr"
)

const (
	ciStateWatching = "Watching"
	ciStateFixing   = "Fixing"
	ciStatePassed   = "Passed"
	ciStateFailed   = "Failed"

	defaultMaxCIIterations            int32 = 2
	defaultCIRegistrationGraceSeconds int32 = 45
	defaultCIPollInterval                   = 25 * time.Second
	maxCIFailingJobsToFetch                 = 2
	maxCILogTailBytesPerJob                 = 6 * 1024
)

// WorkloadCIClient is the GitHub CI + Draft-to-Ready client seam used by
// WorkloadReconciler during WorkloadPhaseVerifyingCI. Production wires
// *githubpr.Client; tests inject a deterministic fake.
type WorkloadCIClient interface {
	EnsurePR(ctx context.Context, owner, repo, head, base, title, body string, draft bool, token string) (*githubpr.Result, error)
	FindPRByHead(ctx context.Context, owner, repo, head, token string) (*githubpr.Result, error)
	FetchCommitCIStatus(ctx context.Context, owner, repo, sha, token string) (githubpr.CommitCIStatus, error)
	FetchActionsJobLogTail(ctx context.Context, owner, repo string, jobID int64, token string, maxBytes int) (string, error)
	MarkPRReadyForReview(ctx context.Context, nodeID, token string) error
}

func shouldWatchCI(w *meithealv1alpha1.Workload) bool {
	return w != nil && w.Spec.WaitForCI != nil && *w.Spec.WaitForCI
}

func effectiveMaxCIIterations(w *meithealv1alpha1.Workload) int32 {
	if w != nil && w.Spec.MaxCIIterations != nil {
		return *w.Spec.MaxCIIterations
	}
	return defaultMaxCIIterations
}

func effectiveCIGrace(w *meithealv1alpha1.Workload) time.Duration {
	secs := defaultCIRegistrationGraceSeconds
	if w != nil && w.Spec.CIRegistrationGraceSeconds != nil {
		secs = *w.Spec.CIRegistrationGraceSeconds
	}
	return time.Duration(secs) * time.Second
}

func (r *WorkloadReconciler) ciPollInterval() time.Duration {
	if r.CIPollInterval > 0 {
		return r.CIPollInterval
	}
	return defaultCIPollInterval
}

func (r *WorkloadReconciler) ciNow() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// latestPushedBranchAndSHA walks SucceededOnTarget children in chronological
// order and returns the most recently pushed branch + commit SHA.
func latestPushedBranchAndSHA(children []meithealv1alpha1.AgenticTask) (branch, sha string) {
	var bestTime time.Time
	for i := range children {
		c := &children[i]
		if !c.SucceededOnTarget() {
			continue
		}
		if strings.TrimSpace(c.Status.Branch) == "" || strings.TrimSpace(c.Status.CommitSHA) == "" {
			continue
		}
		ts := c.CreationTimestamp.Time
		if c.Status.FinishedAt != nil && !c.Status.FinishedAt.IsZero() {
			ts = c.Status.FinishedAt.Time
		}
		if sha == "" || !ts.Before(bestTime) {
			bestTime = ts
			branch = strings.TrimSpace(c.Status.Branch)
			sha = strings.TrimSpace(c.Status.CommitSHA)
		}
	}
	return branch, sha
}

func (r *WorkloadReconciler) resolveCIAuthAndClient(
	ctx context.Context, w *meithealv1alpha1.Workload,
) (WorkloadCIClient, string, string, string, error) {
	owner, repoName, ok := strings.Cut(strings.TrimSpace(w.Spec.Repo), "/")
	if !ok || owner == "" || repoName == "" {
		return nil, "", "", "", fmt.Errorf("invalid workload repo %q", w.Spec.Repo)
	}

	apiBase := defaultGitHubAPIBase
	var token string
	if w.Spec.BoardRef != nil && w.Spec.BoardRef.Name != "" {
		var board meithealv1alpha1.RepositoryBoard
		if err := r.Get(ctx, types.NamespacedName{Namespace: w.Namespace, Name: w.Spec.BoardRef.Name}, &board); err == nil {
			if strings.TrimSpace(board.Spec.APIBaseURL) != "" {
				apiBase = strings.TrimRight(strings.TrimSpace(board.Spec.APIBaseURL), "/")
			}
			if board.Spec.GitHubAuthSecretRef != nil && board.Spec.GitHubAuthSecretRef.Name != "" {
				var sec corev1.Secret
				if err := r.Get(ctx, types.NamespacedName{
					Namespace: w.Namespace,
					Name:      board.Spec.GitHubAuthSecretRef.Name,
				}, &sec); err != nil {
					return nil, "", "", "", fmt.Errorf("read board github auth secret %q: %w", board.Spec.GitHubAuthSecretRef.Name, err)
				}
				gh := r.GitHubClient
				if gh == nil {
					gh = newBoardGitHubClient(nil)
					r.GitHubClient = gh
				}
				tok, err := gh.resolveToken(ctx, apiBase, &sec)
				if err != nil {
					return nil, "", "", "", fmt.Errorf("resolve github token: %w", err)
				}
				token = tok
			}
		}
	}

	ciClient := r.CIClient
	if ciClient == nil {
		c := githubpr.NewClient()
		c.BaseURL = apiBase
		ciClient = c
	}
	return ciClient, owner, repoName, token, nil
}

// reconcileVerifyingCI drives the Draft PR -> GitHub Actions CI watch ->
// automatic failing-CI log feedback loop -> Mark PR Ready lifecycle.
func (r *WorkloadReconciler) reconcileVerifyingCI(
	ctx context.Context,
	w *meithealv1alpha1.Workload,
	children []meithealv1alpha1.AgenticTask,
) (ctrl.Result, error) {
	log := logf.FromContext(ctx).WithName("workload-ci").WithValues("workload", w.Name, "sha", w.Status.HeadSHA)

	ciClient, owner, repoName, token, err := r.resolveCIAuthAndClient(ctx, w)
	if err != nil {
		log.Error(err, "failed to initialize CI client; requeuing")
		return ctrl.Result{RequeueAfter: r.ciPollInterval()}, nil
	}

	patch := client.MergeFrom(w.DeepCopy())
	now := metav1.NewTime(r.ciNow())

	// 1. Ensure a Draft PR exists for HeadBranch (decouples PR opening from
	//    requiring a reviewer stage).
	if w.Status.PullRequestURL == "" || w.Status.PullRequestNodeID == "" {
		baseBranch := strings.TrimSpace(w.Spec.BaseBranch)
		if baseBranch == "" {
			baseBranch = "main"
		}
		prRes, prErr := ciClient.FindPRByHead(ctx, owner, repoName, w.Status.HeadBranch, token)
		if prErr != nil {
			log.Error(prErr, "lookup PR by head failed; requeuing")
			return ctrl.Result{RequeueAfter: r.ciPollInterval()}, nil
		}
		if prRes == nil || prRes.URL == "" {
			title := strings.TrimSpace(w.Spec.Intent)
			if nl := strings.IndexByte(title, '\n'); nl >= 0 {
				title = title[:nl]
			}
			if len(title) > 72 {
				title = strings.TrimSpace(title[:72])
			}
			if title == "" {
				title = "Meitheal: " + w.Name
			}
			body := fmt.Sprintf("Automated draft pull request opened by Meitheal for Workload `%s`.\n\n"+
				"Meitheal is watching repository CI checks on `%s` and will mark this PR Ready for Review once CI passes.",
				w.Name, w.Status.HeadSHA)
			prRes, prErr = ciClient.EnsurePR(ctx, owner, repoName, w.Status.HeadBranch, baseBranch, title, body, true, token)
			if prErr != nil {
				log.Error(prErr, "open draft PR failed; requeuing")
				return ctrl.Result{RequeueAfter: r.ciPollInterval()}, nil
			}
		}
		if prRes != nil {
			w.Status.PullRequestURL = prRes.URL
			if prRes.Number > 0 && prRes.Number <= math.MaxInt32 {
				w.Status.PullRequestNumber = int32(prRes.Number)
			}
			w.Status.PullRequestNodeID = prRes.NodeID
		}
	}

	if w.Status.CIGraceStartedAt == nil {
		w.Status.CIGraceStartedAt = &now
	}

	// 2. Poll real GitHub Actions check-runs + commit statuses for HeadSHA.
	ciStatus, err := ciClient.FetchCommitCIStatus(ctx, owner, repoName, w.Status.HeadSHA, token)
	if err != nil {
		log.Error(err, "fetch commit CI status failed; requeuing")
		w.Status.CIState = ciStateWatching
		w.Status.Phase = meithealv1alpha1.WorkloadPhaseVerifyingCI
		_ = r.Status().Patch(ctx, w, patch)
		return ctrl.Result{RequeueAfter: r.ciPollInterval()}, nil
	}

	switch ciStatus.State {
	case githubpr.CIPending:
		w.Status.Phase = meithealv1alpha1.WorkloadPhaseVerifyingCI
		w.Status.CIState = ciStateWatching
		setCondition(&w.Status.Conditions, metav1.Condition{
			Type:               conditionTypeCompleted,
			Status:             metav1.ConditionFalse,
			Reason:             "VerifyingCI",
			Message:            fmt.Sprintf("Waiting on %d pending CI check(s) for %s", ciStatus.PendingCount, shortSHA(w.Status.HeadSHA)),
			LastTransitionTime: now,
		})
		if err := r.Status().Patch(ctx, w, patch); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: r.ciPollInterval()}, nil

	case githubpr.CINoChecks:
		elapsed := r.ciNow().Sub(w.Status.CIGraceStartedAt.Time)
		grace := effectiveCIGrace(w)
		if elapsed < grace {
			w.Status.Phase = meithealv1alpha1.WorkloadPhaseVerifyingCI
			w.Status.CIState = ciStateWatching
			if err := r.Status().Patch(ctx, w, patch); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: r.ciPollInterval()}, nil
		}
		// Grace period elapsed with no CI checks configured: treat as passed.
		return r.completeWorkloadCIPassed(ctx, w, patch, ciClient, token, now, "no CI checks registered within grace period")

	case githubpr.CIPassed:
		return r.completeWorkloadCIPassed(ctx, w, patch, ciClient, token, now,
			fmt.Sprintf("all %d CI check(s) passed", ciStatus.TotalChecks))

	case githubpr.CIFailed:
		feedback := r.collectCIFailureFeedback(ctx, ciClient, owner, repoName, token, ciStatus)
		w.Status.CIFailureSummary = truncateCIFeedback(feedback, 1024)

		maxIter := effectiveMaxCIIterations(w)
		if w.Status.CIIteration < maxIter && r.canEmitCIFixTask(w, children) {
			nextIter := w.Status.CIIteration + 1
			taskRef, cerr := r.createCIFixTask(ctx, w, children, nextIter, feedback)
			if cerr != nil {
				return ctrl.Result{}, fmt.Errorf("create CI fix task: %w", cerr)
			}
			w.Status.CIIteration = nextIter
			w.Status.CIState = ciStateFixing
			w.Status.CIGraceStartedAt = nil
			w.Status.Phase = meithealv1alpha1.WorkloadPhaseDispatched
			w.Status.Tasks = append(w.Status.Tasks, taskRef)
			setCondition(&w.Status.Conditions, metav1.Condition{
				Type:               conditionTypeCompleted,
				Status:             metav1.ConditionFalse,
				Reason:             "CIFixDispatched",
				Message:            fmt.Sprintf("CI failed on %s; dispatched automatic fix iteration %d/%d", shortSHA(w.Status.HeadSHA), nextIter, maxIter),
				LastTransitionTime: now,
			})
			if err := r.Status().Patch(ctx, w, patch); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{}, nil
		}

		// Budget exhausted: keep PR as Draft and fail the Workload clearly.
		prevPhase := w.Status.Phase
		w.Status.CIState = ciStateFailed
		w.Status.Phase = meithealv1alpha1.WorkloadPhaseFailed
		setCondition(&w.Status.Conditions, metav1.Condition{
			Type:               conditionTypeCompleted,
			Status:             metav1.ConditionFalse,
			Reason:             "CIFailed",
			Message:            fmt.Sprintf("CI failed on %s after %d fix iteration(s); PR remains Draft", shortSHA(w.Status.HeadSHA), w.Status.CIIteration),
			LastTransitionTime: now,
		})
		setDispatchedTerminal(&w.Status.Conditions, "CIFailed", now)
		if prevPhase != meithealv1alpha1.WorkloadPhaseFailed {
			meithealmetrics.RecordWorkloadOutcome("failed")
		}
		if err := r.Status().Patch(ctx, w, patch); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	return ctrl.Result{RequeueAfter: r.ciPollInterval()}, nil
}

func (r *WorkloadReconciler) completeWorkloadCIPassed(
	ctx context.Context,
	w *meithealv1alpha1.Workload,
	patch client.Patch,
	ciClient WorkloadCIClient,
	token string,
	now metav1.Time,
	reasonMsg string,
) (ctrl.Result, error) {
	log := logf.FromContext(ctx).WithName("workload-ci").WithValues("workload", w.Name)
	if w.Status.PullRequestNodeID != "" {
		if err := ciClient.MarkPRReadyForReview(ctx, w.Status.PullRequestNodeID, token); err != nil {
			log.Error(err, "mark PR ready for review failed; continuing to Completed", "nodeID", w.Status.PullRequestNodeID)
		}
	}
	prevPhase := w.Status.Phase
	w.Status.CIState = ciStatePassed
	w.Status.CIFailureSummary = ""
	w.Status.Phase = meithealv1alpha1.WorkloadPhaseCompleted
	setCondition(&w.Status.Conditions, metav1.Condition{
		Type:               conditionTypeCompleted,
		Status:             metav1.ConditionTrue,
		Reason:             "CIPassed",
		Message:            fmt.Sprintf("%s on %s", reasonMsg, shortSHA(w.Status.HeadSHA)),
		LastTransitionTime: now,
	})
	setDispatchedTerminal(&w.Status.Conditions, "CIPassed", now)
	if prevPhase != meithealv1alpha1.WorkloadPhaseCompleted {
		meithealmetrics.RecordWorkloadOutcome("completed")
	}
	if err := r.Status().Patch(ctx, w, patch); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *WorkloadReconciler) collectCIFailureFeedback(
	ctx context.Context,
	ciClient WorkloadCIClient,
	owner, repoName, token string,
	st githubpr.CommitCIStatus,
) string {
	var b strings.Builder
	b.WriteString("Repository GitHub CI checks failed on the draft PR branch. Fix every failure below, run the repository checks locally if available, and resubmit.\n\n")
	fetchedLogs := 0
	for _, fc := range st.FailedChecks {
		fmt.Fprintf(&b, "## Failing Check: %s (%s)\n", fc.Name, fc.Conclusion)
		if fc.DetailsURL != "" {
			fmt.Fprintf(&b, "URL: %s\n", fc.DetailsURL)
		}
		if fc.Summary != "" {
			fmt.Fprintf(&b, "Summary:\n%s\n", fc.Summary)
		}
		if fc.JobID > 0 && fetchedLogs < maxCIFailingJobsToFetch {
			fetchedLogs++
			if logTail, err := ciClient.FetchActionsJobLogTail(ctx, owner, repoName, fc.JobID, token, maxCILogTailBytesPerJob); err == nil && logTail != "" {
				fmt.Fprintf(&b, "Job Log Tail:\n```\n%s\n```\n", logTail)
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

func (r *WorkloadReconciler) canEmitCIFixTask(w *meithealv1alpha1.Workload, children []meithealv1alpha1.AgenticTask) bool {
	return resolveCIFixAgentRef(w, children) != nil
}

func resolveCIFixAgentRef(w *meithealv1alpha1.Workload, children []meithealv1alpha1.AgenticTask) *corev1.LocalObjectReference {
	if w.Spec.RevisionCoderAgentRef != nil && w.Spec.RevisionCoderAgentRef.Name != "" {
		return w.Spec.RevisionCoderAgentRef
	}
	if w.Spec.CoderAgentRef != nil && w.Spec.CoderAgentRef.Name != "" {
		return w.Spec.CoderAgentRef
	}
	for i := range children {
		if children[i].Spec.Kind == meithealv1alpha1.AgenticTaskKindIssueFix && children[i].Spec.AgentRef != nil {
			return children[i].Spec.AgentRef
		}
	}
	return nil
}

func (r *WorkloadReconciler) createCIFixTask(
	ctx context.Context,
	w *meithealv1alpha1.Workload,
	children []meithealv1alpha1.AgenticTask,
	iteration int32,
	ciFeedback string,
) (corev1.ObjectReference, error) {
	agentRef := resolveCIFixAgentRef(w, children)
	stepName := fmt.Sprintf("cifix-%d", iteration)
	taskName := absoluteTaskName(w.Name, stepName)

	var issueNum int32
	if len(w.Spec.Issues) == 1 {
		issueNum = w.Spec.Issues[0]
	}
	var ownedFiles []string
	for i := range children {
		if children[i].Spec.Kind == meithealv1alpha1.AgenticTaskKindIssueFix && len(children[i].Spec.Payload.OwnedFiles) > 0 {
			ownedFiles = append(ownedFiles, children[i].Spec.Payload.OwnedFiles...)
		}
	}

	task := &meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      taskName,
			Namespace: w.Namespace,
			Labels: map[string]string{
				labelWorkload: w.Name,
				labelStep:     stepName,
			},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind:          meithealv1alpha1.AgenticTaskKindIssueFix,
			AgentRef:      agentRef.DeepCopy(),
			GateProfile:   w.Spec.GateProfile.DeepCopy(),
			ScanGate:      w.Spec.ScanGate.DeepCopy(),
			Workspace:     w.Spec.Workspace.DeepCopy(),
			Runtime:       w.Spec.Runtime,
			MCPEnabled:    w.Spec.MCPEnabled,
			VerdictPolicy: w.Spec.VerdictPolicy.DeepCopy(),
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:             w.Spec.Repo,
				Issue:            issueNum,
				BaseBranch:       w.Spec.BaseBranch,
				Branch:           w.Status.HeadBranch,
				ReviseFromBranch: w.Status.HeadBranch,
				BranchStrategy:   meithealv1alpha1.BranchStrategyRebase,
				AllowOverwrite:   true,
				OwnedFiles:       ownedFiles,
				Prompt:           ciFeedback,
			},
		},
	}
	if err := controllerutil.SetControllerReference(w, task, r.Scheme); err != nil {
		return corev1.ObjectReference{}, err
	}
	if err := r.Create(ctx, task); err != nil && !apierrors.IsAlreadyExists(err) {
		return corev1.ObjectReference{}, err
	}
	return corev1.ObjectReference{
		APIVersion: meithealv1alpha1.GroupVersion.String(),
		Kind:       "AgenticTask",
		Namespace:  task.Namespace,
		Name:       task.Name,
	}, nil
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

func truncateCIFeedback(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}
