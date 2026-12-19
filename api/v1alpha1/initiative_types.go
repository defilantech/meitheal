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
	"path"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// DefaultInitiativeMaxConcurrentWorkloads caps parallel story Workloads
	// dispatched concurrently by one Initiative when unspecified.
	DefaultInitiativeMaxConcurrentWorkloads int32 = 2
)

// InitiativePhase tracks the lifecycle of an autonomous product Initiative
// from PM research and PRD approval through story execution and QA validation.
// +kubebuilder:validation:Enum=Pending;Researching;DraftingPRD;AwaitingDecisions;SlicingStories;Executing;QAValidating;ReadyForRelease;Completed;Paused;Failed
type InitiativePhase string

const (
	InitiativePhasePending           InitiativePhase = "Pending"
	InitiativePhaseResearching       InitiativePhase = "Researching"
	InitiativePhaseDraftingPRD       InitiativePhase = "DraftingPRD"
	InitiativePhaseAwaitingDecisions InitiativePhase = "AwaitingDecisions"
	InitiativePhaseSlicingStories    InitiativePhase = "SlicingStories"
	InitiativePhaseExecuting         InitiativePhase = "Executing"
	InitiativePhaseQAValidating      InitiativePhase = "QAValidating"
	InitiativePhaseReadyForRelease   InitiativePhase = "ReadyForRelease"
	InitiativePhaseCompleted         InitiativePhase = "Completed"
	InitiativePhasePaused            InitiativePhase = "Paused"
	InitiativePhaseFailed            InitiativePhase = "Failed"
)

// InitiativeStoryPhase tracks one story inside an Initiative's execution DAG.
// +kubebuilder:validation:Enum=Pending;Blocked;Running;Succeeded;Failed
type InitiativeStoryPhase string

const (
	InitiativeStoryPhasePending   InitiativeStoryPhase = "Pending"
	InitiativeStoryPhaseBlocked   InitiativeStoryPhase = "Blocked"
	InitiativeStoryPhaseRunning   InitiativeStoryPhase = "Running"
	InitiativeStoryPhaseSucceeded InitiativeStoryPhase = "Succeeded"
	InitiativeStoryPhaseFailed    InitiativeStoryPhase = "Failed"
)

// InitiativeBudgetExceedAction selects behavior when an Initiative exceeds its
// configured token or cost budget.
// +kubebuilder:validation:Enum=pause-and-decide;pause;warn
type InitiativeBudgetExceedAction string

const (
	InitiativeBudgetExceedPauseAndDecide InitiativeBudgetExceedAction = "pause-and-decide"
	InitiativeBudgetExceedPause          InitiativeBudgetExceedAction = "pause"
	InitiativeBudgetExceedWarn           InitiativeBudgetExceedAction = "warn"
)

// InitiativeAutonomyPolicy configures human-in-the-loop gates and parallelism
// for an Initiative.
type InitiativeAutonomyPolicy struct {
	// RequirePRDApproval parks a prd-approval Decision before dispatching any
	// story Workloads. Nil defaults to true.
	// +optional
	RequirePRDApproval *bool `json:"requirePRDApproval,omitempty"`

	// RequirePlanApproval controls whether child story Workloads also pause
	// for per-story SlicePlan approval. Nil defaults to false once the PRD is
	// approved.
	// +optional
	RequirePlanApproval *bool `json:"requirePlanApproval,omitempty"`

	// AutoMergePRs permits autonomous merge when all gates and QA pass.
	// Nil defaults to false (human merges PRs from the inbox).
	// +optional
	AutoMergePRs *bool `json:"autoMergePRs,omitempty"`

	// MaxConcurrentWorkloads caps how many stories may run simultaneously for
	// this Initiative (always further constrained by disjoint ownedPaths).
	// Defaults to 2 when unset or <= 0.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=16
	// +optional
	MaxConcurrentWorkloads *int32 `json:"maxConcurrentWorkloads,omitempty"`
}

// InitiativeAgents overrides the default PM, Researcher, and QA agents from
// the referenced RepositoryBoard.
type InitiativeAgents struct {
	// PMAgentRef names the Product Manager Agent responsible for research,
	// PRD authoring, and story slicing.
	// +optional
	PMAgentRef *corev1.LocalObjectReference `json:"pmAgentRef,omitempty"`

	// ResearcherAgentRef optionally names a dedicated Researcher Agent.
	// +optional
	ResearcherAgentRef *corev1.LocalObjectReference `json:"researcherAgentRef,omitempty"`

	// QAAgentRef optionally names the behavioral QA Agent that validates
	// Initiative acceptance criteria after stories complete.
	// +optional
	QAAgentRef *corev1.LocalObjectReference `json:"qaAgentRef,omitempty"`
}

