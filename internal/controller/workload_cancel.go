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

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

const (
	cancelRequestedAnnotation = "meitheal.dev/cancel-requested"
	cancelledByAnnotation     = "meitheal.dev/cancelled-by"
)

func isCancelRequested(workload *meithealv1alpha1.Workload) bool {
	return workload.Annotations[cancelRequestedAnnotation] == "true"
}

// reconcileCancelledWorkload handles operator cancellation stamped via
// meitheal.dev/cancel-requested=true (e.g. from meitheal-board's Cancel button).
// It is idempotent and never overwrites an already-terminal Workload:
//   - Non-terminal child AgenticTasks are marked Failed/Skipped so pending tasks
//     stop scheduling and running agents trip pre-push claim fencing.
//   - Pending Decisions for this Workload are Dismissed so the inbox clears.
//   - The Workload moves to Phase=Failed with Ready=False (Reason=Cancelled).
func (r *WorkloadReconciler) reconcileCancelledWorkload(
	ctx context.Context,
	workload *meithealv1alpha1.Workload,
	children []meithealv1alpha1.AgenticTask,
) (ctrl.Result, error) {
	if workload.Status.Phase == meithealv1alpha1.WorkloadPhaseCompleted ||
		workload.Status.Phase == meithealv1alpha1.WorkloadPhaseFailed {
		return ctrl.Result{}, nil
	}

	now := metav1.Now()
	actor := workload.Annotations[cancelledByAnnotation]
	msg := "Cancelled by operator"
	if actor != "" {
		msg = fmt.Sprintf("Cancelled by %s", actor)
	}

	for i := range children {
		child := &children[i]
		if child.Status.Phase == meithealv1alpha1.AgenticTaskPhaseSucceeded ||
			child.Status.Phase == meithealv1alpha1.AgenticTaskPhaseFailed {
			continue
		}
		patch := client.MergeFrom(child.DeepCopy())
		child.Status.Phase = meithealv1alpha1.AgenticTaskPhaseFailed
		child.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictSkipped
		child.Status.FinishedAt = &now
		apimeta.SetStatusCondition(&child.Status.Conditions, metav1.Condition{
			Type:               "Ready",
			Status:             metav1.ConditionFalse,
			ObservedGeneration: child.Generation,
			Reason:             "Cancelled",
			Message:            msg,
		})
		if err := r.Status().Patch(ctx, child, patch); err != nil {
			return ctrl.Result{}, fmt.Errorf("cancel child task %s: %w", child.Name, err)
		}
	}

	if err := r.dismissWorkloadDecisions(ctx, workload, msg); err != nil {
		return ctrl.Result{}, err
	}

	patch := client.MergeFrom(workload.DeepCopy())
	workload.Status.Phase = meithealv1alpha1.WorkloadPhaseFailed
	workload.Status.PendingDecisions = 0
	apimeta.SetStatusCondition(&workload.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             metav1.ConditionFalse,
		ObservedGeneration: workload.Generation,
		Reason:             "Cancelled",
		Message:            msg,
	})
	if err := r.Status().Patch(ctx, workload, patch); err != nil {
		return ctrl.Result{}, fmt.Errorf("mark workload cancelled: %w", err)
	}
	if r.Recorder != nil {
		r.Recorder.Eventf(workload, nil, "Normal", "Cancelled", "Cancel", "%s", msg)
	}
	return ctrl.Result{}, nil
}

func (r *WorkloadReconciler) dismissWorkloadDecisions(
	ctx context.Context, workload *meithealv1alpha1.Workload, reason string,
) error {
	var list meithealv1alpha1.DecisionList
	if err := r.List(ctx, &list, client.InNamespace(workload.Namespace)); err != nil {
		return fmt.Errorf("list decisions for cancel: %w", err)
	}
	for i := range list.Items {
		d := &list.Items[i]
		if d.Spec.WorkloadRef == nil || d.Spec.WorkloadRef.Name != workload.Name {
			continue
		}
		if d.Status.Phase != "" && d.Status.Phase != meithealv1alpha1.DecisionPhasePending {
			continue
		}
		patch := client.MergeFrom(d.DeepCopy())
		d.Status.Phase = meithealv1alpha1.DecisionPhaseDismissed
		apimeta.SetStatusCondition(&d.Status.Conditions, metav1.Condition{
			Type:               "Resolved",
			Status:             metav1.ConditionFalse,
			ObservedGeneration: d.Generation,
			Reason:             "WorkloadCancelled",
			Message:            reason,
		})
		if err := r.Status().Patch(ctx, d, patch); err != nil {
			return fmt.Errorf("dismiss decision %s: %w", d.Name, err)
		}
	}
	return nil
}
