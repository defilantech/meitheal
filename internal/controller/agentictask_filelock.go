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
	"path"
	"sort"
	"strings"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

const (
	// conditionTypeFileLock tracks whether a Pending issue-fix task is held
	// behind another active task or Dispatched Workload owning overlapping
	// files in the same repository.
	conditionTypeFileLock = "FileLock"

	// requeueWaitingForFileLock is the requeue cadence while waiting for an
	// overlapping task or Workload to complete.
	requeueWaitingForFileLock = 10 * time.Second
)

// checkFileLock enforces cross-workload (and cross-task) file-overlap
// serialization for issue-fix tasks that declare spec.payload.ownedFiles.
//
// Because AgenticTaskReconciler runs with concurrency 1, checking both active
// AgenticTasks and Dispatched Workloads here prevents two concurrent coders on
// the same repository from modifying overlapping files and colliding at merge:
//
//   - Any non-terminal in-flight (Scheduled/Running/Verifying) issue-fix task
//     on the same repo with overlapping ownedFiles blocks this task.
//   - Any Pending overlapping issue-fix task in another Workload (or
//     standalone) blocks this task iff it is strictly older by
//     (CreationTimestamp, Name), breaking simultaneous ties without deadlock.
//   - Any other Dispatched Workload on the same repo whose status.activePlan
//     claims overlapping files blocks this task even after its coder finished
//     (covering the verify/review/revision window).
func (r *AgenticTaskReconciler) checkFileLock(
	ctx context.Context, task *meithealv1alpha1.AgenticTask,
) (string, error) {
	if task.Spec.Kind != meithealv1alpha1.AgenticTaskKindIssueFix ||
		len(task.Spec.Payload.OwnedFiles) == 0 ||
		strings.TrimSpace(task.Spec.Payload.Repo) == "" {
		return "", nil
	}

	targetRepo := normalizeRepoSlug(task.Spec.Payload.Repo)
	myFiles := normalizedFileSet(task.Spec.Payload.OwnedFiles)
	if len(myFiles) == 0 {
		return "", nil
	}
	myWorkload := task.Labels[labelWorkload]

	var tasks meithealv1alpha1.AgenticTaskList
	if err := r.List(ctx, &tasks, client.InNamespace(task.Namespace)); err != nil {
		return "", fmt.Errorf("list tasks for file lock: %w", err)
	}
	for i := range tasks.Items {
		other := &tasks.Items[i]
		if other.Name == task.Name || !other.DeletionTimestamp.IsZero() {
			continue
		}
		if other.Spec.Kind != meithealv1alpha1.AgenticTaskKindIssueFix ||
			len(other.Spec.Payload.OwnedFiles) == 0 ||
			normalizeRepoSlug(other.Spec.Payload.Repo) != targetRepo {
			continue
		}
		if other.Status.Phase == meithealv1alpha1.AgenticTaskPhaseSucceeded ||
			other.Status.Phase == meithealv1alpha1.AgenticTaskPhaseFailed {
			continue
		}

		overlap := overlappingFiles(myFiles, other.Spec.Payload.OwnedFiles)
		if len(overlap) == 0 {
			continue
		}

		inFlight := other.Status.Phase == meithealv1alpha1.AgenticTaskPhaseScheduled ||
			other.Status.Phase == meithealv1alpha1.AgenticTaskPhaseRunning ||
			other.Status.Phase == meithealv1alpha1.AgenticTaskPhaseVerifying
		if inFlight {
			return fmt.Sprintf("waiting on active task %s owning %s",
				other.Name, strings.Join(overlap, ", ")), nil
		}

		// For two simultaneous Pending tasks across different Workloads (or
		// standalone), let the older one acquire the lock first so they never
		// deadlock. Same-Workload Pending slices rely on explicit DependsOn.
		otherWL := other.Labels[labelWorkload]
		sameWorkload := myWorkload != "" && myWorkload == otherWL
		if !sameWorkload && taskOrderedBefore(other, task) {
			return fmt.Sprintf("waiting on earlier pending task %s owning %s",
				other.Name, strings.Join(overlap, ", ")), nil
		}
	}

	var workloads meithealv1alpha1.WorkloadList
	if err := r.List(ctx, &workloads, client.InNamespace(task.Namespace)); err != nil {
		return "", fmt.Errorf("list workloads for file lock: %w", err)
	}
	for i := range workloads.Items {
		wl := &workloads.Items[i]
		if !wl.DeletionTimestamp.IsZero() || wl.Name == myWorkload {
			continue
		}
		if wl.Status.Phase != meithealv1alpha1.WorkloadPhaseDispatched ||
			wl.Status.ActivePlan == nil ||
			normalizeRepoSlug(wl.Spec.Repo) != targetRepo {
			continue
		}
		var wlFiles []string
		for _, s := range wl.Status.ActivePlan.Slices {
			wlFiles = append(wlFiles, s.Files...)
		}
		if overlap := overlappingFiles(myFiles, wlFiles); len(overlap) > 0 {
			return fmt.Sprintf("waiting on active Workload %s owning %s",
				wl.Name, strings.Join(overlap, ", ")), nil
		}
	}

	return "", nil
}

