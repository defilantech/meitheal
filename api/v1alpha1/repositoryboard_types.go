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
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// DefaultBoardPollInterval is the default GitHub polling cadence for a
	// RepositoryBoard when spec.sync.pollInterval is unset.
	DefaultBoardPollInterval = 60 * time.Second

	// MinBoardPollInterval is the floor enforced on spec.sync.pollInterval to
	// protect GitHub API rate limits even with ETag conditional requests.
	MinBoardPollInterval = 15 * time.Second

	// DefaultBoardMaxOpenIssues caps how many open issue summaries are mirrored
	// into RepositoryBoard.status.issues to keep CR size bounded in etcd.
	DefaultBoardMaxOpenIssues int32 = 100

	// MaxBoardOpenIssues is the hard ceiling on mirrored issue summaries.
	MaxBoardOpenIssues int32 = 200
)

// RepositoryBoardDefaults defines default planner, coder, verifier, reviewer,
// and policy settings applied to Workloads dispatched from this board.
type RepositoryBoardDefaults struct {
	// PlannerAgentRef names the default local planner Agent (role=planner).
	// +optional
	PlannerAgentRef *corev1.LocalObjectReference `json:"plannerAgentRef,omitempty"`

	// EscalationPlannerAgentRef names an optional stronger/cloud planner Agent
	// (for example, Gemini 4 Neon via cloud-proxy). Subject to AllowCloudPlanners
	// and the operator's --allow-cloud-providers kill switch.
	// +optional
	EscalationPlannerAgentRef *corev1.LocalObjectReference `json:"escalationPlannerAgentRef,omitempty"`

	// AllowCloudPlanners gates non-local planners for Workloads created from
	// this board. Defaults closed (false).
	// +optional
	AllowCloudPlanners *bool `json:"allowCloudPlanners,omitempty"`

	// CoderAgentRef names the default coder Agent for Workloads created from
	// this board.
	// +optional
	CoderAgentRef *corev1.LocalObjectReference `json:"coderAgentRef,omitempty"`

	// RevisionCoderAgentRef optionally names the revision coder Agent used on
	// review-fix iterations.
	// +optional
	RevisionCoderAgentRef *corev1.LocalObjectReference `json:"revisionCoderAgentRef,omitempty"`

	// EscalationCoderAgentRef optionally names the stronger escalation coder.
	// +optional
	EscalationCoderAgentRef *corev1.LocalObjectReference `json:"escalationCoderAgentRef,omitempty"`

	// VerifierAgentRef optionally names the deterministic gate verifier Agent.
	// +optional
	VerifierAgentRef *corev1.LocalObjectReference `json:"verifierAgentRef,omitempty"`

	// ReviewerAgentRefs lists the default reviewer Agents.
	// +optional
	ReviewerAgentRefs []corev1.LocalObjectReference `json:"reviewerAgentRefs,omitempty"`

	// EscalationReviewerAgentRefs lists optional second-tier reviewer Agents.
	// +optional
	EscalationReviewerAgentRefs []corev1.LocalObjectReference `json:"escalationReviewerAgentRefs,omitempty"`

	// IntegrateAgentRef optionally names the deterministic multi-slice integrate Agent.
	// +optional
	IntegrateAgentRef *corev1.LocalObjectReference `json:"integrateAgentRef,omitempty"`

	// ReconcileAgentRef optionally names the multi-slice reconcile Agent.
	// +optional
	ReconcileAgentRef *corev1.LocalObjectReference `json:"reconcileAgentRef,omitempty"`

	// MaxReviewIterations caps review-fix cycles per Workload (nil uses Workload default).
	// +kubebuilder:validation:Minimum=0
	// +optional
	MaxReviewIterations *int32 `json:"maxReviewIterations,omitempty"`

	// RequirePlanApproval pauses newly created Workloads in Phase=Planned for
	// human approval via a plan-approval Decision. Nil defaults to true.
	// +optional
	RequirePlanApproval *bool `json:"requirePlanApproval,omitempty"`

	// OpenPullRequest controls whether review-GO opens a draft PR (nil defaults to true).
	// +optional
	OpenPullRequest *bool `json:"openPullRequest,omitempty"`

	// VerdictPolicy controls which work classes a coder GO may self-certify.
	// +optional
	VerdictPolicy *VerdictPolicy `json:"verdictPolicy,omitempty"`

	// PMAgentRef names the default Product Manager Agent for Initiatives targeting
	// this board.
	// +optional
	PMAgentRef *corev1.LocalObjectReference `json:"pmAgentRef,omitempty"`

	// ResearcherAgentRef optionally names the default Researcher Agent for
	// Initiatives targeting this board.
	// +optional
	ResearcherAgentRef *corev1.LocalObjectReference `json:"researcherAgentRef,omitempty"`

	// QAAgentRef optionally names the default behavioral QA Agent for
	// Initiatives targeting this board.
	// +optional
	QAAgentRef *corev1.LocalObjectReference `json:"qaAgentRef,omitempty"`

	// MaxConcurrentWorkloads caps parallel Workloads dispatched by Initiatives
	// on this board (further constrained by disjoint ownedPaths).
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=16
	// +optional
	MaxConcurrentWorkloads *int32 `json:"maxConcurrentWorkloads,omitempty"`

	// Runtime optionally overrides the Agent runner ("native" or "opencode-serve")
	// for Workloads dispatched from this board.
	// +optional
	Runtime ExecutorRuntime `json:"runtime,omitempty"`

	// WaitForCI, when true, opens a Draft PR on coder/review completion,
	// watches the repository's real GitHub Actions / commit status checks,
	// automatically dispatches coder fix rounds with failing CI logs on
	// failures, and marks the PR Ready for Review once CI is green.
	// +optional
	WaitForCI *bool `json:"waitForCI,omitempty"`

	// MaxCIIterations bounds automatic CI-fix coder rounds when WaitForCI is
	// enabled. Defaults to 2 when unset.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=10
	// +optional
	MaxCIIterations *int32 `json:"maxCIIterations,omitempty"`

	// CIRegistrationGraceSeconds sets how long to wait after a push before
	// treating zero observed CI check-runs as "no CI configured". Defaults to 45.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=600
	// +optional
	CIRegistrationGraceSeconds *int32 `json:"ciRegistrationGraceSeconds,omitempty"`
}

