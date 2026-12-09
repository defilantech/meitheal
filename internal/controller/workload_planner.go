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
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

const (
	conditionTypeCloudPlannerSuppressed = "CloudPlannerSuppressed"

	planStepBase = "plan"

	// Result extra keys exchanged between AgenticTaskKindPlan and WorkloadReconciler.
	extraKeySlicePlan         = "slicePlan"
	extraKeyUnsliceableReason = "unsliceableReason"
	extraKeyPlanValidationErr = "planValidationError"
	extraKeyPullRequestURL    = "pullRequestURL"
	extraKeyPRURL             = "prURL"

	decisionOptionApprove   = "approve"
	decisionOptionReplan    = "replan"
	decisionOptionReplanEsc = "replan-escalation"
	decisionOptionAbort     = "abort"
)

type taskResultEnvelope struct {
	Summary string         `json:"summary"`
	Error   string         `json:"error"`
	Extra   map[string]any `json:"extra"`
}

func decodeTaskResultEnvelope(task *meithealv1alpha1.AgenticTask) taskResultEnvelope {
	var env taskResultEnvelope
	if task == nil || task.Status.Result == nil || len(task.Status.Result.Raw) == 0 {
		return env
	}
	_ = json.Unmarshal(task.Status.Result.Raw, &env)
	return env
}

// isPlannerDriven reports whether w uses the in-cluster planner stage (no
// explicit Pipeline, and PlannerAgentRef is set).
func isPlannerDriven(w *meithealv1alpha1.Workload) bool {
	return len(w.Spec.Pipeline) == 0 && w.Spec.PlannerAgentRef != nil && w.Spec.PlannerAgentRef.Name != ""
}

// partitionPlanChildren splits a Workload's child AgenticTasks into plan tasks
// (sorted by round index: plan, plan-r1, plan-r2, ...) and non-plan execution
// tasks.
func partitionPlanChildren(
	w *meithealv1alpha1.Workload, children []meithealv1alpha1.AgenticTask,
) (planTasks, execTasks []meithealv1alpha1.AgenticTask) {
	for i := range children {
		if children[i].Spec.Kind == meithealv1alpha1.AgenticTaskKindPlan {
			planTasks = append(planTasks, children[i])
		} else {
			execTasks = append(execTasks, children[i])
		}
	}
	sort.Slice(planTasks, func(i, j int) bool {
		return planRoundOf(w.Name, planTasks[i].Name) < planRoundOf(w.Name, planTasks[j].Name)
	})
	return planTasks, execTasks
}

