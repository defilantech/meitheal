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

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

const (
	conditionDecisionAnswered = "Answered"
)

// DecisionReconciler maintains Decision status lifecycle state (Pending ->
// Answered) and surfaces the Answered condition so kubectl, the CLI, and
// meitheal-board always observe a consistent phase. Terminal phases (Applied,
// Expired, Dismissed) written by consuming controllers or agents are left
// untouched.
type DecisionReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=meitheal.dev,resources=decisions,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=meitheal.dev,resources=decisions/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=meitheal.dev,resources=decisions/finalizers,verbs=update

// Reconcile synchronizes Decision.status.phase and the Answered condition with
// Decision.spec.resolution.
func (r *DecisionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var d meithealv1alpha1.Decision
	if err := r.Get(ctx, req.NamespacedName, &d); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	switch d.Status.Phase {
	case meithealv1alpha1.DecisionPhaseApplied,
		meithealv1alpha1.DecisionPhaseExpired,
		meithealv1alpha1.DecisionPhaseDismissed:
		return ctrl.Result{}, nil
	}

	targetPhase := meithealv1alpha1.DecisionPhasePending
	cond := metav1.Condition{
		Type:               conditionDecisionAnswered,
		Status:             metav1.ConditionFalse,
		Reason:             "AwaitingHuman",
		Message:            "Decision is parked awaiting a human resolution.",
		ObservedGeneration: d.Generation,
	}
	if d.Spec.Resolution != nil {
		targetPhase = meithealv1alpha1.DecisionPhaseAnswered
		cond.Status = metav1.ConditionTrue
		cond.Reason = "HumanAnswered"
		cond.Message = "Human resolution recorded and awaiting consumption."
	}

	changed := d.Status.Phase != targetPhase
	d.Status.Phase = targetPhase
	if apimeta.SetStatusCondition(&d.Status.Conditions, cond) {
		changed = true
	}
	if changed {
		log.V(1).Info("updating Decision status", "decision", d.Name, "phase", d.Status.Phase)
		if err := r.Status().Update(ctx, &d); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

// SetupWithManager registers DecisionReconciler with the manager.
func (r *DecisionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&meithealv1alpha1.Decision{}).
		Named("decision").
		Complete(r)
}