// RepositoryBoardSync configures ETag-cached GitHub issue and pull request
// synchronization for a RepositoryBoard.
type RepositoryBoardSync struct {
	// PollInterval sets how frequently the controller polls GitHub with
	// If-None-Match conditional requests. Defaults to 60s; clamped at 15s min.
	// +optional
	PollInterval *metav1.Duration `json:"pollInterval,omitempty"`

	// IncludeLabels restricts mirrored issues to those carrying at least one
	// of these labels. Empty mirrors all open issues (minus ExcludeLabels).
	// +optional
	IncludeLabels []string `json:"includeLabels,omitempty"`

	// ExcludeLabels filters out issues carrying any of these labels.
	// +optional
	ExcludeLabels []string `json:"excludeLabels,omitempty"`

	// AutoDispatchLabel, when set, causes the controller to automatically create
	// a Workload for any open issue carrying this label ONLY after verifying
	// that the actor who applied the label has write/maintain/admin repository
	// permissions.
	// +optional
	AutoDispatchLabel string `json:"autoDispatchLabel,omitempty"`

	// MaxOpenIssues caps the number of issue summaries stored in status.issues.
	// Defaults to 100; clamped to 200.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=200
	// +optional
	MaxOpenIssues int32 `json:"maxOpenIssues,omitempty"`
}

// RepositoryBoardSpec enrolls a GitHub repository into the Meitheal Command
// Center and specifies its default execution pipeline and sync policy.
type RepositoryBoardSpec struct {
	// Repo is the GitHub repository slug in "owner/name" form.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`
	Repo string `json:"repo"`

	// DefaultBranch is the repository's primary branch (defaults to "main").
	// +optional
	DefaultBranch string `json:"defaultBranch,omitempty"`

	// APIBaseURL optionally overrides the GitHub REST API base URL (defaults to
	// "https://api.github.com"). Intended for GitHub Enterprise and tests.
	// +optional
	APIBaseURL string `json:"apiBaseURL,omitempty"`

	// GitHubAuthSecretRef optionally references a same-namespace Secret holding
	// either a personal access token (key "token") or GitHub App credentials
	// ("app-id", "installation-id", "private-key.pem"). When omitted, public
	// unauthenticated requests are used.
	// +optional
	GitHubAuthSecretRef *corev1.LocalObjectReference `json:"gitHubAuthSecretRef,omitempty"`

	// GateProfile sets the default verification gate profile (Go, Rust, etc.)
	// propagated onto Workloads dispatched from this board.
	// +optional
	GateProfile *GateProfile `json:"gateProfile,omitempty"`

	// Workspace configures the repository-owned dev container image, persistent
	// dependency cache PVC, and optional setup command propagated onto Workloads
	// and coder Jobs dispatched from this board.
	// +optional
	Workspace *WorkspaceSpec `json:"workspace,omitempty"`

	// ScanGate sets the optional container-image scan gate propagated onto
	// Workloads dispatched from this board.
	// +optional
	ScanGate *ScanGate `json:"scanGate,omitempty"`

	// Defaults holds default planner/coder/reviewer/policy settings for
	// Workloads dispatched from this board.
	// +optional
	Defaults RepositoryBoardDefaults `json:"defaults,omitempty"`

	// Sync controls GitHub polling, label filtering, and maintainer-verified
	// auto-dispatch.
	// +optional
	Sync RepositoryBoardSync `json:"sync,omitempty"`
}