func planRoundOf(workloadName, taskName string) int {
	step := strings.TrimPrefix(taskName, workloadName+"-")
	if step == planStepBase {
		return 0
	}
	if rest, ok := strings.CutPrefix(step, planStepBase+"-r"); ok {
		if n, err := strconv.Atoi(rest); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func planStepName(round int) string {
	if round <= 0 {
		return planStepBase
	}
	return fmt.Sprintf("%s-r%d", planStepBase, round)
}

func planDecisionName(workloadName, suffix string, round int) string {
	if round <= 0 {
		return fmt.Sprintf("%s-%s", workloadName, suffix)
	}
	return fmt.Sprintf("%s-%s-r%d", workloadName, suffix, round)
}

// filterSupersededPlanTasks drops plan tasks once downstream execution tasks
// exist so an earlier unsliceable/rejected plan round never pins a Workload to
// Failed after a replan succeeded and shipped execution tasks.
func filterSupersededPlanTasks(
	w *meithealv1alpha1.Workload, children []meithealv1alpha1.AgenticTask,
) []meithealv1alpha1.AgenticTask {
	planTasks, execTasks := partitionPlanChildren(w, children)
	if len(planTasks) == 0 {
		return children
	}
	if len(execTasks) > 0 {
		return execTasks
	}
	return []meithealv1alpha1.AgenticTask{planTasks[len(planTasks)-1]}
}

func appendUniqueTaskRefs(existing, added []corev1.ObjectReference) []corev1.ObjectReference {
	seen := make(map[string]struct{}, len(existing))
	out := make([]corev1.ObjectReference, 0, len(existing)+len(added))
	for _, ref := range existing {
		seen[ref.Name] = struct{}{}
		out = append(out, ref)
	}
	for _, ref := range added {
		if _, ok := seen[ref.Name]; ok {
			continue
		}
		seen[ref.Name] = struct{}{}
		out = append(out, ref)
	}
	return out
}

// reconcilePlannerWorkload drives a planner-enabled Workload until downstream
// execution tasks are created (after which normal rollup takes over).
func (r *WorkloadReconciler) reconcilePlannerWorkload(
	ctx context.Context, w *meithealv1alpha1.Workload, planTasks []meithealv1alpha1.AgenticTask,
) (ctrl.Result, error) {
	log := logf.FromContext(ctx).WithName("workload-planner").WithValues("workload", w.Name)

	// Already terminal (e.g. PlanAborted / PlanRejected / CloudPlannerSuppressed).
	if w.Status.Phase == meithealv1alpha1.WorkloadPhaseFailed ||
		w.Status.Phase == meithealv1alpha1.WorkloadPhaseCompleted {
		return ctrl.Result{}, nil
	}

	if w.Spec.CoderAgentRef == nil || w.Spec.CoderAgentRef.Name == "" {
		return r.failWorkload(ctx, w, "MissingCoderAgent",
			"plannerAgentRef requires coderAgentRef to dispatch approved slices")
	}
	if strings.TrimSpace(w.Spec.Repo) == "" {
		return r.failWorkload(ctx, w, "MissingRepo",
			"plannerAgentRef requires spec.repo in owner/name format")
	}
	if len(w.Spec.Issues) > 1 {
		return r.failWorkload(ctx, w, "TooManyIssues",
			"in-cluster planner handles at most one issue per Workload")
	}

	// Fast-path: caller supplied a pre-approved SlicePlanSpec on spec.approvedPlan.
	if w.Spec.ApprovedPlan != nil {
		if errs := meithealv1alpha1.ValidateSlicePlan(
			w.Spec.ApprovedPlan, field.NewPath("spec", "approvedPlan"),
		); len(errs) > 0 {
			return r.failWorkload(ctx, w, "InvalidApprovedPlan", errs.ToAggregate().Error())
		}
		return r.dispatchApprovedPlan(ctx, w, w.Spec.ApprovedPlan)
	}

	// Stage 0: No plan task exists yet -> enforce sovereignty gate and emit round 0.
	if len(planTasks) == 0 {
		return r.emitPlanTask(ctx, w, 0, *w.Spec.PlannerAgentRef, "")
	}

	latest := planTasks[len(planTasks)-1]
	round := planRoundOf(w.Name, latest.Name)

	// Stage 1: Plan task is still in flight.
	if !isTaskTerminal(&latest) {
		return r.syncPlanningStatus(ctx, w, nil, "PlannerRunning",
			fmt.Sprintf("planner task %s is %s", latest.Name, latest.Status.Phase))
	}

	// Stage 2: Plan task is terminal -> parse & validate SlicePlanSpec.
	plan, failReason, evidence := extractAndValidatePlan(&latest)
	if failReason != "" {
		log.Info("planner task did not yield a valid plan; parking unsliceable decision",
			"task", latest.Name, "reason", failReason)
		return r.handleUnsliceablePlan(ctx, w, round, &latest, failReason, evidence)
	}

	requireApproval := w.Spec.RequirePlanApproval == nil || *w.Spec.RequirePlanApproval
	if !requireApproval {
		return r.dispatchApprovedPlan(ctx, w, plan)
	}

	return r.handlePlanApproval(ctx, w, round, &latest, plan)
}

func isTaskTerminal(t *meithealv1alpha1.AgenticTask) bool {
	return t.Status.Phase == meithealv1alpha1.AgenticTaskPhaseSucceeded ||
		t.Status.Phase == meithealv1alpha1.AgenticTaskPhaseFailed
}

// checkCloudPlannerAllowed enforces the fail-closed sovereignty gate for
// non-local planner Agents: BOTH operator --allow-cloud-providers AND explicit
// Workload spec.allowCloudPlanners=true must be set.
func (r *WorkloadReconciler) checkCloudPlannerAllowed(
	ctx context.Context, w *meithealv1alpha1.Workload, ref corev1.LocalObjectReference,
) (*meithealv1alpha1.Agent, string, error) {
	var agent meithealv1alpha1.Agent
	key := types.NamespacedName{Name: ref.Name, Namespace: w.Namespace}
	if err := r.Get(ctx, key, &agent); err != nil {
		return nil, "", fmt.Errorf("get planner agent %s: %w", key, err)
	}
	if agent.Spec.Provider == "" || agent.Spec.Provider == meithealv1alpha1.AgentProviderLocal {
		return &agent, "", nil
	}
	if !r.AllowCloudProviders {
		return &agent, fmt.Sprintf("%s (provider=%s; operator --allow-cloud-providers=false)",
			agent.Name, agent.Spec.Provider), nil
	}
	if w.Spec.AllowCloudPlanners == nil || !*w.Spec.AllowCloudPlanners {
		return &agent, fmt.Sprintf("%s (provider=%s; workload spec.allowCloudPlanners is not true)",
			agent.Name, agent.Spec.Provider), nil
	}
	return &agent, "", nil
}

func (r *WorkloadReconciler) emitPlanTask(
	ctx context.Context,
	w *meithealv1alpha1.Workload,
	round int,
	plannerRef corev1.LocalObjectReference,
	humanNote string,
) (ctrl.Result, error) {
	agent, blockedMsg, err := r.checkCloudPlannerAllowed(ctx, w, plannerRef)
	if err != nil {
		return r.failWorkload(ctx, w, "AgentResolveFailed", err.Error())
	}
	if blockedMsg != "" {
		patch := client.MergeFrom(w.DeepCopy())
		now := metav1.Now()
		w.Status.Phase = meithealv1alpha1.WorkloadPhaseFailed
		setCondition(&w.Status.Conditions, metav1.Condition{
			Type:               conditionTypeCloudPlannerSuppressed,
			Status:             metav1.ConditionTrue,
			Reason:             "SovereigntyGate",
			Message:            "blocked cloud planner: " + blockedMsg,
			LastTransitionTime: now,
		})
		setCondition(&w.Status.Conditions, metav1.Condition{
			Type:               conditionTypePlanned,
			Status:             metav1.ConditionFalse,
			Reason:             "CloudPlannerSuppressed",
			Message:            "blocked cloud planner: " + blockedMsg,
			LastTransitionTime: now,
		})
		return ctrl.Result{}, r.Status().Patch(ctx, w, patch)
	}

	var issueNum int32
	if len(w.Spec.Issues) == 1 {
		issueNum = w.Spec.Issues[0]
	}
	baseBranch := w.Spec.BaseBranch
	if baseBranch == "" {
		baseBranch = "main"
	}
	prefix := intentPromptPrefix(w)
	if strings.TrimSpace(humanNote) != "" {
		if prefix != "" {
			prefix += "\n\n"
		}
		prefix += "Maintainer guidance for this re-plan:\n" + strings.TrimSpace(humanNote)
	}

	step := meithealv1alpha1.PipelineStep{
		Name:     planStepName(round),
		Kind:     meithealv1alpha1.AgenticTaskKindPlan,
		AgentRef: plannerRef,
		Payload: meithealv1alpha1.AgenticTaskPayload{
			Repo:         w.Spec.Repo,
			Issue:        issueNum,
			BaseBranch:   baseBranch,
			Prompt:       strings.TrimSpace(w.Spec.Intent),
			PromptPrefix: prefix,
		},
	}

	created, err := r.renderAndCreate(ctx, w, []meithealv1alpha1.PipelineStep{step})
	if err != nil {
		return ctrl.Result{}, err
	}

	pending, _ := r.countPendingDecisions(ctx, w)
	patch := client.MergeFrom(w.DeepCopy())
	w.Status.Phase = meithealv1alpha1.WorkloadPhasePlanning
	w.Status.Tasks = appendUniqueTaskRefs(w.Status.Tasks, created)
	w.Status.PendingDecisions = pending
	if model := resolvedAgentModel(agent); model != "" {
		w.Status.PlannerModel = model
	}
	setCondition(&w.Status.Conditions, metav1.Condition{
		Type:               conditionTypePlanned,
		Status:             metav1.ConditionFalse,
		Reason:             "PlannerRunning",
		Message:            fmt.Sprintf("dispatched planner task %s using agent %s", step.Name, plannerRef.Name),
		LastTransitionTime: metav1.Now(),
	})
	return ctrl.Result{}, r.Status().Patch(ctx, w, patch)
}

func resolvedAgentModel(a *meithealv1alpha1.Agent) string {
	if a == nil {
		return ""
	}
	if a.Spec.ProviderConfig != nil && a.Spec.ProviderConfig.Model != "" {
		return a.Spec.ProviderConfig.Model
	}
	return a.Spec.Model
}

func (r *WorkloadReconciler) syncPlanningStatus(
	ctx context.Context, w *meithealv1alpha1.Workload, plan *meithealv1alpha1.SlicePlanSpec, reason, msg string,
) (ctrl.Result, error) {
	pending, _ := r.countPendingDecisions(ctx, w)
	patch := client.MergeFrom(w.DeepCopy())
	w.Status.Phase = meithealv1alpha1.WorkloadPhasePlanning
	w.Status.PendingDecisions = pending
	if plan != nil {
		w.Status.ActivePlan = plan.DeepCopy()
	}
	setCondition(&w.Status.Conditions, metav1.Condition{
		Type:               conditionTypePlanned,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            msg,
		LastTransitionTime: metav1.Now(),
	})
	return ctrl.Result{}, r.Status().Patch(ctx, w, patch)
}

// extractAndValidatePlan reads a terminal plan task's result and runs
// ValidateSlicePlan as a hard defense-in-depth barrier before anything can be
// presented for approval or dispatched to coders.
func extractAndValidatePlan(
	task *meithealv1alpha1.AgenticTask,
) (*meithealv1alpha1.SlicePlanSpec, string, map[string]string) {
	ev := map[string]string{
		"planTask": task.Name,
		"phase":    string(task.Status.Phase),
	}
	env := decodeTaskResultEnvelope(task)
	if task.Status.Phase == meithealv1alpha1.AgenticTaskPhaseFailed {
		reason := env.Error
		if reason == "" {
			reason = env.Summary
		}
		if reason == "" {
			reason = "planner task failed"
		}
		ev["error"] = reason
		return nil, reason, ev
	}
	if task.Status.Result == nil || len(task.Status.Result.Raw) == 0 {
		return nil, "planner task finished without a result", ev
	}
	if u, ok := env.Extra[extraKeyUnsliceableReason].(string); ok && strings.TrimSpace(u) != "" {
		ev[extraKeyUnsliceableReason] = u
		return nil, "planner marked issue unsliceable: " + strings.TrimSpace(u), ev
	}
	if verr, ok := env.Extra[extraKeyPlanValidationErr].(string); ok && strings.TrimSpace(verr) != "" {
		ev[extraKeyPlanValidationErr] = verr
		return nil, "planner output failed validation: " + strings.TrimSpace(verr), ev
	}
	if !task.SucceededOnTarget() {
		reason := env.Summary
		if reason == "" {
			reason = fmt.Sprintf("planner returned verdict %s", task.Status.Verdict)
		}
		ev["verdict"] = string(task.Status.Verdict)
		return nil, reason, ev
	}

	rawPlan, ok := env.Extra[extraKeySlicePlan]
	if !ok || rawPlan == nil {
		return nil, "planner returned GO without extra.slicePlan", ev
	}
	planBytes, err := marshalExtraValue(rawPlan)
	if err != nil {
		return nil, fmt.Sprintf("encode extra.slicePlan: %v", err), ev
	}
	var plan meithealv1alpha1.SlicePlanSpec
	if err := json.Unmarshal(planBytes, &plan); err != nil {
		return nil, fmt.Sprintf("decode extra.slicePlan: %v", err), ev
	}
	if errs := meithealv1alpha1.ValidateSlicePlan(&plan, field.NewPath("slicePlan")); len(errs) > 0 {
		msg := errs.ToAggregate().Error()
		ev[extraKeyPlanValidationErr] = msg
		return nil, "planner emitted invalid slice plan: " + msg, ev
	}
	return &plan, "", ev
}

func marshalExtraValue(v any) ([]byte, error) {
	if s, ok := v.(string); ok {
		return []byte(s), nil
	}
	return json.Marshal(v)
}

func (r *WorkloadReconciler) handleUnsliceablePlan(
	ctx context.Context,
	w *meithealv1alpha1.Workload,
	round int,
	planTask *meithealv1alpha1.AgenticTask,
	reason string,
	evidence map[string]string,
) (ctrl.Result, error) {
	options := []string{decisionOptionReplan, decisionOptionAbort}
	if w.Spec.EscalationPlannerAgentRef != nil && w.Spec.EscalationPlannerAgentRef.Name != "" {
		options = []string{decisionOptionReplan, decisionOptionReplanEsc, decisionOptionAbort}
	}
	decName := planDecisionName(w.Name, "unsliceable", round)
	dec, err := r.ensureDecision(ctx, w, decName, meithealv1alpha1.DecisionSpec{
		WorkloadRef: &corev1.LocalObjectReference{Name: w.Name},
		TaskRef:     &corev1.LocalObjectReference{Name: planTask.Name},
		Repo:        w.Spec.Repo,
		Issue:       singleIssue(w),
		Stage:       planStepBase,
		Kind:        meithealv1alpha1.DecisionKindUnsliceable,
		Summary:     reason,
		Evidence:    evidence,
		Options:     options,
	})
	if err != nil {
		return ctrl.Result{}, err
	}

	if dec.Spec.Resolution == nil {
		return r.markAwaitingDecision(ctx, w, nil, metav1.ConditionFalse, "PlanUnsliceable", reason)
	}

	if err := r.markDecisionApplied(ctx, dec); err != nil {
		return ctrl.Result{}, err
	}
	switch strings.TrimSpace(dec.Spec.Resolution.Answer) {
	case decisionOptionReplan:
		return r.emitPlanTask(ctx, w, round+1, *w.Spec.PlannerAgentRef, dec.Spec.Resolution.Note)
	case decisionOptionReplanEsc:
		if w.Spec.EscalationPlannerAgentRef == nil || w.Spec.EscalationPlannerAgentRef.Name == "" {
			return r.failWorkload(ctx, w, "MissingEscalationPlanner",
				"replan-escalation selected but spec.escalationPlannerAgentRef is unset")
		}
		return r.emitPlanTask(ctx, w, round+1, *w.Spec.EscalationPlannerAgentRef, dec.Spec.Resolution.Note)
	default:
		return r.failWorkload(ctx, w, "PlanAborted", "maintainer aborted unsliceable plan")
	}
}

func (r *WorkloadReconciler) handlePlanApproval(
	ctx context.Context,
	w *meithealv1alpha1.Workload,
	round int,
	planTask *meithealv1alpha1.AgenticTask,
	plan *meithealv1alpha1.SlicePlanSpec,
) (ctrl.Result, error) {
	options := []string{decisionOptionApprove, decisionOptionReplan, decisionOptionAbort}
	if w.Spec.EscalationPlannerAgentRef != nil && w.Spec.EscalationPlannerAgentRef.Name != "" {
		options = []string{decisionOptionApprove, decisionOptionReplan, decisionOptionReplanEsc, decisionOptionAbort}
	}
	summary := fmt.Sprintf("Approve %d-slice plan for %s", len(plan.Slices), w.Spec.Repo)
	if n := singleIssue(w); n > 0 {
		summary = fmt.Sprintf("Approve %d-slice plan for %s#%d", len(plan.Slices), w.Spec.Repo, n)
	}
	decName := planDecisionName(w.Name, "plan-approval", round)
	dec, err := r.ensureDecision(ctx, w, decName, meithealv1alpha1.DecisionSpec{
		WorkloadRef:  &corev1.LocalObjectReference{Name: w.Name},
		TaskRef:      &corev1.LocalObjectReference{Name: planTask.Name},
		Repo:         w.Spec.Repo,
		Issue:        singleIssue(w),
		Stage:        planStepBase,
		Kind:         meithealv1alpha1.DecisionKindPlanApproval,
		Summary:      summary,
		Options:      options,
		PlanSnapshot: plan.DeepCopy(),
	})
	if err != nil {
		return ctrl.Result{}, err
	}

	if dec.Spec.Resolution == nil {
		return r.markAwaitingDecision(ctx, w, plan, metav1.ConditionTrue, "AwaitingPlanApproval",
			fmt.Sprintf("waiting for approval on Decision %s", dec.Name))
	}

	answer := strings.TrimSpace(dec.Spec.Resolution.Answer)
	switch answer {
	case decisionOptionApprove:
		chosen := plan
		if dec.Spec.Resolution.EditedPlan != nil {
			if errs := meithealv1alpha1.ValidateSlicePlan(
				dec.Spec.Resolution.EditedPlan, field.NewPath("spec", "resolution", "editedPlan"),
			); len(errs) > 0 {
				return r.failWorkload(ctx, w, "InvalidEditedPlan", errs.ToAggregate().Error())
			}
			chosen = dec.Spec.Resolution.EditedPlan
		}
		if err := r.markDecisionApplied(ctx, dec); err != nil {
			return ctrl.Result{}, err
		}
		return r.dispatchApprovedPlan(ctx, w, chosen)
	case decisionOptionReplan:
		if err := r.markDecisionApplied(ctx, dec); err != nil {
			return ctrl.Result{}, err
		}
		return r.emitPlanTask(ctx, w, round+1, *w.Spec.PlannerAgentRef, dec.Spec.Resolution.Note)
	case decisionOptionReplanEsc:
		if w.Spec.EscalationPlannerAgentRef == nil || w.Spec.EscalationPlannerAgentRef.Name == "" {
			return r.failWorkload(ctx, w, "MissingEscalationPlanner",
				"replan-escalation selected but spec.escalationPlannerAgentRef is unset")
		}
		if err := r.markDecisionApplied(ctx, dec); err != nil {
			return ctrl.Result{}, err
		}
		return r.emitPlanTask(ctx, w, round+1, *w.Spec.EscalationPlannerAgentRef, dec.Spec.Resolution.Note)
	default:
		if err := r.markDecisionApplied(ctx, dec); err != nil {
			return ctrl.Result{}, err
		}
		return r.failWorkload(ctx, w, "PlanRejected", "maintainer rejected plan")
	}
}

func (r *WorkloadReconciler) ensureDecision(
	ctx context.Context, w *meithealv1alpha1.Workload, name string, spec meithealv1alpha1.DecisionSpec,
) (*meithealv1alpha1.Decision, error) {
	var existing meithealv1alpha1.Decision
	key := types.NamespacedName{Namespace: w.Namespace, Name: name}
	if err := r.Get(ctx, key, &existing); err == nil {
		return &existing, nil
	} else if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("get decision %s: %w", key, err)
	}

	d := &meithealv1alpha1.Decision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: w.Namespace,
			Labels: map[string]string{
				labelWorkload: w.Name,
			},
		},
		Spec: spec,
	}
	if err := controllerutil.SetControllerReference(w, d, r.Scheme); err != nil {
		return nil, fmt.Errorf("set owner ref on decision %s: %w", name, err)
	}
	if err := r.Create(ctx, d); err != nil {
		if apierrors.IsAlreadyExists(err) {
			if gerr := r.Get(ctx, key, &existing); gerr != nil {
				return nil, gerr
			}
			return &existing, nil
		}
		return nil, fmt.Errorf("create decision %s: %w", name, err)
	}
	return d, nil
}

