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
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/agent/githubpr"
)

// ErrClaimLost is returned by verifyClaimOwnership when a live read of the
// AgenticTask shows the task was deleted, expired, or re-claimed by another
// node/attempt (for example, a laptop waking from sleep after claim expiry).
var ErrClaimLost = errors.New("task claim lost before external side effect")

// verifyClaimOwnership checks live cluster state immediately before an
// irreversible external side effect (git push or opening/updating a PR).
// Mirrors AgenticTaskWatcher.ownsClaim so a waking laptop whose claim was
// re-dispatched can never push over the new owner's branch.
//
// No-op when e.Client is nil or the task was never claimed (standalone unit
// tests without a Kubernetes apiserver).
func (e *NativeAgentLoopExecutor) verifyClaimOwnership(
	ctx context.Context, claimed *meithealv1alpha1.AgenticTask,
) error {
	if e.Client == nil || claimed == nil ||
		claimed.Status.AssignedNode == "" || claimed.Status.ClaimedAt == nil {
		return nil
	}
	var fresh meithealv1alpha1.AgenticTask
	key := types.NamespacedName{Namespace: claimed.Namespace, Name: claimed.Name}
	if err := e.Client.Get(ctx, key, &fresh); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: task %s was deleted", ErrClaimLost, key)
		}
		return fmt.Errorf("verify claim ownership for %s: %w", key, err)
	}
	if fresh.Status.Phase == meithealv1alpha1.AgenticTaskPhaseFailed ||
		fresh.Status.Phase == meithealv1alpha1.AgenticTaskPhaseSucceeded {
		return fmt.Errorf("%w: task %s is already terminal (%s)", ErrClaimLost, key, fresh.Status.Phase)
	}
	owned := fresh.UID == claimed.UID &&
		fresh.Status.Attempt == claimed.Status.Attempt &&
		fresh.Status.AssignedNode == claimed.Status.AssignedNode &&
		fresh.Status.ClaimedAt != nil &&
		fresh.Status.ClaimedAt.Equal(claimed.Status.ClaimedAt)
	if !owned {
		return fmt.Errorf(
			"%w: claimed (node=%s attempt=%d), live (node=%s attempt=%d)",
			ErrClaimLost,
			claimed.Status.AssignedNode, claimed.Status.Attempt,
			fresh.Status.AssignedNode, fresh.Status.Attempt,
		)
	}
	return nil
}

func (e *NativeAgentLoopExecutor) claimLostResult(
	start time.Time, tref corev1.ObjectReference, lr *LoopResult, branch string, err error,
) *Result {
	r := NewResult(e.Kind(), meithealv1alpha1.AgenticTaskVerdictIncomplete,
		"aborted push: "+err.Error(), time.Since(start))
	r.FailureReason = meithealv1alpha1.FailureInfrastructureError
	r.Extra = map[string]any{
		"outcome":       "CLAIM-LOST",
		"claimLost":     true,
		"branch":        branch,
		"transcriptRef": objRefAsMap(tref),
	}
	if lr != nil {
		r.Extra["turnCount"] = lr.Turns
	}
	return r
}

// structuredPlanPRBody checks whether the task's owning Workload carries a
// validated Status.ActivePlan and, when present, renders a deterministic,
// template-free PR description directly from the plan and review summary.
func (e *NativeAgentLoopExecutor) structuredPlanPRBody(
	ctx context.Context,
	task *meithealv1alpha1.AgenticTask,
	reviewSummary string,
) string {
	if e.Client == nil || task == nil {
		return ""
	}
	wlName := task.Labels["meitheal.dev/workload"]
	if wlName == "" {
		wlName = workloadOwnerName(task)
	}
	if wlName == "" {
		return ""
	}
	var wl meithealv1alpha1.Workload
	if err := e.Client.Get(ctx, types.NamespacedName{Namespace: task.Namespace, Name: wlName}, &wl); err != nil {
		return ""
	}
	if wl.Status.ActivePlan == nil {
		return ""
	}
	slices := make([]githubpr.StructuredPRSlice, 0, len(wl.Status.ActivePlan.Slices))
	for _, s := range wl.Status.ActivePlan.Slices {
		slices = append(slices, githubpr.StructuredPRSlice{
			Name:         s.Name,
			Files:        s.Files,
			RequiredTest: s.RequiredTest,
		})
	}
	return githubpr.StructuredPRBody(githubpr.StructuredPRInput{
		Contract:      wl.Status.ActivePlan.Contract,
		Slices:        slices,
		ReviewSummary: reviewSummary,
		Issue:         task.Spec.Payload.Issue,
		Workload:      wl.Name,
		PlannerModel:  wl.Status.PlannerModel,
	})
}
