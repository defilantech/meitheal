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
	"net/http"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

const (
	// BoardLabel links board-created Workloads back to their RepositoryBoard.
	BoardLabel = "meitheal.dev/board"
	// BoardIssueLabel records the GitHub issue number for a board-dispatched Workload.
	BoardIssueLabel = "meitheal.dev/issue"

	boardCondSynced       = "Synced"
	boardCondAuthReady    = "AuthReady"
	boardCondAutoDispatch = "AutoDispatch"
)

// RepositoryBoardReconciler synchronizes open GitHub issues and pull requests
// into RepositoryBoard.status using ETag conditional requests, links active
// Workloads, and performs maintainer-verified auto-dispatch when configured.
type RepositoryBoardReconciler struct {
	client.Client
	// APIReader performs direct uncached Secret GETs so the operator only
	// requires least-privilege `get` on secrets (never list/watch). Falls back
	// to Client when unset (unit tests).
	APIReader  client.Reader
	Scheme     *runtime.Scheme
	HTTPClient *http.Client

	gh *boardGitHubClient
}

func (r *RepositoryBoardReconciler) githubClient() *boardGitHubClient {
	if r.gh == nil {
		r.gh = newBoardGitHubClient(r.HTTPClient)
	}
	return r.gh
}

// +kubebuilder:rbac:groups=meitheal.dev,resources=repositoryboards,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=meitheal.dev,resources=repositoryboards/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=meitheal.dev,resources=repositoryboards/finalizers,verbs=update
// +kubebuilder:rbac:groups=meitheal.dev,resources=workloads,verbs=get;list;watch;create
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get

func (r *RepositoryBoardReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var board meithealv1alpha1.RepositoryBoard
	if err := r.Get(ctx, req.NamespacedName, &board); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	pollInterval := board.Spec.Sync.EffectivePollInterval()
	apiBase := strings.TrimSpace(board.Spec.APIBaseURL)
	if apiBase == "" {
		apiBase = defaultGitHubAPIBase
	}

	token, authErr := r.resolveBoardToken(ctx, &board, apiBase)
	if authErr != nil {
		logger.Error(authErr, "failed to resolve GitHub credentials", "board", board.Name)
		apimeta.SetStatusCondition(&board.Status.Conditions, metav1.Condition{
			Type:               boardCondAuthReady,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: board.Generation,
			Reason:             "AuthError",
			Message:            authErr.Error(),
		})
		apimeta.SetStatusCondition(&board.Status.Conditions, metav1.Condition{
			Type:               boardCondSynced,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: board.Generation,
			Reason:             "AuthError",
			Message:            "Cannot poll GitHub without valid credentials",
		})
		if err := r.Status().Update(ctx, &board); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: pollInterval}, nil
	}

	apimeta.SetStatusCondition(&board.Status.Conditions, metav1.Condition{
		Type:               boardCondAuthReady,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: board.Generation,
		Reason:             "Ready",
		Message:            authReadyMessage(&board),
	})

	issues, issuesETag, issuesNotMod, err := r.githubClient().listOpenIssues(
		ctx, apiBase, board.Spec.Repo, token, board.Status.IssuesETag, board.Spec.Sync,
	)
	if err != nil {
		return r.recordSyncError(ctx, &board, pollInterval, fmt.Sprintf("issues sync failed: %v", err))
	}
	if !issuesNotMod {
		board.Status.Issues = issues
		board.Status.IssuesETag = issuesETag
	}

	prs, prsETag, prsNotMod, err := r.githubClient().listOpenPRs(
		ctx, apiBase, board.Spec.Repo, token, board.Status.PRsETag,
	)
	if err != nil {
		return r.recordSyncError(ctx, &board, pollInterval, fmt.Sprintf("pulls sync failed: %v", err))
	}
	if !prsNotMod {
		board.Status.PullRequests = prs
		board.Status.PRsETag = prsETag
	}

	wlByIssue, activeRuns, err := r.indexWorkloads(ctx, &board)
	if err != nil {
		return ctrl.Result{}, err
	}

	if err := r.handleAutoDispatch(ctx, &board, apiBase, token, wlByIssue); err != nil {
		return ctrl.Result{}, err
	}

	for i := range board.Status.Issues {
		if wlName, ok := wlByIssue[board.Status.Issues[i].Number]; ok {
			board.Status.Issues[i].WorkloadName = wlName
		} else {
			board.Status.Issues[i].WorkloadName = ""
		}
	}

	now := metav1.Now()
	board.Status.LastSyncTime = &now
	board.Status.OpenIssues = clampInt32(len(board.Status.Issues))
	board.Status.OpenPRs = clampInt32(len(board.Status.PullRequests))
	board.Status.ActiveRuns = activeRuns

	apimeta.SetStatusCondition(&board.Status.Conditions, metav1.Condition{
		Type:               boardCondSynced,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: board.Generation,
		Reason:             "Synced",
		Message: fmt.Sprintf("Synced %d open issues and %d open PRs",
			board.Status.OpenIssues, board.Status.OpenPRs),
	})

	if err := r.Status().Update(ctx, &board); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: pollInterval}, nil
}