func (r *WorkloadReconciler) markDecisionApplied(ctx context.Context, d *meithealv1alpha1.Decision) error {
	if d.Status.Phase == meithealv1alpha1.DecisionPhaseApplied {
		return nil
	}
	patch := client.MergeFrom(d.DeepCopy())
	now := metav1.Now()
	d.Status.Phase = meithealv1alpha1.DecisionPhaseApplied
	d.Status.AppliedAt = &now
	return r.Status().Patch(ctx, d, patch)
}

func (r *WorkloadReconciler) markAwaitingDecision(
	ctx context.Context,
	w *meithealv1alpha1.Workload,
	plan *meithealv1alpha1.SlicePlanSpec,
	plannedStatus metav1.ConditionStatus,
	reason, message string,
) (ctrl.Result, error) {
	pending, _ := r.countPendingDecisions(ctx, w)
	patch := client.MergeFrom(w.DeepCopy())
	w.Status.Phase = meithealv1alpha1.WorkloadPhasePlanned
	w.Status.PendingDecisions = pending
	if plan != nil {
		w.Status.ActivePlan = plan.DeepCopy()
	}
	setCondition(&w.Status.Conditions, metav1.Condition{
		Type:               conditionTypePlanned,
		Status:             plannedStatus,
		Reason:             reason,
		Message:            message,
		LastTransitionTime: metav1.Now(),
	})
	return ctrl.Result{}, r.Status().Patch(ctx, w, patch)
}