// SyncedIssue is a lightweight summary of an open GitHub issue projected into
// RepositoryBoard.status so the Kanban UI never needs GitHub Secret access.
type SyncedIssue struct {
	Number            int32        `json:"number"`
	Title             string       `json:"title"`
	HTMLURL           string       `json:"htmlURL,omitempty"`
	Author            string       `json:"author,omitempty"`
	AuthorAssociation string       `json:"authorAssociation,omitempty"`
	Labels            []string     `json:"labels,omitempty"`
	UpdatedAt         *metav1.Time `json:"updatedAt,omitempty"`
	// WorkloadName links to the active or latest Workload targeting this issue.
	// +optional
	WorkloadName string `json:"workloadName,omitempty"`
}

// SyncedPullRequest is a lightweight summary of an open GitHub pull request
// projected into RepositoryBoard.status.
type SyncedPullRequest struct {
	Number      int32        `json:"number"`
	Title       string       `json:"title"`
	Draft       bool         `json:"draft,omitempty"`
	HTMLURL     string       `json:"htmlURL,omitempty"`
	HeadBranch  string       `json:"headBranch,omitempty"`
	LinkedIssue int32        `json:"linkedIssue,omitempty"`
	UpdatedAt   *metav1.Time `json:"updatedAt,omitempty"`
}

// RepositoryBoardStatus reflects the latest ETag-cached GitHub sync snapshot
// and active Meitheal workload rollup for the enrolled repository.
type RepositoryBoardStatus struct {
	// LastSyncTime records the last successful GitHub poll (200 or 304).
	// +optional
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// IssuesETag is the HTTP ETag from the latest /issues poll for 304 reuse.
	// +optional
	IssuesETag string `json:"issuesETag,omitempty"`

	// PRsETag is the HTTP ETag from the latest /pulls poll for 304 reuse.
	// +optional
	PRsETag string `json:"prsETag,omitempty"`

	// OpenIssues is the count of mirrored open issues matching sync filters.
	// +optional
	OpenIssues int32 `json:"openIssues,omitempty"`

	// ActiveRuns is the count of non-terminal Workloads targeting spec.repo.
	// +optional
	ActiveRuns int32 `json:"activeRuns,omitempty"`

	// OpenPRs is the count of open pull requests mirrored from GitHub.
	// +optional
	OpenPRs int32 `json:"openPRs,omitempty"`

	// Issues holds lightweight summaries of open GitHub issues.
	// +optional
	Issues []SyncedIssue `json:"issues,omitempty"`

	// PullRequests holds lightweight summaries of open GitHub pull requests.
	// +optional
	PullRequests []SyncedPullRequest `json:"pullRequests,omitempty"`

	// Conditions report sync health, authentication status, and auto-dispatch skips.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// EffectivePollInterval returns the validated polling interval for this board.
func (s *RepositoryBoardSync) EffectivePollInterval() time.Duration {
	if s == nil || s.PollInterval == nil || s.PollInterval.Duration <= 0 {
		return DefaultBoardPollInterval
	}
	if s.PollInterval.Duration < MinBoardPollInterval {
		return MinBoardPollInterval
	}
	return s.PollInterval.Duration
}

// EffectiveMaxOpenIssues returns the clamped maximum number of mirrored issues.
func (s *RepositoryBoardSync) EffectiveMaxOpenIssues() int32 {
	if s == nil || s.MaxOpenIssues <= 0 {
		return DefaultBoardMaxOpenIssues
	}
	if s.MaxOpenIssues > MaxBoardOpenIssues {
		return MaxBoardOpenIssues
	}
	return s.MaxOpenIssues
}

// EffectiveDefaultBranch returns spec.defaultBranch or "main".
func (s *RepositoryBoardSpec) EffectiveDefaultBranch() string {
	if s == nil || s.DefaultBranch == "" {
		return "main"
	}
	return s.DefaultBranch
}

// CloudPlannersAllowed returns true only when AllowCloudPlanners is explicitly
// set to true (fail-closed default).
func (d *RepositoryBoardDefaults) CloudPlannersAllowed() bool {
	return d != nil && d.AllowCloudPlanners != nil && *d.AllowCloudPlanners
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=rb;boards
// +kubebuilder:printcolumn:name="Repo",type=string,JSONPath=`.spec.repo`
// +kubebuilder:printcolumn:name="Issues",type=integer,JSONPath=`.status.openIssues`
// +kubebuilder:printcolumn:name="Active",type=integer,JSONPath=`.status.activeRuns`
// +kubebuilder:printcolumn:name="PRs",type=integer,JSONPath=`.status.openPRs`
// +kubebuilder:printcolumn:name="Synced",type=date,JSONPath=`.status.lastSyncTime`

// RepositoryBoard enrolls a GitHub repository into the Meitheal Command Center
// with per-repo gate defaults and ETag-cached issue/PR synchronization.
type RepositoryBoard struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RepositoryBoardSpec   `json:"spec,omitempty"`
	Status RepositoryBoardStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RepositoryBoardList contains a list of RepositoryBoard.
type RepositoryBoardList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []RepositoryBoard `json:"items"`
}

func init() {
	SchemeBuilder.Register(&RepositoryBoard{}, &RepositoryBoardList{})
}
