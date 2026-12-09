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

package board

import (
	"fmt"
	"sort"
	"strings"
	"time"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

// Column identifies one Kanban swimlane on the Command Center board.
type Column string

const (
	ColumnBacklog      Column = "backlog"
	ColumnPlanning     Column = "planning"
	ColumnPlanApproval Column = "plan-approval"
	ColumnBuilding     Column = "building"
	ColumnVerifyReview Column = "verify-review"
	ColumnPRReady      Column = "pr-ready"
)

// BoardSnapshot is the full JSON payload served by GET /api/board and streamed
// over GET /api/events.
type BoardSnapshot struct {
	GeneratedAt time.Time      `json:"generatedAt"`
	ReadOnly    bool           `json:"readOnly"`
	Boards      []BoardSummary `json:"boards"`
	Cards       []KanbanCard   `json:"cards"`
	Decisions   []DecisionCard `json:"decisions"`
	Fleet       FleetSnapshot  `json:"fleet"`
	Agents      []AgentSummary `json:"agents"`
	Counts      map[Column]int `json:"counts"`
	ActiveBoard string         `json:"activeBoard,omitempty"`
}

// BoardSummary describes one enrolled RepositoryBoard CR.
type BoardSummary struct {
	Name                   string     `json:"name"`
	Namespace              string     `json:"namespace"`
	Repo                   string     `json:"repo"`
	DefaultBranch          string     `json:"defaultBranch"`
	OpenIssues             int32      `json:"openIssues"`
	ActiveRuns             int32      `json:"activeRuns"`
	OpenPRs                int32      `json:"openPRs"`
	AllowCloudPlanners     bool       `json:"allowCloudPlanners"`
	HasEscalationPlanner   bool       `json:"hasEscalationPlanner"`
	DefaultPlannerAgent    string     `json:"defaultPlannerAgent,omitempty"`
	EscalationPlannerAgent string     `json:"escalationPlannerAgent,omitempty"`
	GateLanguage           string     `json:"gateLanguage,omitempty"`
	LastSyncTime           *time.Time `json:"lastSyncTime,omitempty"`
}

// KanbanCard represents one issue, active Workload, or open PR on the board.
type KanbanCard struct {
	ID                 string                          `json:"id"`
	Column             Column                          `json:"column"`
	BoardName          string                          `json:"boardName"`
	Repo               string                          `json:"repo"`
	IssueNumber        int32                           `json:"issueNumber,omitempty"`
	Title              string                          `json:"title"`
	HTMLURL            string                          `json:"htmlURL,omitempty"`
	Labels             []string                        `json:"labels,omitempty"`
	WorkloadName       string                          `json:"workloadName,omitempty"`
	WorkloadPhase      string                          `json:"workloadPhase,omitempty"`
	PullRequestURL     string                          `json:"pullRequestURL,omitempty"`
	PullRequestNumber  int32                           `json:"pullRequestNumber,omitempty"`
	Draft              bool                            `json:"draft,omitempty"`
	PlannerModel       string                          `json:"plannerModel,omitempty"`
	ActivePlan         *meithealv1alpha1.SlicePlanSpec `json:"activePlan,omitempty"`
	Tasks              []TaskSummary                   `json:"tasks,omitempty"`
	PendingDecisionRef string                          `json:"pendingDecisionRef,omitempty"`
	UpdatedAt          *time.Time                      `json:"updatedAt,omitempty"`
}

// TaskSummary projects live execution progress for an AgenticTask on a card.
type TaskSummary struct {
	Name          string                             `json:"name"`
	Kind          meithealv1alpha1.AgenticTaskKind   `json:"kind"`
	Phase         meithealv1alpha1.AgenticTaskPhase  `json:"phase"`
	Verdict       string                             `json:"verdict,omitempty"`
	AssignedNode  string                             `json:"assignedNode,omitempty"`
	AgentRef      string                             `json:"agentRef,omitempty"`
	OwnedFiles    []string                           `json:"ownedFiles,omitempty"`
	WaitingReason string                             `json:"waitingReason,omitempty"`
	LiveProgress  *meithealv1alpha1.TaskLiveProgress `json:"liveProgress,omitempty"`
}

// DecisionCard represents one pending human Decision in the Attention Needed inbox.
type DecisionCard struct {
	Name         string                          `json:"name"`
	Namespace    string                          `json:"namespace"`
	Kind         meithealv1alpha1.DecisionKind   `json:"kind"`
	Repo         string                          `json:"repo,omitempty"`
	Issue        int32                           `json:"issue,omitempty"`
	Stage        string                          `json:"stage,omitempty"`
	WorkloadName string                          `json:"workloadName,omitempty"`
	TaskName     string                          `json:"taskName,omitempty"`
	Summary      string                          `json:"summary"`
	Evidence     map[string]string               `json:"evidence,omitempty"`
	Options      []string                        `json:"options"`
	PlanSnapshot *meithealv1alpha1.SlicePlanSpec `json:"planSnapshot,omitempty"`
	CreatedAt    time.Time                       `json:"createdAt"`
}

// AgentSummary exposes configured Agent CRs for planner/coder/reviewer display.
type AgentSummary struct {
	Name     string                           `json:"name"`
	Role     meithealv1alpha1.AgentRole       `json:"role"`
	Provider meithealv1alpha1.AgentProvider   `json:"provider"`
	Runtime  meithealv1alpha1.ExecutorRuntime `json:"runtime"`
	Model    string                           `json:"model,omitempty"`
}

// FleetSnapshot powers the top Fleet Strip combining Meitheal FleetNodes and
// optional read-only LLMKube hardware/inference resources.
type FleetSnapshot struct {
	Nodes   []FleetNodeSummary `json:"nodes"`
	LLMKube []LLMKubeService   `json:"llmkube,omitempty"`
}

// FleetNodeSummary describes one Meitheal FleetNode worker.
type FleetNodeSummary struct {
	Name          string            `json:"name"`
	Phase         string            `json:"phase"`
	AlwaysOn      bool              `json:"alwaysOn"`
	Online        bool              `json:"online"`
	ActiveTasks   int               `json:"activeTasks"`
	LastHeartbeat *time.Time        `json:"lastHeartbeat,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
}

// LLMKubeService is a lightweight read-only projection of an
// inference.llmkube.dev/v1alpha1 InferenceService, ModelRouter, or MetalNode.
type LLMKubeService struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	Model     string `json:"model,omitempty"`
	Phase     string `json:"phase,omitempty"`
	Ready     bool   `json:"ready"`
	Endpoint  string `json:"endpoint,omitempty"`
}

// RawClusterState holds the inputs to ProjectBoardSnapshot.
type RawClusterState struct {
	Now          time.Time
	ReadOnly     bool
	FilterBoard  string
	Boards       []meithealv1alpha1.RepositoryBoard
	Workloads    []meithealv1alpha1.Workload
	Tasks        []meithealv1alpha1.AgenticTask
	Decisions    []meithealv1alpha1.Decision
	Agents       []meithealv1alpha1.Agent
	FleetNodes   []meithealv1alpha1.FleetNode
	LLMKubeItems []LLMKubeService
}

// ProjectBoardSnapshot builds the deterministic Kanban board, Attention Needed
// inbox, and Fleet Strip snapshot from raw Kubernetes CR snapshots.
func ProjectBoardSnapshot(state RawClusterState) BoardSnapshot {
	now := state.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	sortedBoards, boards, boardByRepo, issueMeta := projectBoards(state.Boards)
	tasksByWL, activeTasksByNode := projectTasksByWorkload(state.Tasks)
	decisions, pendingDecisionByWL := projectPendingDecisions(state.Decisions)

	cards, coveredIssues, coveredPRURLs := projectWorkloadCards(
		state.Workloads, state.FilterBoard, boardByRepo, issueMeta, tasksByWL, pendingDecisionByWL,
	)
	cards = append(cards, projectBacklogAndPRCards(sortedBoards, state.FilterBoard, coveredIssues, coveredPRURLs)...)

	counts := countByColumn(cards)
	return BoardSnapshot{
		GeneratedAt: now,
		ReadOnly:    state.ReadOnly,
		Boards:      boards,
		Cards:       cards,
		Decisions:   decisions,
		Fleet: FleetSnapshot{
			Nodes:   projectFleetNodes(state.FleetNodes, activeTasksByNode, now),
			LLMKube: state.LLMKubeItems,
		},
		Agents:      projectAgents(state.Agents),
		Counts:      counts,
		ActiveBoard: state.FilterBoard,
	}
}

func projectBoards(raw []meithealv1alpha1.RepositoryBoard) (
	sorted []meithealv1alpha1.RepositoryBoard,
	summaries []BoardSummary,
	byRepo map[string]meithealv1alpha1.RepositoryBoard,
	issueMeta map[string]meithealv1alpha1.SyncedIssue,
) {
	sorted = append([]meithealv1alpha1.RepositoryBoard(nil), raw...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	byRepo = make(map[string]meithealv1alpha1.RepositoryBoard, len(sorted))
	summaries = make([]BoardSummary, 0, len(sorted))
	issueMeta = make(map[string]meithealv1alpha1.SyncedIssue)

	for _, b := range sorted {
		byRepo[strings.ToLower(b.Spec.Repo)] = b
		bs := BoardSummary{
			Name:                 b.Name,
			Namespace:            b.Namespace,
			Repo:                 b.Spec.Repo,
			DefaultBranch:        b.Spec.EffectiveDefaultBranch(),
			OpenIssues:           b.Status.OpenIssues,
			ActiveRuns:           b.Status.ActiveRuns,
			OpenPRs:              b.Status.OpenPRs,
			AllowCloudPlanners:   b.Spec.Defaults.CloudPlannersAllowed(),
			HasEscalationPlanner: b.Spec.Defaults.EscalationPlannerAgentRef != nil && b.Spec.Defaults.EscalationPlannerAgentRef.Name != "",
		}
		if b.Spec.Defaults.PlannerAgentRef != nil {
			bs.DefaultPlannerAgent = b.Spec.Defaults.PlannerAgentRef.Name
		}
		if b.Spec.Defaults.EscalationPlannerAgentRef != nil {
			bs.EscalationPlannerAgent = b.Spec.Defaults.EscalationPlannerAgentRef.Name
		}
		if b.Spec.GateProfile != nil {
			bs.GateLanguage = string(b.Spec.GateProfile.Language)
		}
		if b.Status.LastSyncTime != nil {
			t := b.Status.LastSyncTime.Time
			bs.LastSyncTime = &t
		}
		summaries = append(summaries, bs)
		for _, iss := range b.Status.Issues {
			issueMeta[issueKey(b.Spec.Repo, iss.Number)] = iss
		}
	}
	return sorted, summaries, byRepo, issueMeta
}

func projectTasksByWorkload(
	tasks []meithealv1alpha1.AgenticTask,
) (map[string][]TaskSummary, map[string]int) {
	tasksByWL := make(map[string][]TaskSummary)
	activeTasksByNode := make(map[string]int)
	for i := range tasks {
		t := &tasks[i]
		if t.Status.AssignedNode != "" &&
			(t.Status.Phase == meithealv1alpha1.AgenticTaskPhaseScheduled ||
				t.Status.Phase == meithealv1alpha1.AgenticTaskPhaseRunning) {
			activeTasksByNode[t.Status.AssignedNode]++
		}
		wlName := workloadNameForTask(t)
		if wlName == "" {
			continue
		}
		agentName := ""
		if t.Spec.AgentRef != nil {
			agentName = t.Spec.AgentRef.Name
		}
		tasksByWL[wlName] = append(tasksByWL[wlName], TaskSummary{
			Name:          t.Name,
			Kind:          t.Spec.Kind,
			Phase:         t.Status.Phase,
			Verdict:       string(t.Status.Verdict),
			AssignedNode:  t.Status.AssignedNode,
			AgentRef:      agentName,
			OwnedFiles:    t.Spec.Payload.OwnedFiles,
			WaitingReason: fileLockWaitingMessage(t),
			LiveProgress:  t.Status.LiveProgress.DeepCopy(),
		})
	}
	for wlName := range tasksByWL {
		sort.Slice(tasksByWL[wlName], func(i, j int) bool {
			return tasksByWL[wlName][i].Name < tasksByWL[wlName][j].Name
		})
	}
	return tasksByWL, activeTasksByNode
}

func workloadNameForTask(t *meithealv1alpha1.AgenticTask) string {
	if wlName := t.Labels["meitheal.dev/workload"]; wlName != "" {
		return wlName
	}
	for _, ref := range t.OwnerReferences {
		if ref.Kind == "Workload" {
			return ref.Name
		}
	}
	return ""
}

func fileLockWaitingMessage(t *meithealv1alpha1.AgenticTask) string {
	for _, c := range t.Status.Conditions {
		if c.Type == "FileLock" && c.Status == "False" {
			return c.Message
		}
	}
	return ""
}

func projectPendingDecisions(
	raw []meithealv1alpha1.Decision,
) ([]DecisionCard, map[string]string) {
	pendingByWL := make(map[string]string)
	decisions := make([]DecisionCard, 0)
	for i := range raw {
		d := &raw[i]
		if d.Status.Phase != "" && d.Status.Phase != meithealv1alpha1.DecisionPhasePending {
			continue
		}
		wlName := ""
		if d.Spec.WorkloadRef != nil {
			wlName = d.Spec.WorkloadRef.Name
			if _, exists := pendingByWL[wlName]; !exists {
				pendingByWL[wlName] = d.Name
			}
		}
		taskName := ""
		if d.Spec.TaskRef != nil {
			taskName = d.Spec.TaskRef.Name
		}
		decisions = append(decisions, DecisionCard{
			Name:         d.Name,
			Namespace:    d.Namespace,
			Kind:         d.Spec.Kind,
			Repo:         d.Spec.Repo,
			Issue:        d.Spec.Issue,
			Stage:        d.Spec.Stage,
			WorkloadName: wlName,
			TaskName:     taskName,
			Summary:      d.Spec.Summary,
			Evidence:     d.Spec.Evidence,
			Options:      append([]string(nil), d.Spec.Options...),
			PlanSnapshot: d.Spec.PlanSnapshot.DeepCopy(),
			CreatedAt:    d.CreationTimestamp.Time,
		})
	}
	sort.Slice(decisions, func(i, j int) bool {
		if !decisions[i].CreatedAt.Equal(decisions[j].CreatedAt) {
			return decisions[i].CreatedAt.Before(decisions[j].CreatedAt)
		}
		return decisions[i].Name < decisions[j].Name
	})
	return decisions, pendingByWL
}

func projectWorkloadCards(
	raw []meithealv1alpha1.Workload,
	filterBoard string,
	boardByRepo map[string]meithealv1alpha1.RepositoryBoard,
	issueMeta map[string]meithealv1alpha1.SyncedIssue,
	tasksByWL map[string][]TaskSummary,
	pendingDecisionByWL map[string]string,
) (cards []KanbanCard, coveredIssues map[string]bool, coveredPRURLs map[string]bool) {
	sorted := append([]meithealv1alpha1.Workload(nil), raw...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].CreationTimestamp.Time.After(sorted[j].CreationTimestamp.Time)
	})
	cards = make([]KanbanCard, 0, len(sorted))
	coveredIssues = make(map[string]bool)
	coveredPRURLs = make(map[string]bool)

	for i := range sorted {
		wl := &sorted[i]
		boardName := ""
		if wl.Spec.BoardRef != nil {
			boardName = wl.Spec.BoardRef.Name
		} else if b, ok := boardByRepo[strings.ToLower(wl.Spec.Repo)]; ok {
			boardName = b.Name
		}
		if filterBoard != "" && boardName != filterBoard {
			continue
		}
		var issueNum int32
		if len(wl.Spec.Issues) > 0 {
			issueNum = wl.Spec.Issues[0]
			coveredIssues[issueKey(wl.Spec.Repo, issueNum)] = true
		}
		title := wl.Spec.Intent
		var htmlURL string
		var labels []string
		if m, ok := issueMeta[issueKey(wl.Spec.Repo, issueNum)]; ok {
			if m.Title != "" {
				title = m.Title
			}
			htmlURL = m.HTMLURL
			labels = m.Labels
		}
		tasks := tasksByWL[wl.Name]
		pendingDec := pendingDecisionByWL[wl.Name]
		if wl.Status.PullRequestURL != "" {
			coveredPRURLs[wl.Status.PullRequestURL] = true
		}
		updated := wl.CreationTimestamp.Time
		cards = append(cards, KanbanCard{
			ID:                 "wl:" + wl.Name,
			Column:             classifyWorkloadColumn(wl, tasks, pendingDec),
			BoardName:          boardName,
			Repo:               wl.Spec.Repo,
			IssueNumber:        issueNum,
			Title:              title,
			HTMLURL:            htmlURL,
			Labels:             labels,
			WorkloadName:       wl.Name,
			WorkloadPhase:      string(wl.Status.Phase),
			PullRequestURL:     wl.Status.PullRequestURL,
			PlannerModel:       wl.Status.PlannerModel,
			ActivePlan:         wl.Status.ActivePlan.DeepCopy(),
			Tasks:              tasks,
			PendingDecisionRef: pendingDec,
			UpdatedAt:          &updated,
		})
	}
	return cards, coveredIssues, coveredPRURLs
}

func projectBacklogAndPRCards(
	sortedBoards []meithealv1alpha1.RepositoryBoard,
	filterBoard string,
	coveredIssues map[string]bool,
	coveredPRURLs map[string]bool,
) []KanbanCard {
	cards := make([]KanbanCard, 0)
	for _, b := range sortedBoards {
		if filterBoard != "" && b.Name != filterBoard {
			continue
		}
		for _, iss := range b.Status.Issues {
			if coveredIssues[issueKey(b.Spec.Repo, iss.Number)] {
				continue
			}
			var updated *time.Time
			if iss.UpdatedAt != nil {
				t := iss.UpdatedAt.Time
				updated = &t
			}
			cards = append(cards, KanbanCard{
				ID:          fmt.Sprintf("issue:%s:%d", b.Name, iss.Number),
				Column:      ColumnBacklog,
				BoardName:   b.Name,
				Repo:        b.Spec.Repo,
				IssueNumber: iss.Number,
				Title:       iss.Title,
				HTMLURL:     iss.HTMLURL,
				Labels:      append([]string(nil), iss.Labels...),
				UpdatedAt:   updated,
			})
		}
		for _, pr := range b.Status.PullRequests {
			if pr.HTMLURL != "" && coveredPRURLs[pr.HTMLURL] {
				continue
			}
			var updated *time.Time
			if pr.UpdatedAt != nil {
				t := pr.UpdatedAt.Time
				updated = &t
			}
			cards = append(cards, KanbanCard{
				ID:                fmt.Sprintf("pr:%s:%d", b.Name, pr.Number),
				Column:            ColumnPRReady,
				BoardName:         b.Name,
				Repo:              b.Spec.Repo,
				IssueNumber:       pr.LinkedIssue,
				Title:             pr.Title,
				HTMLURL:           pr.HTMLURL,
				PullRequestURL:    pr.HTMLURL,
				PullRequestNumber: pr.Number,
				Draft:             pr.Draft,
				UpdatedAt:         updated,
			})
		}
	}
	return cards
}

func projectFleetNodes(
	raw []meithealv1alpha1.FleetNode, activeTasksByNode map[string]int, now time.Time,
) []FleetNodeSummary {
	sorted := append([]meithealv1alpha1.FleetNode(nil), raw...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	nodes := make([]FleetNodeSummary, 0, len(sorted))
	for i := range sorted {
		n := &sorted[i]
		var hb *time.Time
		if n.Status.LastHeartbeatTime != nil {
			t := n.Status.LastHeartbeatTime.Time
			hb = &t
		}
		nodes = append(nodes, FleetNodeSummary{
			Name:          n.Name,
			Phase:         string(n.Status.Phase),
			AlwaysOn:      n.Labels["always-on"] != "false",
			Online:        !n.HeartbeatStale(now),
			ActiveTasks:   activeTasksByNode[n.Name],
			LastHeartbeat: hb,
			Labels:        n.Labels,
		})
	}
	return nodes
}

func projectAgents(raw []meithealv1alpha1.Agent) []AgentSummary {
	sorted := append([]meithealv1alpha1.Agent(nil), raw...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	agents := make([]AgentSummary, 0, len(sorted))
	for i := range sorted {
		a := &sorted[i]
		rt := a.Spec.Runtime
		if rt == "" {
			rt = meithealv1alpha1.ExecutorRuntimeNative
		}
		agents = append(agents, AgentSummary{
			Name:     a.Name,
			Role:     a.Spec.Role,
			Provider: a.Spec.Provider,
			Runtime:  rt,
			Model:    a.Spec.ProviderConfig.Model,
		})
	}
	return agents
}

func countByColumn(cards []KanbanCard) map[Column]int {
	counts := map[Column]int{
		ColumnBacklog:      0,
		ColumnPlanning:     0,
		ColumnPlanApproval: 0,
		ColumnBuilding:     0,
		ColumnVerifyReview: 0,
		ColumnPRReady:      0,
	}
	for _, c := range cards {
		counts[c.Column]++
	}
	return counts
}

func classifyWorkloadColumn(
	wl *meithealv1alpha1.Workload, tasks []TaskSummary, pendingDecision string,
) Column {
	if wl.Status.PullRequestURL != "" || wl.Status.Phase == meithealv1alpha1.WorkloadPhaseCompleted {
		return ColumnPRReady
	}
	if wl.Status.Phase == meithealv1alpha1.WorkloadPhasePlanned {
		return ColumnPlanApproval
	}
	if wl.Status.Phase == meithealv1alpha1.WorkloadPhasePlanning ||
		(wl.Status.Phase == "" && wl.Spec.PlannerAgentRef != nil) {
		if pendingDecision != "" {
			return ColumnPlanApproval
		}
		return ColumnPlanning
	}
	hasVerifyOrReview := false
	hasActiveCode := false
	for _, t := range tasks {
		active := t.Phase == meithealv1alpha1.AgenticTaskPhasePending ||
			t.Phase == meithealv1alpha1.AgenticTaskPhaseScheduled ||
			t.Phase == meithealv1alpha1.AgenticTaskPhaseRunning
		if !active {
			continue
		}
		switch t.Kind {
		case meithealv1alpha1.AgenticTaskKindVerify, meithealv1alpha1.AgenticTaskKindReview:
			hasVerifyOrReview = true
		default:
			hasActiveCode = true
		}
	}
	if hasVerifyOrReview && !hasActiveCode {
		return ColumnVerifyReview
	}
	return ColumnBuilding
}

func issueKey(repo string, num int32) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(repo), num)
}