func (r *WorkloadReconciler) dispatchApprovedPlan(
	ctx context.Context, w *meithealv1alpha1.Workload, plan *meithealv1alpha1.SlicePlanSpec,
) (ctrl.Result, error) {
	steps := expandApprovedPlan(w, plan)
	if w.Spec.MaxTasks > 0 && len(steps) > int(w.Spec.MaxTasks) {
		steps = steps[:w.Spec.MaxTasks]
	}

	steps, suppressed, filterErr := r.filterCloudProviders(ctx, w, steps)
	if filterErr != nil {
		return r.failWorkload(ctx, w, "AgentResolveFailed", filterErr.Error())
	}

	created, renderErr := r.renderAndCreate(ctx, w, steps)
	pending, _ := r.countPendingDecisions(ctx, w)

	patch := client.MergeFrom(w.DeepCopy())
	now := metav1.Now()
	w.Status.Phase = meithealv1alpha1.WorkloadPhaseDispatched
	w.Status.ActivePlan = plan.DeepCopy()
	w.Status.Tasks = appendUniqueTaskRefs(w.Status.Tasks, created)
	w.Status.PendingDecisions = pending
	setCondition(&w.Status.Conditions, metav1.Condition{
		Type:               conditionTypePlanned,
		Status:             metav1.ConditionTrue,
		Reason:             "PlanApproved",
		Message:            fmt.Sprintf("dispatched %d execution task(s) from %d-slice plan", len(created), len(plan.Slices)),
		LastTransitionTime: now,
	})
	setCondition(&w.Status.Conditions, metav1.Condition{
		Type:               conditionTypeDispatched,
		Status:             metav1.ConditionTrue,
		Reason:             "ChildrenInFlight",
		Message:            fmt.Sprintf("%d execution task(s) dispatched", len(created)),
		LastTransitionTime: now,
	})
	if len(suppressed) > 0 {
		setCondition(&w.Status.Conditions, metav1.Condition{
			Type:               conditionTypeCloudReviewersSuppressed,
			Status:             metav1.ConditionTrue,
			Reason:             "SovereigntyGate",
			Message:            fmt.Sprintf("skipped %d cloud-provider Agent(s): %s", len(suppressed), strings.Join(suppressed, "; ")),
			LastTransitionTime: now,
		})
	}
	if err := r.Status().Patch(ctx, w, patch); err != nil {
		return ctrl.Result{}, fmt.Errorf("patch workload status after plan dispatch: %w", err)
	}
	return ctrl.Result{}, renderErr
}