// InitiativeBudget sets soft/hard token and cost ceilings (tracked via InferCost).
type InitiativeBudget struct {
	// MaxCostUSD is the decimal USD budget cap (e.g. "5.00").
	// +optional
	MaxCostUSD string `json:"maxCostUSD,omitempty"`

	// MaxTotalTokens caps total prompt + completion tokens across the Initiative.
	// +kubebuilder:validation:Minimum=0
	// +optional
	MaxTotalTokens int64 `json:"maxTotalTokens,omitempty"`

	// OnExceed selects what happens when a budget threshold is crossed.
	// Defaults to pause-and-decide.
	// +kubebuilder:default=pause-and-decide
	// +optional
	OnExceed InitiativeBudgetExceedAction `json:"onExceed,omitempty"`
}

// InitiativeSpec describes a product-level problem or goal assigned to a
// Meitheal autonomous team for a target RepositoryBoard.
type InitiativeSpec struct {
	// BoardRef names the same-namespace RepositoryBoard this Initiative targets.
	// +kubebuilder:validation:Required
	BoardRef corev1.LocalObjectReference `json:"boardRef"`

	// Title is a short human-readable title displayed in Command Center.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Title string `json:"title"`

	// Goal states the product problem or outcome the PM team should solve.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Goal string `json:"goal"`

	// Constraints lists explicit non-negotiable technical or product guardrails
	// the PM and engineers must honor.
	// +optional
	Constraints []string `json:"constraints,omitempty"`

	// AutonomyPolicy configures approval gates and concurrency.
	// +optional
	AutonomyPolicy InitiativeAutonomyPolicy `json:"autonomyPolicy,omitempty"`

	// Agents optionally overrides the RepositoryBoard's default org agents.
	// +optional
	Agents InitiativeAgents `json:"agents,omitempty"`

	// Budget configures optional cost/token guardrails.
	// +optional
	Budget *InitiativeBudget `json:"budget,omitempty"`

	// Paused halts new dispatches for this Initiative without cancelling
	// already-completed stories.
	// +optional
	Paused bool `json:"paused,omitempty"`
}

// EffectiveRequirePRDApproval resolves AutonomyPolicy.RequirePRDApproval,
// defaulting to true when unset.
func (s *InitiativeSpec) EffectiveRequirePRDApproval() bool {
	if s.AutonomyPolicy.RequirePRDApproval == nil {
		return true
	}
	return *s.AutonomyPolicy.RequirePRDApproval
}

// EffectiveRequirePlanApproval resolves AutonomyPolicy.RequirePlanApproval,
// defaulting to false when unset so stories execute smoothly after PRD sign-off.
func (s *InitiativeSpec) EffectiveRequirePlanApproval() bool {
	if s.AutonomyPolicy.RequirePlanApproval == nil {
		return false
	}
	return *s.AutonomyPolicy.RequirePlanApproval
}

// EffectiveMaxConcurrentWorkloads resolves AutonomyPolicy.MaxConcurrentWorkloads,
// falling back to boardMax (when > 0) and then DefaultInitiativeMaxConcurrentWorkloads.
func (s *InitiativeSpec) EffectiveMaxConcurrentWorkloads(boardMax *int32) int32 {
	if s.AutonomyPolicy.MaxConcurrentWorkloads != nil && *s.AutonomyPolicy.MaxConcurrentWorkloads > 0 {
		return *s.AutonomyPolicy.MaxConcurrentWorkloads
	}
	if boardMax != nil && *boardMax > 0 {
		return *boardMax
	}
	return DefaultInitiativeMaxConcurrentWorkloads
}

// AcceptanceCriterion is one verifiable behavioral check for an Initiative.
type AcceptanceCriterion struct {
	// ID uniquely identifies the criterion (e.g. "AC-1").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`

	// Description states the observable user-facing behavior to verify.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Description string `json:"description"`

	// VerifiedByQA marks whether the QA agent verified this criterion.
	// +optional
	VerifiedByQA bool `json:"verifiedByQA,omitempty"`

	// Evidence records the concise CLI/UI check output from QA.
	// +optional
	Evidence string `json:"evidence,omitempty"`
}

