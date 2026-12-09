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

package webhook

import (
	"context"
	"reflect"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

// +kubebuilder:webhook:path=/validate-meitheal-dev-v1alpha1-decision,mutating=false,failurePolicy=fail,sideEffects=None,groups=meitheal.dev,resources=decisions,verbs=create;update,versions=v1alpha1,name=vdecision.meitheal.dev,admissionReviewVersions=v1

// DecisionValidator enforces human ownership and immutability invariants on
// Decision CRs at admission time:
//   - CREATE cannot pre-populate spec.resolution, so an agent with create-only
//     RBAC can never self-answer or self-approve a parked decision.
//   - UPDATE cannot mutate spec.kind or spec.stage, and cannot modify or clear
//     spec.resolution once answered.
//   - Any SlicePlanSpec (planSnapshot or resolution.editedPlan) must satisfy
//     ValidateSlicePlan (repo-relative paths, no traversal, valid pin refs).
//   - Any resolution.answer must satisfy ValidateDecisionAnswer against
//     spec.options.
type DecisionValidator struct{}

var _ admission.Validator[*meithealv1alpha1.Decision] = &DecisionValidator{}

// SetupDecisionWebhookWithManager registers the Decision validating webhook.
func SetupDecisionWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &meithealv1alpha1.Decision{}).
		WithValidator(&DecisionValidator{}).
		Complete()
}

// ValidateCreate rejects Decisions that carry a pre-set resolution or invalid
// question/plan fields.
func (v *DecisionValidator) ValidateCreate(ctx context.Context, d *meithealv1alpha1.Decision) (admission.Warnings, error) {
	logf.FromContext(ctx).V(1).Info("validating Decision create", "name", d.Name, "namespace", d.Namespace)

	specPath := field.NewPath("spec")
	var errs field.ErrorList

	if d.Spec.Resolution != nil {
		errs = append(errs, field.Forbidden(
			specPath.Child("resolution"),
			"resolution cannot be set on create; decisions must be answered by a human after creation",
		))
	}
	errs = append(errs, validateDecisionBase(&d.Spec, specPath)...)

	if len(errs) == 0 {
		return nil, nil
	}
	return nil, apierrors.NewInvalid(
		meithealv1alpha1.GroupVersion.WithKind("Decision").GroupKind(),
		d.Name, errs,
	)
}

// ValidateUpdate enforces immutability of kind, stage, and any existing
// resolution, and validates newly submitted answers and edited plans.
func (v *DecisionValidator) ValidateUpdate(ctx context.Context, oldObj, newObj *meithealv1alpha1.Decision) (admission.Warnings, error) {
	log := logf.FromContext(ctx).V(1)
	if oldObj != nil && reflect.DeepEqual(oldObj.Spec, newObj.Spec) {
		log.Info("skipping Decision update validation; spec unchanged", "name", newObj.Name, "namespace", newObj.Namespace)
		return nil, nil
	}
	log.Info("validating Decision update", "name", newObj.Name, "namespace", newObj.Namespace)

	specPath := field.NewPath("spec")
	var errs field.ErrorList

	if oldObj != nil {
		if oldObj.Spec.Kind != newObj.Spec.Kind {
			errs = append(errs, field.Invalid(specPath.Child("kind"), newObj.Spec.Kind, "kind is immutable once created"))
		}
		if oldObj.Spec.Stage != newObj.Spec.Stage {
			errs = append(errs, field.Invalid(specPath.Child("stage"), newObj.Spec.Stage, "stage is immutable once created"))
		}
		if oldObj.Spec.Resolution != nil && !reflect.DeepEqual(oldObj.Spec.Resolution, newObj.Spec.Resolution) {
			errs = append(errs, field.Forbidden(
				specPath.Child("resolution"),
				"resolution is immutable once answered",
			))
		}
	}

	errs = append(errs, validateDecisionBase(&newObj.Spec, specPath)...)

	if newObj.Spec.Resolution != nil {
		resPath := specPath.Child("resolution")
		if err := meithealv1alpha1.ValidateDecisionAnswer(newObj.Spec.Resolution.Answer, newObj.Spec.Options); err != nil {
			errs = append(errs, field.Invalid(resPath.Child("answer"), newObj.Spec.Resolution.Answer, err.Error()))
		}
		if newObj.Spec.Resolution.EditedPlan != nil {
			errs = append(errs, meithealv1alpha1.ValidateSlicePlan(newObj.Spec.Resolution.EditedPlan, resPath.Child("editedPlan"))...)
		}
	}

	if len(errs) == 0 {
		return nil, nil
	}
	return nil, apierrors.NewInvalid(
		meithealv1alpha1.GroupVersion.WithKind("Decision").GroupKind(),
		newObj.Name, errs,
	)
}

// ValidateDelete is a no-op: deleting a Decision is always permitted.
func (v *DecisionValidator) ValidateDelete(_ context.Context, _ *meithealv1alpha1.Decision) (admission.Warnings, error) {
	return nil, nil
}

func validateDecisionBase(spec *meithealv1alpha1.DecisionSpec, specPath *field.Path) field.ErrorList {
	var errs field.ErrorList
	if strings.TrimSpace(spec.Stage) == "" {
		errs = append(errs, field.Required(specPath.Child("stage"), "stage must not be blank"))
	}
	if strings.TrimSpace(spec.Summary) == "" {
		errs = append(errs, field.Required(specPath.Child("summary"), "summary must not be blank"))
	}
	if spec.PlanSnapshot != nil {
		errs = append(errs, meithealv1alpha1.ValidateSlicePlan(spec.PlanSnapshot, specPath.Child("planSnapshot"))...)
	}
	return errs
}