// expandApprovedPlan turns a validated SlicePlanSpec into executable
// PipelineSteps:
//   - Single-slice plans emit code-<name> -> [verify] -> [review-<i>].
//   - Multi-slice plans emit code-<name> (with automatic DependsOn chaining if
//     any two slices overlap on a file) -> integrate -> reconcile -> [verify]
//     -> [review-<i>].
func expandApprovedPlan(w *meithealv1alpha1.Workload, plan *meithealv1alpha1.SlicePlanSpec) []meithealv1alpha1.PipelineStep {
	issueNum := singleIssue(w)
	baseBranch := w.Spec.BaseBranch
	if baseBranch == "" {
		baseBranch = "main"
	}
	openPR := w.Spec.OpenPullRequest == nil || *w.Spec.OpenPullRequest

	if len(plan.Slices) == 1 {
		s := plan.Slices[0]
		stepName := "code-" + s.Name
		branch := fmt.Sprintf("meitheal/%s/slice-%s", w.Name, s.Name)
		if issueNum > 0 {
			branch = fmt.Sprintf("meitheal/%s/issue-%d", w.Name, issueNum)
		}
		steps := []meithealv1alpha1.PipelineStep{
			{
				Name:     stepName,
				Kind:     meithealv1alpha1.AgenticTaskKindIssueFix,
				AgentRef: *w.Spec.CoderAgentRef,
				Payload: meithealv1alpha1.AgenticTaskPayload{
					Repo:           w.Spec.Repo,
					Issue:          issueNum,
					Branch:         branch,
					BaseBranch:     baseBranch,
					AllowOverwrite: w.Spec.AllowOverwrite,
					OwnedFiles:     append([]string(nil), s.Files...),
					PromptPrefix:   renderSliceCoderPrefix(plan, s),
				},
			},
		}
		reviewDep := stepName
		if w.Spec.VerifierAgentRef != nil && w.Spec.VerifierAgentRef.Name != "" {
			steps = append(steps, meithealv1alpha1.PipelineStep{
				Name:     "verify",
				Kind:     meithealv1alpha1.AgenticTaskKindVerify,
				AgentRef: *w.Spec.VerifierAgentRef,
				Payload: meithealv1alpha1.AgenticTaskPayload{
					Repo:       w.Spec.Repo,
					Issue:      issueNum,
					Branch:     branch,
					BaseBranch: baseBranch,
				},
				DependsOn: []string{stepName},
			})
			reviewDep = "verify"
		}
		for i, rev := range w.Spec.ReviewerAgentRefs {
			steps = append(steps, meithealv1alpha1.PipelineStep{
				Name:     fmt.Sprintf("review-%d", i),
				Kind:     meithealv1alpha1.AgenticTaskKindReview,
				AgentRef: rev,
				Payload: meithealv1alpha1.AgenticTaskPayload{
					Repo:            w.Spec.Repo,
					Issue:           issueNum,
					Branch:          branch,
					BaseBranch:      baseBranch,
					OpenPullRequest: openPR,
				},
				DependsOn: []string{reviewDep},
			})
		}
		return steps
	}

	// Multi-slice expansion with automatic intra-plan file-overlap serialization.
	integBranch := fmt.Sprintf("meitheal/%s/integ", w.Name)
	steps := make([]meithealv1alpha1.PipelineStep, 0, len(plan.Slices)+3+len(w.Spec.ReviewerAgentRefs))
	sliceStepNames := make([]string, 0, len(plan.Slices))
	integSlices := make([]meithealv1alpha1.SliceRef, 0, len(plan.Slices))
	reconSlices := make([]meithealv1alpha1.SliceRef, 0, len(plan.Slices))
	fileLastOwner := make(map[string]string)

	for _, s := range plan.Slices {
		stepName := "code-" + s.Name
		branch := fmt.Sprintf("meitheal/%s/slice-%s", w.Name, s.Name)

		depSet := make(map[string]struct{})
		var deps []string
		for _, f := range s.Files {
			if prev, ok := fileLastOwner[f]; ok && prev != stepName {
				if _, seen := depSet[prev]; !seen {
					depSet[prev] = struct{}{}
					deps = append(deps, prev)
				}
			}
			fileLastOwner[f] = stepName
		}
		sort.Strings(deps)

		steps = append(steps, meithealv1alpha1.PipelineStep{
			Name:     stepName,
			Kind:     meithealv1alpha1.AgenticTaskKindIssueFix,
			AgentRef: *w.Spec.CoderAgentRef,
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:           w.Spec.Repo,
				Issue:          issueNum,
				Branch:         branch,
				BaseBranch:     baseBranch,
				AllowOverwrite: w.Spec.AllowOverwrite,
				OwnedFiles:     append([]string(nil), s.Files...),
				PromptPrefix:   renderSliceCoderPrefix(plan, s),
			},
			DependsOn: deps,
		})
		sliceStepNames = append(sliceStepNames, stepName)
		integSlices = append(integSlices, meithealv1alpha1.SliceRef{
			Name:   s.Name,
			Branch: branch,
			Files:  append([]string(nil), s.Files...),
		})
		reconSlices = append(reconSlices, meithealv1alpha1.SliceRef{
			Name:  s.Name,
			Files: append([]string(nil), s.Files...),
		})
	}

	integrateAgent := resolveIntegrateAgent(w)
	reconcileAgent := resolveReconcileAgent(w)

	steps = append(steps, meithealv1alpha1.PipelineStep{
		Name:     "integrate",
		Kind:     meithealv1alpha1.AgenticTaskKindIntegrate,
		AgentRef: integrateAgent,
		Payload: meithealv1alpha1.AgenticTaskPayload{
			Repo:       w.Spec.Repo,
			Issue:      issueNum,
			Branch:     integBranch,
			BaseBranch: baseBranch,
			Slices:     integSlices,
		},
		DependsOn: sliceStepNames,
	})
	steps = append(steps, meithealv1alpha1.PipelineStep{
		Name:     "reconcile",
		Kind:     meithealv1alpha1.AgenticTaskKindReconcile,
		AgentRef: reconcileAgent,
		Payload: meithealv1alpha1.AgenticTaskPayload{
			Repo:              w.Spec.Repo,
			Issue:             issueNum,
			Branch:            integBranch,
			BaseBranch:        baseBranch,
			Slices:            reconSlices,
			Contract:          plan.Contract,
			SharedIdentifiers: append([]meithealv1alpha1.SharedIdentifier(nil), plan.SharedIdentifiers...),
		},
		DependsOn: []string{"integrate"},
	})

	reviewDep := "reconcile"
	if w.Spec.VerifierAgentRef != nil && w.Spec.VerifierAgentRef.Name != "" {
		steps = append(steps, meithealv1alpha1.PipelineStep{
			Name:     "verify",
			Kind:     meithealv1alpha1.AgenticTaskKindVerify,
			AgentRef: *w.Spec.VerifierAgentRef,
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:       w.Spec.Repo,
				Issue:      issueNum,
				Branch:     integBranch,
				BaseBranch: baseBranch,
			},
			DependsOn: []string{"reconcile"},
		})
		reviewDep = "verify"
	}
	for i, rev := range w.Spec.ReviewerAgentRefs {
		steps = append(steps, meithealv1alpha1.PipelineStep{
			Name:     fmt.Sprintf("review-%d", i),
			Kind:     meithealv1alpha1.AgenticTaskKindReview,
			AgentRef: rev,
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:            w.Spec.Repo,
				Issue:           issueNum,
				Branch:          integBranch,
				BaseBranch:      baseBranch,
				OpenPullRequest: openPR,
			},
			DependsOn: []string{reviewDep},
		})
	}
	return steps
}