// InitiativePRD captures the structured product specification authored by the
// PM agent before engineering begins.
type InitiativePRD struct {
	// Summary concisely states the approved solution design.
	// +optional
	Summary string `json:"summary,omitempty"`

	// NonGoals explicitly bounds what this Initiative will not build.
	// +optional
	NonGoals []string `json:"nonGoals,omitempty"`

	// DecisionsLocked lists pre-made product and technical decisions so
	// downstream coders do not reopen them.
	// +optional
	DecisionsLocked []string `json:"decisionsLocked,omitempty"`

	// AcceptanceCriteria lists the concrete behavioral checks QA must verify.
	// +optional
	AcceptanceCriteria []AcceptanceCriterion `json:"acceptanceCriteria,omitempty"`
}

// InitiativeStory is one implementable work unit in the Initiative's DAG.
type InitiativeStory struct {
	// ID identifies the story within this Initiative (e.g. "story-1").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]*$`
	ID string `json:"id"`

	// Title summarizes the story.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Title string `json:"title"`

	// Intent carries the concise, decision-complete implementation brief
	// passed to the child Workload.
	// +optional
	Intent string `json:"intent,omitempty"`

	// IssueNumber links to an associated GitHub issue when created.
	// +kubebuilder:validation:Minimum=0
	// +optional
	IssueNumber int32 `json:"issueNumber,omitempty"`

	// DependsOn lists story IDs within this Initiative that must succeed
	// before this story may be dispatched.
	// +optional
	DependsOn []string `json:"dependsOn,omitempty"`

	// OwnedPaths lists repo-relative file or directory paths this story edits.
	// Stories with overlapping OwnedPaths are serialized automatically.
	// +optional
	OwnedPaths []string `json:"ownedPaths,omitempty"`

	// WorkloadRef names the child Workload created for this story.
	// +optional
	WorkloadRef string `json:"workloadRef,omitempty"`

	// Phase mirrors the story's execution status.
	// +optional
	Phase InitiativeStoryPhase `json:"phase,omitempty"`

	// PullRequestURL records the PR opened by the story's Workload.
	// +optional
	PullRequestURL string `json:"pullRequestURL,omitempty"`
}

// InitiativeStatus reports the observed progress of an Initiative.
type InitiativeStatus struct {
	// ObservedGeneration mirrors metadata.generation once reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Phase is the high-level lifecycle stage of this Initiative.
	// +optional
	Phase InitiativePhase `json:"phase,omitempty"`

	// Repo mirrors the resolved owner/name from spec.boardRef.
	// +optional
	Repo string `json:"repo,omitempty"`

	// PRD holds the structured spec produced by the PM agent.
	// +optional
	PRD *InitiativePRD `json:"prd,omitempty"`

	// Stories tracks every story in the Initiative's execution DAG.
	// +optional
	Stories []InitiativeStory `json:"stories,omitempty"`

	// ActiveTaskRef names the currently active PM, Researcher, or QA
	// AgenticTask owned by this Initiative.
	// +optional
	ActiveTaskRef string `json:"activeTaskRef,omitempty"`

	// PendingDecisions lists open Decision CR names blocking this Initiative.
	// +optional
	PendingDecisions []string `json:"pendingDecisions,omitempty"`

	// Conditions report detailed reconciliation state.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// StoryPathsOverlap reports whether two repo-relative path sets overlap
// (exact file match or one path is a parent directory of the other).
// Empty path sets are treated conservatively as non-disjoint only when both
// stories declare no paths is handled by caller; here an empty set returns false.
func StoryPathsOverlap(a, b []string) bool {
	for _, pa := range a {
		ca := normalizeOwnedPath(pa)
		if ca == "" {
			continue
		}
		for _, pb := range b {
			cb := normalizeOwnedPath(pb)
			if cb == "" {
				continue
			}
			if ca == cb || strings.HasPrefix(ca, cb+"/") || strings.HasPrefix(cb, ca+"/") {
				return true
			}
		}
	}
	return false
}

func normalizeOwnedPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	cleaned := path.Clean(strings.ReplaceAll(trimmed, "\\", "/"))
	cleaned = strings.TrimPrefix(cleaned, "./")
	cleaned = strings.Trim(cleaned, "/")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=init;initiatives
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Board",type=string,JSONPath=`.spec.boardRef.name`
// +kubebuilder:printcolumn:name="Title",type=string,JSONPath=`.spec.title`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Initiative is a product-level problem or roadmap goal assigned to a Meitheal
// autonomous team (PM -> Founder Decisions -> Sliced Story Workloads -> QA).
type Initiative struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   InitiativeSpec   `json:"spec,omitempty"`
	Status InitiativeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// InitiativeList contains a list of Initiative.
type InitiativeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Initiative `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Initiative{}, &InitiativeList{})
}