func (r *RepositoryBoardReconciler) resolveBoardToken(
	ctx context.Context, board *meithealv1alpha1.RepositoryBoard, apiBase string,
) (string, error) {
	if board.Spec.GitHubAuthSecretRef == nil || strings.TrimSpace(board.Spec.GitHubAuthSecretRef.Name) == "" {
		return "", nil
	}
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	var secret corev1.Secret
	key := types.NamespacedName{
		Namespace: board.Namespace,
		Name:      board.Spec.GitHubAuthSecretRef.Name,
	}
	if err := reader.Get(ctx, key, &secret); err != nil {
		return "", fmt.Errorf("read gitHubAuthSecretRef %q: %w", key.Name, err)
	}
	return r.githubClient().resolveToken(ctx, apiBase, &secret)
}

func authReadyMessage(board *meithealv1alpha1.RepositoryBoard) string {
	if board.Spec.GitHubAuthSecretRef == nil || board.Spec.GitHubAuthSecretRef.Name == "" {
		return "Using unauthenticated GitHub requests"
	}
	return fmt.Sprintf("Resolved credentials from Secret %q", board.Spec.GitHubAuthSecretRef.Name)
}

func (r *RepositoryBoardReconciler) recordSyncError(
	ctx context.Context, board *meithealv1alpha1.RepositoryBoard, pollInterval time.Duration, msg string,
) (ctrl.Result, error) {
	apimeta.SetStatusCondition(&board.Status.Conditions, metav1.Condition{
		Type:               boardCondSynced,
		Status:             metav1.ConditionFalse,
		ObservedGeneration: board.Generation,
		Reason:             "SyncError",
		Message:            msg,
	})
	if err := r.Status().Update(ctx, board); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: pollInterval}, nil
}

func (r *RepositoryBoardReconciler) indexWorkloads(
	ctx context.Context, board *meithealv1alpha1.RepositoryBoard,
) (map[int32]string, int32, error) {
	var wlList meithealv1alpha1.WorkloadList
	if err := r.List(ctx, &wlList, client.InNamespace(board.Namespace)); err != nil {
		return nil, 0, fmt.Errorf("list workloads: %w", err)
	}
	byIssue := make(map[int32]string)
	byIssueTime := make(map[int32]time.Time)
	var active int32
	for i := range wlList.Items {
		wl := &wlList.Items[i]
		if !strings.EqualFold(wl.Spec.Repo, board.Spec.Repo) {
			continue
		}
		if wl.Status.Phase != meithealv1alpha1.WorkloadPhaseCompleted &&
			wl.Status.Phase != meithealv1alpha1.WorkloadPhaseFailed {
			active++
		}
		for _, num := range wl.Spec.Issues {
			prevTime, seen := byIssueTime[num]
			if !seen || wl.CreationTimestamp.Time.After(prevTime) {
				byIssue[num] = wl.Name
				byIssueTime[num] = wl.CreationTimestamp.Time
			}
		}
	}
	return byIssue, active, nil
}