func resolveIntegrateAgent(w *meithealv1alpha1.Workload) corev1.LocalObjectReference {
	if w.Spec.IntegrateAgentRef != nil && w.Spec.IntegrateAgentRef.Name != "" {
		return *w.Spec.IntegrateAgentRef
	}
	if w.Spec.VerifierAgentRef != nil && w.Spec.VerifierAgentRef.Name != "" {
		return *w.Spec.VerifierAgentRef
	}
	return *w.Spec.CoderAgentRef
}

func resolveReconcileAgent(w *meithealv1alpha1.Workload) corev1.LocalObjectReference {
	if w.Spec.ReconcileAgentRef != nil && w.Spec.ReconcileAgentRef.Name != "" {
		return *w.Spec.ReconcileAgentRef
	}
	if len(w.Spec.ReviewerAgentRefs) > 0 && w.Spec.ReviewerAgentRefs[0].Name != "" {
		return w.Spec.ReviewerAgentRefs[0]
	}
	return *w.Spec.CoderAgentRef
}

func renderSliceCoderPrefix(plan *meithealv1alpha1.SlicePlanSpec, s meithealv1alpha1.PlannedSlice) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Slice %q — edit ONLY these files:\n", s.Name)
	for _, f := range s.Files {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	if s.MirrorFile != "" {
		fmt.Fprintf(&b, "\nMirror structure and tests from: %s\n", s.MirrorFile)
	}
	if s.RequiredTest != "" {
		fmt.Fprintf(&b, "\nRequired failing-without-fix test: %s\n", s.RequiredTest)
	}
	fmt.Fprintf(&b, "\nContract (all decisions are already made; do not re-litigate):\n%s\n", strings.TrimSpace(plan.Contract))
	fmt.Fprintf(&b, "\nTask:\n%s", strings.TrimSpace(s.Task))
	return b.String()
}

