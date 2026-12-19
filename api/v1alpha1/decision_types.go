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

package v1alpha1

import (
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DecisionKind classifies why a pipeline paused for human input and determines
// what resolution options apply. It covers run-loop park kinds, Command Center
// Workload kinds, and Initiative/org-level product & QA gates.
// +kubebuilder:validation:Enum=plan-approval;unsliceable;opencode-form;needs-decision;needs-split;adjudicate;escalate;product-decision;prd-approval;qa-waiver;release-approval
type DecisionKind string

const (
	// DecisionKindPlanApproval pauses a planned Workload so a human can
	// inspect, edit, approve, or re-plan a SlicePlan before coders fan out.
	DecisionKindPlanApproval DecisionKind = "plan-approval"

	// DecisionKindUnsliceable surfaces a planner refusal when an issue hinges
	// on an externally-empirical premise or cannot be cleanly sliced.
	DecisionKindUnsliceable DecisionKind = "unsliceable"

	// DecisionKindOpenCodeForm relays an in-run form.created prompt raised by
	// an opencode serve session while a task is executing.
	DecisionKindOpenCodeForm DecisionKind = "opencode-form"

	// DecisionKindNeedsDecision mirrors the planner's needs-decision park when
	// an issue requires a maintainer choice before implementation.
	DecisionKindNeedsDecision DecisionKind = "needs-decision"

	// DecisionKindNeedsSplit mirrors the planner's needs-split park when an
	// issue is too large for a single run and needs decomposition.
	DecisionKindNeedsSplit DecisionKind = "needs-split"

	// DecisionKindAdjudicate surfaces verification or review findings that
	// require human judgment.
	DecisionKindAdjudicate DecisionKind = "adjudicate"

	// DecisionKindEscalate signals a stalled or repeatedly failing run that
	// needs escalation or manual intervention.
	DecisionKindEscalate DecisionKind = "escalate"

	// DecisionKindProductDecision parks a product ambiguity raised by a PM
	// agent before slicing stories for an Initiative.
	DecisionKindProductDecision DecisionKind = "product-decision"

	// DecisionKindPRDApproval pauses an Initiative so a human can approve or
	// revise the PM-authored PRD and story breakdown before execution.
	DecisionKindPRDApproval DecisionKind = "prd-approval"

	// DecisionKindQAWaiver surfaces a failed behavioral QA check so a human
	// can request a fix story or explicitly waive the finding.
	DecisionKindQAWaiver DecisionKind = "qa-waiver"

	// DecisionKindReleaseApproval queues a QA-verified Initiative for final
	// human release or merge sign-off.
	DecisionKindReleaseApproval DecisionKind = "release-approval"
)

// DecisionPhase tracks a Decision from parking through human answer and
// controller/agent consumption.
// +kubebuilder:validation:Enum=Pending;Answered;Applied;Expired;Dismissed
type DecisionPhase string

const (
	// DecisionPhasePending means the decision is awaiting a human resolution.
	DecisionPhasePending DecisionPhase = "Pending"

	// DecisionPhaseAnswered means a human recorded spec.resolution and the
	// consuming controller or agent has not yet acted on it.
	DecisionPhaseAnswered DecisionPhase = "Answered"

	// DecisionPhaseApplied means the consuming controller or agent acted on
	// spec.resolution (e.g. dispatched slices or posted the form reply).
	DecisionPhaseApplied DecisionPhase = "Applied"

	// DecisionPhaseExpired means the owning task or session ended before the
	// decision was answered.
	DecisionPhaseExpired DecisionPhase = "Expired"

	// DecisionPhaseDismissed means the decision was explicitly closed without
	// resuming the parked work.
	DecisionPhaseDismissed DecisionPhase = "Dismissed"
)

// ErrDecisionAnswerNotOffered is returned by ValidateDecisionAnswer when a
// human-supplied answer does not match the Decision's offered options.
var ErrDecisionAnswerNotOffered = errors.New("answer not offered")

// DecisionSpec describes one parked human judgment call.
type DecisionSpec struct {
	// InitiativeRef optionally names the owning Initiative in the same namespace.
	// +optional
	InitiativeRef *corev1.LocalObjectReference `json:"initiativeRef,omitempty"`

	// WorkloadRef optionally names the owning Workload in the same namespace.
	// +optional
	WorkloadRef *corev1.LocalObjectReference `json:"workloadRef,omitempty"`

	// TaskRef optionally names the specific AgenticTask in the same namespace
	// (for example, an active opencode-form question).
	// +optional
	TaskRef *corev1.LocalObjectReference `json:"taskRef,omitempty"`

	// Repo is the GitHub repository ("owner/name") for UI grouping and lookup.
	// +optional
	Repo string `json:"repo,omitempty"`

	// Issue is the GitHub issue number associated with this decision.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Issue int32 `json:"issue,omitempty"`

	// Stage names the pipeline stage that parked this decision (e.g. plan,
	// watch, verify, review). Immutable once created.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Stage string `json:"stage"`

	// Kind discriminates the decision workflow and allowed resolution shape.
	// Immutable once created.
	// +kubebuilder:validation:Required
	Kind DecisionKind `json:"kind"`

	// Summary is a concise human-readable prompt shown in the CLI and Kanban UI.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Summary string `json:"summary"`

	// Evidence holds structured key-value context (such as form schema JSON,
	// gate failures, diff links, or unsliceable premise details).
	// +optional
	Evidence map[string]string `json:"evidence,omitempty"`

	// Options lists discrete answers offered to the human. Empty means any
	// non-blank answer is accepted. When "decide" is listed, answers of the
	// form "decide: <non-blank text>" are also accepted.
	// +optional
	Options []string `json:"options,omitempty"`

	// PlanSnapshot carries the proposed SlicePlan for kind=plan-approval so
	// the UI and CLI can display and optionally edit it before dispatch.
	// +optional
	PlanSnapshot *SlicePlanSpec `json:"planSnapshot,omitempty"`

	// Resolution is populated exclusively by a human (via meitheal-board or
	// `meitheal decisions answer --cluster`). Forbidden at CREATE time and
	// immutable once set; agent RBAC grants no update/patch on spec.
	// +optional
	Resolution *DecisionResolution `json:"resolution,omitempty"`
}

// DecisionResolution records a human's answer to a Decision.
type DecisionResolution struct {
	// Answer is the chosen option or free-text form answer.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Answer string `json:"answer"`

	// EditedPlan optionally replaces PlanSnapshot when approving a plan with
	// human modifications.
	// +optional
	EditedPlan *SlicePlanSpec `json:"editedPlan,omitempty"`

	// Note carries optional human guidance attached to a re-plan, revision,
	// or escalation decision.
	// +optional
	Note string `json:"note,omitempty"`

	// AnsweredBy records the authenticated user or CLI identity that answered.
	// +optional
	AnsweredBy string `json:"answeredBy,omitempty"`

	// AnsweredAt records when the resolution was submitted.
	// +optional
	AnsweredAt *metav1.Time `json:"answeredAt,omitempty"`
}

// DecisionStatus reflects the observed lifecycle of a Decision.
type DecisionStatus struct {
	// Phase tracks Pending -> Answered -> Applied (or Expired / Dismissed).
	// +optional
	Phase DecisionPhase `json:"phase,omitempty"`

	// AppliedAt records when the consuming controller or agent acted on the
	// human resolution.
	// +optional
	AppliedAt *metav1.Time `json:"appliedAt,omitempty"`

	// Conditions surface lifecycle signals (e.g. Answered, Applied).
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ValidateDecisionAnswer checks that answer is non-blank and permitted by
// options. It mirrors pkg/cli.AnswerDecision's rules so CLI, webhook, and
// Command Center agree on every accepted answer, including "decide: <text>"
// when "decide" is offered.
func ValidateDecisionAnswer(answer string, options []string) error {
	trimmed := strings.TrimSpace(answer)
	if trimmed == "" {
		return fmt.Errorf("decision answer must not be empty")
	}
	if len(options) == 0 {
		return nil
	}
	for _, o := range options {
		if o == trimmed {
			return nil
		}
	}
	if rest, found := strings.CutPrefix(trimmed, "decide:"); found && strings.TrimSpace(rest) != "" {
		for _, o := range options {
			if o == "decide" {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: answer %q is not one of %v", ErrDecisionAnswerNotOffered, trimmed, options)
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=dec
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Kind",type=string,JSONPath=`.spec.kind`
// +kubebuilder:printcolumn:name="Repo",type=string,JSONPath=`.spec.repo`
// +kubebuilder:printcolumn:name="Issue",type=integer,JSONPath=`.spec.issue`
// +kubebuilder:printcolumn:name="Answer",type=string,JSONPath=`.spec.resolution.answer`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Decision is a cluster-backed human judgment call parked by a planner, agent,
// or controller. Agents may create Decisions but never answer them; humans
// record spec.resolution through the CLI or Command Center.
type Decision struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// spec describes the parked question and its eventual human resolution.
	Spec DecisionSpec `json:"spec"`

	// status tracks Pending -> Answered -> Applied lifecycle state.
	// +optional
	Status DecisionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// DecisionList is a list of Decisions.
type DecisionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Decision `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Decision{}, &DecisionList{})
}