func (r *RepositoryBoardReconciler) handleAutoDispatch(
	ctx context.Context,
	board *meithealv1alpha1.RepositoryBoard,
	apiBase, token string,
	wlByIssue map[int32]string,
) error {
	label := strings.TrimSpace(board.Spec.Sync.AutoDispatchLabel)
	if label == "" {
		return nil
	}
	logger := log.FromContext(ctx)
	var skipped []string
	var dispatched int

	for _, issue := range board.Status.Issues {
		if !hasLabelFold(issue.Labels, label) {
			continue
		}
		if _, exists := wlByIssue[issue.Number]; exists {
			continue
		}
		verified, actor, err := r.githubClient().verifyLabelMaintainer(
			ctx, apiBase, board.Spec.Repo, token, issue.Number, label,
		)
		if err != nil || !verified {
			logger.Info("skipping auto-dispatch: label actor not verified as repository maintainer",
				"board", board.Name, "issue", issue.Number, "label", label, "actor", actor, "err", err)
			skipped = append(skipped, fmt.Sprintf("#%d", issue.Number))
			continue
		}
		wl := buildBoardWorkload(board, issue)
		if err := r.Create(ctx, wl); err != nil {
			if apierrors.IsAlreadyExists(err) {
				wlByIssue[issue.Number] = wl.Name
				continue
			}
			return fmt.Errorf("auto-dispatch workload for issue #%d: %w", issue.Number, err)
		}
		wlByIssue[issue.Number] = wl.Name
		dispatched++
	}

	if len(skipped) > 0 {
		apimeta.SetStatusCondition(&board.Status.Conditions, metav1.Condition{
			Type:               boardCondAutoDispatch,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: board.Generation,
			Reason:             "UntrustedLabelActor",
			Message:            "Skipped auto-dispatch for unverified label actors on issues: " + strings.Join(skipped, ", "),
		})
	} else {
		apimeta.SetStatusCondition(&board.Status.Conditions, metav1.Condition{
			Type:               boardCondAutoDispatch,
			Status:             metav1.ConditionTrue,
			ObservedGeneration: board.Generation,
			Reason:             "Active",
			Message:            fmt.Sprintf("Watching label %q (dispatched %d this cycle)", label, dispatched),
		})
	}
	return nil
}

// buildBoardWorkload constructs a Workload for a single issue using the board's
// defaults and fail-closed cloud planner policy.
func buildBoardWorkload(
	board *meithealv1alpha1.RepositoryBoard, issue meithealv1alpha1.SyncedIssue,
) *meithealv1alpha1.Workload {
	allowCloud := board.Spec.Defaults.CloudPlannersAllowed()
	name := fmt.Sprintf("%s-issue-%d", board.Name, issue.Number)
	if len(name) > 63 {
		suffix := fmt.Sprintf("-issue-%d", issue.Number)
		name = strings.TrimRight(board.Name[:63-len(suffix)], "-") + suffix
	}
	return &meithealv1alpha1.Workload{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: board.Namespace,
			Labels: map[string]string{
				BoardLabel:      board.Name,
				BoardIssueLabel: strconv.Itoa(int(issue.Number)),
			},
		},
		Spec: meithealv1alpha1.WorkloadSpec{
			Intent:                      fmt.Sprintf("Issue #%d: %s", issue.Number, issue.Title),
			Repo:                        board.Spec.Repo,
			BaseBranch:                  board.Spec.EffectiveDefaultBranch(),
			Issues:                      []int32{issue.Number},
			BoardRef:                    &corev1.LocalObjectReference{Name: board.Name},
			GateProfile:                 board.Spec.GateProfile.DeepCopy(),
			ScanGate:                    board.Spec.ScanGate.DeepCopy(),
			Workspace:                   board.Spec.Workspace.DeepCopy(),
			Runtime:                     board.Spec.Defaults.Runtime,
			WaitForCI:                   board.Spec.Defaults.WaitForCI,
			MaxCIIterations:             board.Spec.Defaults.MaxCIIterations,
			CIRegistrationGraceSeconds:  board.Spec.Defaults.CIRegistrationGraceSeconds,
			PlannerAgentRef:             board.Spec.Defaults.PlannerAgentRef.DeepCopy(),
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
			RequirePlanApproval:         board.Spec.Defaults.RequirePlanApproval,
			OpenPullRequest:             board.Spec.Defaults.OpenPullRequest,
			VerdictPolicy:               board.Spec.Defaults.VerdictPolicy.DeepCopy(),
		},
	}
}

func clampInt32(n int) int32 {
	if n <= 0 {
		return 0
	}
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(n)
}

// SetupWithManager registers the RepositoryBoardReconciler with the manager.
func (r *RepositoryBoardReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&meithealv1alpha1.RepositoryBoard{}).
		Named("repositoryboard").
		Complete(r)
}