func singleIssue(w *meithealv1alpha1.Workload) int32 {
	if len(w.Spec.Issues) == 1 {
		return w.Spec.Issues[0]
	}
	return 0
}

func (r *WorkloadReconciler) countPendingDecisions(ctx context.Context, w *meithealv1alpha1.Workload) (int32, error) {
	var list meithealv1alpha1.DecisionList
	if err := r.List(ctx, &list,
		client.InNamespace(w.Namespace),
		client.MatchingLabels{labelWorkload: w.Name},
	); err != nil {
		return 0, err
	}
	var count int32
	for i := range list.Items {
		d := &list.Items[i]
		if d.Spec.Resolution == nil &&
			d.Status.Phase != meithealv1alpha1.DecisionPhaseApplied &&
			d.Status.Phase != meithealv1alpha1.DecisionPhaseExpired &&
			d.Status.Phase != meithealv1alpha1.DecisionPhaseDismissed {
			count++
		}
	}
	return count, nil
}

func extractPullRequestURL(children []meithealv1alpha1.AgenticTask) string {
	for i := len(children) - 1; i >= 0; i-- {
		env := decodeTaskResultEnvelope(&children[i])
		if u, ok := env.Extra[extraKeyPullRequestURL].(string); ok && strings.TrimSpace(u) != "" {
			return strings.TrimSpace(u)
		}
		if u, ok := env.Extra[extraKeyPRURL].(string); ok && strings.TrimSpace(u) != "" {
			return strings.TrimSpace(u)
		}
	}
	return ""
}