// waitForDepsAndFileLock gates a Pending task behind its explicit DependsOn
// tasks and any cross-workload file lock on overlapping spec.payload.ownedFiles.
func (r *AgenticTaskReconciler) waitForDepsAndFileLock(
	ctx context.Context, task *meithealv1alpha1.AgenticTask,
) (bool, ctrl.Result, error) {
	allSucceeded, err := r.allDepsSucceeded(ctx, task)
	if err != nil {
		return false, ctrl.Result{}, err
	}
	if !allSucceeded {
		return true, ctrl.Result{RequeueAfter: requeueWaitingForDeps}, nil
	}
	return r.holdForFileLock(ctx, task)
}

// holdForFileLock checks the file lock, surfaces WaitingFileLock when blocked,
// and clears any stale WaitingFileLock condition once the lock is acquired.
func (r *AgenticTaskReconciler) holdForFileLock(
	ctx context.Context, task *meithealv1alpha1.AgenticTask,
) (bool, ctrl.Result, error) {
	blockedMsg, err := r.checkFileLock(ctx, task)
	if err != nil {
		return false, ctrl.Result{}, err
	}
	if blockedMsg != "" {
		changed := apimeta.SetStatusCondition(&task.Status.Conditions, metav1.Condition{
			Type:               conditionTypeFileLock,
			Status:             metav1.ConditionFalse,
			Reason:             "WaitingFileLock",
			Message:            blockedMsg,
			ObservedGeneration: task.Generation,
		})
		if changed {
			if uerr := r.Status().Update(ctx, task); uerr != nil {
				return true, ctrl.Result{}, uerr
			}
		}
		return true, ctrl.Result{RequeueAfter: requeueWaitingForFileLock}, nil
	}

	// Only write LockAcquired when transitioning out of a prior wait so tasks
	// that never contended pay zero extra status writes.
	if cond := apimeta.FindStatusCondition(task.Status.Conditions, conditionTypeFileLock); cond != nil &&
		cond.Status == metav1.ConditionFalse {
		apimeta.SetStatusCondition(&task.Status.Conditions, metav1.Condition{
			Type:               conditionTypeFileLock,
			Status:             metav1.ConditionTrue,
			Reason:             "LockAcquired",
			Message:            "no overlapping active tasks or workloads",
			ObservedGeneration: task.Generation,
		})
		if uerr := r.Status().Update(ctx, task); uerr != nil {
			return false, ctrl.Result{}, uerr
		}
	}
	return false, ctrl.Result{}, nil
}

func normalizeRepoSlug(repo string) string {
	return strings.ToLower(strings.TrimSpace(repo))
}

func normalizedFileSet(files []string) map[string]struct{} {
	out := make(map[string]struct{}, len(files))
	for _, f := range files {
		c := path.Clean(strings.TrimSpace(f))
		if c == "" || c == "." {
			continue
		}
		out[c] = struct{}{}
	}
	return out
}

func overlappingFiles(mine map[string]struct{}, others []string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, f := range others {
		c := path.Clean(strings.TrimSpace(f))
		if _, ok := mine[c]; !ok {
			continue
		}
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func taskOrderedBefore(a, b *meithealv1alpha1.AgenticTask) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Name < b.Name
}
