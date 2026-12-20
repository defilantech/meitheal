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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

const (
	initiativeLabelKey       = "meitheal.dev/initiative"
	initiativeBoardLabelKey  = "meitheal.dev/board"
	initiativeStoryLabelKey  = "meitheal.dev/story"
	conditionInitiativeReady = "Ready"
)

// PMQuestionOption is one selectable answer option proposed by a PM Agent for
// an open product question.
type PMQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

// PMOpenQuestion is one structured open product question with concrete options
// and a PM recommendation for the founder Decision drawer.
type PMOpenQuestion struct {
	ID             string             `json:"id"`
	Question       string             `json:"question"`
	Rationale      string             `json:"rationale,omitempty"`
	Recommendation string             `json:"recommendation,omitempty"`
	Options        []PMQuestionOption `json:"options,omitempty"`
}

// PMDiscoveryResult is the structured JSON emitted in AgenticTask.status.result
// by a Product Manager Agent upon completing Initiative discovery and slicing.
type PMDiscoveryResult struct {
	PRD                 *meithealv1alpha1.InitiativePRD    `json:"prd,omitempty"`
	OpenQuestions       []string                           `json:"openQuestions,omitempty"`
	StructuredQuestions []PMOpenQuestion                   `json:"structuredQuestions,omitempty"`
	Stories             []meithealv1alpha1.InitiativeStory `json:"stories,omitempty"`
	Summary             string                             `json:"summary,omitempty"`
}

// InitiativeReconciler drives product-level Initiatives through PM research,
// human PRD/product Decision gates, conflict-aware story Workload dispatch,
// and optional behavioral QA validation.
type InitiativeReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=meitheal.dev,resources=initiatives,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=meitheal.dev,resources=initiatives/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=meitheal.dev,resources=initiatives/finalizers,verbs=update

// Reconcile advances one Initiative through its state machine.
func (r *InitiativeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var initObj meithealv1alpha1.Initiative
	if err := r.Get(ctx, req.NamespacedName, &initObj); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if initObj.Spec.Paused {
		if initObj.Status.Phase != meithealv1alpha1.InitiativePhasePaused {
			initObj.Status.Phase = meithealv1alpha1.InitiativePhasePaused
			initObj.Status.ObservedGeneration = initObj.Generation
			setInitiativeCondition(&initObj, metav1.ConditionFalse, "Paused", "Initiative is paused by operator.")
			return ctrl.Result{}, r.Status().Update(ctx, &initObj)
		}
		return ctrl.Result{}, nil
	}

	switch initObj.Status.Phase {
	case meithealv1alpha1.InitiativePhaseCompleted, meithealv1alpha1.InitiativePhaseFailed:
		return ctrl.Result{}, nil
	}

	var board meithealv1alpha1.RepositoryBoard
	boardKey := types.NamespacedName{Namespace: initObj.Namespace, Name: initObj.Spec.BoardRef.Name}
	if err := r.Get(ctx, boardKey, &board); err != nil {
		if apierrors.IsNotFound(err) {
			initObj.Status.Phase = meithealv1alpha1.InitiativePhasePending
			initObj.Status.ObservedGeneration = initObj.Generation
			setInitiativeCondition(&initObj, metav1.ConditionFalse, "BoardNotFound",
				fmt.Sprintf("RepositoryBoard %q not found in namespace %q", boardKey.Name, boardKey.Namespace))
			if uerr := r.Status().Update(ctx, &initObj); uerr != nil {
				return ctrl.Result{}, uerr
			}
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		return ctrl.Result{}, err
	}

	initObj.Status.Repo = board.Spec.Repo
	initObj.Status.ObservedGeneration = initObj.Generation

	// Resume from Paused into the appropriate active phase.
	if initObj.Status.Phase == "" || initObj.Status.Phase == meithealv1alpha1.InitiativePhasePaused {
		switch {
		case len(initObj.Status.PendingDecisions) > 0:
			initObj.Status.Phase = meithealv1alpha1.InitiativePhaseAwaitingDecisions
		case len(initObj.Status.Stories) > 0:
			initObj.Status.Phase = meithealv1alpha1.InitiativePhaseExecuting
		default:
			initObj.Status.Phase = meithealv1alpha1.InitiativePhasePending
		}
	}

	switch initObj.Status.Phase {
	case meithealv1alpha1.InitiativePhasePending,
		meithealv1alpha1.InitiativePhaseResearching,
		meithealv1alpha1.InitiativePhaseDraftingPRD,
		meithealv1alpha1.InitiativePhaseSlicingStories:
		return r.reconcileDiscovery(ctx, &initObj, &board)
	case meithealv1alpha1.InitiativePhaseAwaitingDecisions:
		return r.reconcileAwaitingDecisions(ctx, &initObj)
	case meithealv1alpha1.InitiativePhaseExecuting:
		return r.reconcileExecuting(ctx, &initObj, &board)
	case meithealv1alpha1.InitiativePhaseQAValidating:
		return r.reconcileQA(ctx, &initObj, &board)
	case meithealv1alpha1.InitiativePhaseReadyForRelease:
		log.V(1).Info("Initiative is ReadyForRelease", "initiative", initObj.Name)
		return ctrl.Result{}, nil
	default:
		return ctrl.Result{}, nil
	}
}

func (r *InitiativeReconciler) reconcileDiscovery(
	ctx context.Context, initObj *meithealv1alpha1.Initiative, board *meithealv1alpha1.RepositoryBoard,
) (ctrl.Result, error) {
	pmRef := resolvePMAgentRef(initObj, board)
	if pmRef == nil || strings.TrimSpace(pmRef.Name) == "" {
		initObj.Status.Phase = meithealv1alpha1.InitiativePhasePending
		setInitiativeCondition(initObj, metav1.ConditionFalse, "NoPMAgent",
			"No PM or planner Agent configured on Initiative or RepositoryBoard defaults.")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.Status().Update(ctx, initObj)
	}

	taskName := initObj.Status.ActiveTaskRef
	if taskName == "" {
		taskName = fmt.Sprintf("%s-pm-discovery", initObj.Name)
	}

	var task meithealv1alpha1.AgenticTask
	err := r.Get(ctx, types.NamespacedName{Namespace: initObj.Namespace, Name: taskName}, &task)
	if apierrors.IsNotFound(err) {
		task = r.buildPMDiscoveryTask(initObj, board, pmRef, taskName)
		if err := controllerutil.SetControllerReference(initObj, &task, r.Scheme); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Create(ctx, &task); err != nil {
			return ctrl.Result{}, err
		}
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseResearching
		initObj.Status.ActiveTaskRef = task.Name
		setInitiativeCondition(initObj, metav1.ConditionTrue, "Researching",
			fmt.Sprintf("Dispatched PM discovery task %q to agent %q.", task.Name, pmRef.Name))
		return ctrl.Result{}, r.Status().Update(ctx, initObj)
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	switch task.Status.Phase {
	case meithealv1alpha1.AgenticTaskPhaseFailed:
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseFailed
		initObj.Status.ActiveTaskRef = ""
		setInitiativeCondition(initObj, metav1.ConditionFalse, "DiscoveryFailed",
			fmt.Sprintf("PM discovery task %q failed: %s", task.Name, task.Status.FailureReason))
		return ctrl.Result{}, r.Status().Update(ctx, initObj)

	case meithealv1alpha1.AgenticTaskPhaseSucceeded:
		res, parseErr := parsePMDiscoveryResult(task.Status.Result)
		if parseErr != nil {
			initObj.Status.Phase = meithealv1alpha1.InitiativePhaseFailed
			initObj.Status.ActiveTaskRef = ""
			setInitiativeCondition(initObj, metav1.ConditionFalse, "InvalidDiscoveryResult", parseErr.Error())
			return ctrl.Result{}, r.Status().Update(ctx, initObj)
		}

		initObj.Status.PRD = res.PRD
		stories := make([]meithealv1alpha1.InitiativeStory, 0, len(res.Stories))
		for _, s := range res.Stories {
			if s.Phase == "" {
				s.Phase = meithealv1alpha1.InitiativeStoryPhasePending
			}
			stories = append(stories, s)
		}
		initObj.Status.Stories = stories
		initObj.Status.ActiveTaskRef = ""

		if !initObj.Spec.EffectiveRequirePRDApproval() {
			// Full-autonomy mode: auto-lock PM's recommended choices for any
			// optional open questions so the Initiative never stalls overnight
			// waiting for a human when requirePRDApproval is explicitly false.
			if len(res.StructuredQuestions) > 0 {
				if initObj.Status.PRD == nil {
					initObj.Status.PRD = &meithealv1alpha1.InitiativePRD{}
				}
				for _, q := range res.StructuredQuestions {
					var chosen string
					for _, opt := range q.Options {
						if opt.Recommended {
							chosen = opt.Label
							break
						}
					}
					if chosen == "" && len(q.Options) > 0 {
						chosen = q.Options[0].Label
					}
					if chosen != "" {
						initObj.Status.PRD.DecisionsLocked = append(
							initObj.Status.PRD.DecisionsLocked,
							fmt.Sprintf("Auto-accepted PM recommendation (%s): %s", q.ID, chosen),
						)
					}
				}
			}
			initObj.Status.Phase = meithealv1alpha1.InitiativePhaseExecuting
			setInitiativeCondition(initObj, metav1.ConditionTrue, "Executing",
				fmt.Sprintf("PRD auto-approved (autonomous mode); executing %d stories.", len(stories)))
			return ctrl.Result{}, r.Status().Update(ctx, initObj)
		}

		if len(res.OpenQuestions) > 0 || initObj.Spec.EffectiveRequirePRDApproval() {
			dec, derr := r.ensurePRDDecision(ctx, initObj, res)
			if derr != nil {
				return ctrl.Result{}, derr
			}
			initObj.Status.Phase = meithealv1alpha1.InitiativePhaseAwaitingDecisions
			initObj.Status.PendingDecisions = []string{dec.Name}
			setInitiativeCondition(initObj, metav1.ConditionFalse, "AwaitingFounderDecision",
				fmt.Sprintf("Parked Decision %q for human review before executing stories.", dec.Name))
			return ctrl.Result{}, r.Status().Update(ctx, initObj)
		}

		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseExecuting
		setInitiativeCondition(initObj, metav1.ConditionTrue, "Executing",
			fmt.Sprintf("PRD auto-approved; executing %d stories.", len(stories)))
		return ctrl.Result{}, r.Status().Update(ctx, initObj)

	default:
		if initObj.Status.Phase != meithealv1alpha1.InitiativePhaseResearching || initObj.Status.ActiveTaskRef != task.Name {
			initObj.Status.Phase = meithealv1alpha1.InitiativePhaseResearching
			initObj.Status.ActiveTaskRef = task.Name
			return ctrl.Result{}, r.Status().Update(ctx, initObj)
		}
		return ctrl.Result{}, nil
	}
}

func (r *InitiativeReconciler) reconcileAwaitingDecisions(
	ctx context.Context, initObj *meithealv1alpha1.Initiative,
) (ctrl.Result, error) {
	var list meithealv1alpha1.DecisionList
	if err := r.List(ctx, &list,
		client.InNamespace(initObj.Namespace),
		client.MatchingLabels{initiativeLabelKey: initObj.Name},
	); err != nil {
		return ctrl.Result{}, err
	}

	var pending []string
	var answered *meithealv1alpha1.Decision
	for i := range list.Items {
		d := &list.Items[i]
		switch d.Status.Phase {
		case "", meithealv1alpha1.DecisionPhasePending:
			if d.Spec.Resolution != nil {
				answered = d
			} else {
				pending = append(pending, d.Name)
			}
		case meithealv1alpha1.DecisionPhaseAnswered:
			answered = d
		}
	}

	if len(pending) > 0 && answered == nil {
		initObj.Status.PendingDecisions = pending
		return ctrl.Result{}, r.Status().Update(ctx, initObj)
	}
	if answered == nil {
		// No pending or newly answered Decisions remain; proceed to Executing.
		initObj.Status.PendingDecisions = nil
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseExecuting
		setInitiativeCondition(initObj, metav1.ConditionTrue, "Executing", "All Decisions resolved.")
		return ctrl.Result{}, r.Status().Update(ctx, initObj)
	}

	ans := strings.TrimSpace(answered.Spec.Resolution.Answer)
	lower := strings.ToLower(ans)

	// Mark Decision Applied (or Dismissed) before transitioning Initiative.
	now := metav1.Now()
	if lower == "dismiss" {
		answered.Status.Phase = meithealv1alpha1.DecisionPhaseDismissed
	} else {
		answered.Status.Phase = meithealv1alpha1.DecisionPhaseApplied
	}
	answered.Status.AppliedAt = &now
	if err := r.Status().Update(ctx, answered); err != nil {
		return ctrl.Result{}, err
	}

	initObj.Status.PendingDecisions = nil
	switch {
	case lower == "dismiss":
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseFailed
		setInitiativeCondition(initObj, metav1.ConditionFalse, "Dismissed",
			fmt.Sprintf("Initiative dismissed via Decision %q.", answered.Name))
	case lower == "revise":
		initObj.Status.PRD = nil
		initObj.Status.Stories = nil
		initObj.Status.ActiveTaskRef = fmt.Sprintf("%s-pm-discovery-r%d", initObj.Name, len(list.Items)+1)
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseResearching
		setInitiativeCondition(initObj, metav1.ConditionTrue, "RevisingPRD",
			"Re-running PM discovery with human revision feedback.")
	case answered.Spec.Kind == meithealv1alpha1.DecisionKindQAWaiver && lower == "waive":
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseReadyForRelease
		setInitiativeCondition(initObj, metav1.ConditionTrue, "QAWaived",
			fmt.Sprintf("QA finding waived via Decision %q.", answered.Name))
	case answered.Spec.Kind == meithealv1alpha1.DecisionKindQAWaiver && lower == "retry":
		initObj.Status.ActiveTaskRef = fmt.Sprintf("%s-qa-r%d", initObj.Name, len(list.Items)+1)
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseQAValidating
		setInitiativeCondition(initObj, metav1.ConditionTrue, "RetryingQA", "Re-running QA validation.")
	default:
		// "approve", "decide", or "decide: <text>" (plus any human Note from UI)
		if strings.HasPrefix(lower, "decide:") {
			decisionText := strings.TrimSpace(ans[len("decide:"):])
			if decisionText != "" {
				if initObj.Status.PRD == nil {
					initObj.Status.PRD = &meithealv1alpha1.InitiativePRD{}
				}
				initObj.Status.PRD.DecisionsLocked = append(initObj.Status.PRD.DecisionsLocked, decisionText)
			}
		}
		if note := strings.TrimSpace(answered.Spec.Resolution.Note); note != "" {
			if initObj.Status.PRD == nil {
				initObj.Status.PRD = &meithealv1alpha1.InitiativePRD{}
			}
			initObj.Status.PRD.DecisionsLocked = append(initObj.Status.PRD.DecisionsLocked, "Founder decision: "+note)
		}
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseExecuting
		setInitiativeCondition(initObj, metav1.ConditionTrue, "Executing",
			fmt.Sprintf("Decision %q approved; dispatching stories.", answered.Name))
	}

	return ctrl.Result{}, r.Status().Update(ctx, initObj)
}

func (r *InitiativeReconciler) reconcileExecuting(
	ctx context.Context, initObj *meithealv1alpha1.Initiative, board *meithealv1alpha1.RepositoryBoard,
) (ctrl.Result, error) {
	if len(initObj.Status.Stories) == 0 {
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseReadyForRelease
		setInitiativeCondition(initObj, metav1.ConditionTrue, "NoStories", "Initiative has no stories to execute.")
		return ctrl.Result{}, r.Status().Update(ctx, initObj)
	}

	// 1. Sync current status of all existing story Workloads.
	storyByID := make(map[string]*meithealv1alpha1.InitiativeStory, len(initObj.Status.Stories))
	for i := range initObj.Status.Stories {
		st := &initObj.Status.Stories[i]
		storyByID[st.ID] = st
		if st.WorkloadRef == "" {
			continue
		}
		var wl meithealv1alpha1.Workload
		err := r.Get(ctx, types.NamespacedName{Namespace: initObj.Namespace, Name: st.WorkloadRef}, &wl)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return ctrl.Result{}, err
		}
		if wl.Status.PullRequestURL != "" {
			st.PullRequestURL = wl.Status.PullRequestURL
		}
		switch wl.Status.Phase {
		case meithealv1alpha1.WorkloadPhaseCompleted:
			st.Phase = meithealv1alpha1.InitiativeStoryPhaseSucceeded
		case meithealv1alpha1.WorkloadPhaseFailed:
			st.Phase = meithealv1alpha1.InitiativeStoryPhaseFailed
		default:
			st.Phase = meithealv1alpha1.InitiativeStoryPhaseRunning
		}
	}

	// 2. Gather running count and active ownedPaths for disjoint path locking.
	var runningCount int32
	var activePaths []string
	allSucceeded := true
	anyFailed := false
	for i := range initObj.Status.Stories {
		st := &initObj.Status.Stories[i]
		switch st.Phase {
		case meithealv1alpha1.InitiativeStoryPhaseRunning:
			runningCount++
			activePaths = append(activePaths, st.OwnedPaths...)
			allSucceeded = false
		case meithealv1alpha1.InitiativeStoryPhaseSucceeded:
			// done
		case meithealv1alpha1.InitiativeStoryPhaseFailed:
			anyFailed = true
			allSucceeded = false
		default:
			allSucceeded = false
		}
	}

	if allSucceeded {
		if qaRef := resolveQAAgentRef(initObj, board); qaRef != nil && qaRef.Name != "" {
			initObj.Status.Phase = meithealv1alpha1.InitiativePhaseQAValidating
			initObj.Status.ActiveTaskRef = fmt.Sprintf("%s-qa", initObj.Name)
			setInitiativeCondition(initObj, metav1.ConditionTrue, "QAValidating",
				fmt.Sprintf("All %d stories succeeded; starting QA validation.", len(initObj.Status.Stories)))
		} else {
			initObj.Status.Phase = meithealv1alpha1.InitiativePhaseReadyForRelease
			setInitiativeCondition(initObj, metav1.ConditionTrue, "ReadyForRelease",
				fmt.Sprintf("All %d stories succeeded.", len(initObj.Status.Stories)))
		}
		return ctrl.Result{}, r.Status().Update(ctx, initObj)
	}

	// 3. Dispatch eligible Pending/Blocked stories respecting dependsOn,
	// maxConcurrentWorkloads, and disjoint ownedPaths.
	maxConcurrent := initObj.Spec.EffectiveMaxConcurrentWorkloads(board.Spec.Defaults.MaxConcurrentWorkloads)
	for i := range initObj.Status.Stories {
		st := &initObj.Status.Stories[i]
		if st.Phase != "" && st.Phase != meithealv1alpha1.InitiativeStoryPhasePending && st.Phase != meithealv1alpha1.InitiativeStoryPhaseBlocked {
			continue
		}

		depsReady, depFailed := checkStoryDependencies(st, storyByID)
		if depFailed {
			st.Phase = meithealv1alpha1.InitiativeStoryPhaseBlocked
			continue
		}
		if !depsReady {
			st.Phase = meithealv1alpha1.InitiativeStoryPhasePending
			continue
		}
		if runningCount >= maxConcurrent {
			st.Phase = meithealv1alpha1.InitiativeStoryPhasePending
			continue
		}
		if meithealv1alpha1.StoryPathsOverlap(st.OwnedPaths, activePaths) {
			st.Phase = meithealv1alpha1.InitiativeStoryPhaseBlocked
			continue
		}

		wlName := fmt.Sprintf("%s-%s", initObj.Name, st.ID)
		wl := r.buildStoryWorkload(initObj, board, st, wlName)
		if err := controllerutil.SetControllerReference(initObj, &wl, r.Scheme); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Create(ctx, &wl); err != nil && !apierrors.IsAlreadyExists(err) {
			return ctrl.Result{}, err
		}
		st.WorkloadRef = wl.Name
		st.Phase = meithealv1alpha1.InitiativeStoryPhaseRunning
		runningCount++
		activePaths = append(activePaths, st.OwnedPaths...)
	}

	if anyFailed && runningCount == 0 {
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseFailed
		setInitiativeCondition(initObj, metav1.ConditionFalse, "StoryFailed",
			"One or more Initiative stories failed and no stories remain running.")
	} else {
		setInitiativeCondition(initObj, metav1.ConditionTrue, "Executing",
			fmt.Sprintf("%d story Workload(s) running.", runningCount))
	}

	return ctrl.Result{}, r.Status().Update(ctx, initObj)
}

func (r *InitiativeReconciler) reconcileQA(
	ctx context.Context, initObj *meithealv1alpha1.Initiative, board *meithealv1alpha1.RepositoryBoard,
) (ctrl.Result, error) {
	qaRef := resolveQAAgentRef(initObj, board)
	if qaRef == nil || qaRef.Name == "" {
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseReadyForRelease
		setInitiativeCondition(initObj, metav1.ConditionTrue, "ReadyForRelease", "No QA agent configured; skipping QA.")
		return ctrl.Result{}, r.Status().Update(ctx, initObj)
	}

	taskName := initObj.Status.ActiveTaskRef
	if taskName == "" {
		taskName = fmt.Sprintf("%s-qa", initObj.Name)
	}

	var task meithealv1alpha1.AgenticTask
	err := r.Get(ctx, types.NamespacedName{Namespace: initObj.Namespace, Name: taskName}, &task)
	if apierrors.IsNotFound(err) {
		task = r.buildQATask(initObj, board, qaRef, taskName)
		if err := controllerutil.SetControllerReference(initObj, &task, r.Scheme); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Create(ctx, &task); err != nil {
			return ctrl.Result{}, err
		}
		initObj.Status.ActiveTaskRef = task.Name
		return ctrl.Result{}, r.Status().Update(ctx, initObj)
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	switch task.Status.Phase {
	case meithealv1alpha1.AgenticTaskPhaseSucceeded:
		initObj.Status.ActiveTaskRef = ""
		if task.Status.Verdict == meithealv1alpha1.AgenticTaskVerdictNoGo {
			dec, derr := r.ensureQAWaiverDecision(ctx, initObj, &task)
			if derr != nil {
				return ctrl.Result{}, derr
			}
			initObj.Status.Phase = meithealv1alpha1.InitiativePhaseAwaitingDecisions
			initObj.Status.PendingDecisions = []string{dec.Name}
			setInitiativeCondition(initObj, metav1.ConditionFalse, "QAFailed",
				fmt.Sprintf("QA returned NO-GO; parked Decision %q.", dec.Name))
			return ctrl.Result{}, r.Status().Update(ctx, initObj)
		}
		if initObj.Status.PRD != nil {
			for i := range initObj.Status.PRD.AcceptanceCriteria {
				initObj.Status.PRD.AcceptanceCriteria[i].VerifiedByQA = true
			}
		}
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseReadyForRelease
		setInitiativeCondition(initObj, metav1.ConditionTrue, "QAVerified",
			fmt.Sprintf("QA task %q passed; Initiative is ReadyForRelease.", task.Name))
		return ctrl.Result{}, r.Status().Update(ctx, initObj)

	case meithealv1alpha1.AgenticTaskPhaseFailed:
		initObj.Status.ActiveTaskRef = ""
		dec, derr := r.ensureQAWaiverDecision(ctx, initObj, &task)
		if derr != nil {
			return ctrl.Result{}, derr
		}
		initObj.Status.Phase = meithealv1alpha1.InitiativePhaseAwaitingDecisions
		initObj.Status.PendingDecisions = []string{dec.Name}
		setInitiativeCondition(initObj, metav1.ConditionFalse, "QAError",
			fmt.Sprintf("QA task %q failed; parked Decision %q.", task.Name, dec.Name))
		return ctrl.Result{}, r.Status().Update(ctx, initObj)
	}
	return ctrl.Result{}, nil
}

func (r *InitiativeReconciler) buildPMDiscoveryTask(
	initObj *meithealv1alpha1.Initiative,
	board *meithealv1alpha1.RepositoryBoard,
	pmRef *corev1.LocalObjectReference,
	taskName string,
) meithealv1alpha1.AgenticTask {
	var b strings.Builder
	fmt.Fprintf(&b, "Initiative: %s\nRepository: %s\n\nGoal:\n%s\n", initObj.Spec.Title, board.Spec.Repo, initObj.Spec.Goal)
	if len(initObj.Spec.Constraints) > 0 {
		b.WriteString("\nConstraints:\n")
		for _, c := range initObj.Spec.Constraints {
			fmt.Fprintf(&b, "- %s\n", c)
		}
	}
	b.WriteString("\nReturn structured JSON in submit_result containing:\n")
	b.WriteString(`{"prd":{"summary":"...","nonGoals":[...],"decisionsLocked":[...],"acceptanceCriteria":[{"id":"AC-1","description":"..."}]},"openQuestions":[{"id":"OQ-1","question":"...","rationale":"Why the recommended option fits best","options":[{"label":"...","description":"...","recommended":true},{"label":"...","description":"..."}]}],"stories":[{"id":"story-1","title":"...","intent":"...","dependsOn":[],"ownedPaths":["path/"]}]}`)
	b.WriteString("\nFor every openQuestion, always include 2-3 concrete options with exactly one marked \"recommended\": true and a brief \"rationale\".")
	if !initObj.Spec.EffectiveRequirePRDApproval() {
		b.WriteString("\nAUTONOMOUS MODE: This Initiative runs unattended. Pre-make every product and design decision using the safest idiomatic repo convention, record them in decisionsLocked, and keep openQuestions empty unless strictly necessary. Scope each story tightly to 1-3 files with clean disjoint ownedPaths and concrete unit tests.")
	}

	return meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      taskName,
			Namespace: initObj.Namespace,
			Labels: map[string]string{
				initiativeLabelKey:      initObj.Name,
				initiativeBoardLabelKey: board.Name,
			},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind:     meithealv1alpha1.AgenticTaskKindFreeform,
			AgentRef: pmRef.DeepCopy(),
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:       board.Spec.Repo,
				BaseBranch: board.Spec.EffectiveDefaultBranch(),
				Prompt:     b.String(),
			},
		},
	}
}

func (r *InitiativeReconciler) buildStoryWorkload(
	initObj *meithealv1alpha1.Initiative,
	board *meithealv1alpha1.RepositoryBoard,
	story *meithealv1alpha1.InitiativeStory,
	wlName string,
) meithealv1alpha1.Workload {
	intent := strings.TrimSpace(story.Intent)
	if intent == "" {
		intent = story.Title
	}
	var b strings.Builder
	b.WriteString(intent)
	if len(story.OwnedPaths) > 0 {
		b.WriteString("\n\nSTRICT STORY SCOPE:\n")
		b.WriteString("- Implement ONLY this story (")
		b.WriteString(story.ID)
		b.WriteString("). Edit ONLY files under these owned paths:\n")
		for _, p := range story.OwnedPaths {
			fmt.Fprintf(&b, "  - %s\n", p)
		}
		b.WriteString("- Do NOT implement tests, docs, CI, or scripts that belong to other stories in the PRD.\n")
	}
	if initObj.Status.PRD != nil && len(initObj.Status.PRD.DecisionsLocked) > 0 {
		b.WriteString("\nBackground Product & Founder Decisions (apply ONLY where relevant to this story's owned paths):\n")
		for _, d := range initObj.Status.PRD.DecisionsLocked {
			fmt.Fprintf(&b, "- %s\n", d)
		}
	}
	intent = b.String()
	requirePlan := initObj.Spec.EffectiveRequirePlanApproval()
	allowCloud := board.Spec.Defaults.CloudPlannersAllowed()
	wl := meithealv1alpha1.Workload{
		ObjectMeta: metav1.ObjectMeta{
			Name:      wlName,
			Namespace: initObj.Namespace,
			Labels: map[string]string{
				initiativeLabelKey:      initObj.Name,
				initiativeBoardLabelKey: board.Name,
				initiativeStoryLabelKey: story.ID,
			},
		},
		Spec: meithealv1alpha1.WorkloadSpec{
			Intent:                     intent,
			Repo:                       board.Spec.Repo,
			BaseBranch:                 board.Spec.EffectiveDefaultBranch(),
			BoardRef:                   &corev1.LocalObjectReference{Name: board.Name},
			InitiativeRef:              &corev1.LocalObjectReference{Name: initObj.Name},
			PlannerAgentRef:            board.Spec.Defaults.PlannerAgentRef.DeepCopy(),
			EscalationPlannerAgentRef:  board.Spec.Defaults.EscalationPlannerAgentRef.DeepCopy(),
			AllowCloudPlanners:         &allowCloud,
			RequirePlanApproval:        &requirePlan,
			CoderAgentRef:              board.Spec.Defaults.CoderAgentRef.DeepCopy(),
			RevisionCoderAgentRef:      board.Spec.Defaults.RevisionCoderAgentRef.DeepCopy(),
			EscalationCoderAgentRef:    board.Spec.Defaults.EscalationCoderAgentRef.DeepCopy(),
			VerifierAgentRef:           board.Spec.Defaults.VerifierAgentRef.DeepCopy(),
			IntegrateAgentRef:          board.Spec.Defaults.IntegrateAgentRef.DeepCopy(),
			ReconcileAgentRef:          board.Spec.Defaults.ReconcileAgentRef.DeepCopy(),
			QAAgentRef:                 resolveQAAgentRef(initObj, board),
			GateProfile:                board.Spec.GateProfile.DeepCopy(),
			ScanGate:                   board.Spec.ScanGate.DeepCopy(),
			Workspace:                  board.Spec.Workspace.DeepCopy(),
			Runtime:                    board.Spec.Defaults.Runtime,
			WaitForCI:                  board.Spec.Defaults.WaitForCI,
			MaxCIIterations:            board.Spec.Defaults.MaxCIIterations,
			CIRegistrationGraceSeconds: board.Spec.Defaults.CIRegistrationGraceSeconds,
			MaxReviewIterations:        board.Spec.Defaults.MaxReviewIterations,
			OpenPullRequest:            board.Spec.Defaults.OpenPullRequest,
			VerdictPolicy:              board.Spec.Defaults.VerdictPolicy.DeepCopy(),
		},
	}
	if len(board.Spec.Defaults.ReviewerAgentRefs) > 0 {
		wl.Spec.ReviewerAgentRefs = append([]corev1.LocalObjectReference(nil), board.Spec.Defaults.ReviewerAgentRefs...)
	}
	if len(board.Spec.Defaults.EscalationReviewerAgentRefs) > 0 {
		wl.Spec.EscalationReviewerAgentRefs = append([]corev1.LocalObjectReference(nil), board.Spec.Defaults.EscalationReviewerAgentRefs...)
	}
	if story.IssueNumber > 0 {
		wl.Spec.Issues = []int32{story.IssueNumber}
	}
	return wl
}

func (r *InitiativeReconciler) buildQATask(
	initObj *meithealv1alpha1.Initiative,
	board *meithealv1alpha1.RepositoryBoard,
	qaRef *corev1.LocalObjectReference,
	taskName string,
) meithealv1alpha1.AgenticTask {
	var b strings.Builder
	fmt.Fprintf(&b, "Behavioral QA for Initiative %q (%s)\n\nAcceptance Criteria:\n", initObj.Spec.Title, board.Spec.Repo)
	if initObj.Status.PRD != nil {
		for _, ac := range initObj.Status.PRD.AcceptanceCriteria {
			fmt.Fprintf(&b, "- [%s] %s\n", ac.ID, ac.Description)
		}
	}
	b.WriteString("\nCompleted Story PRs:\n")
	for _, st := range initObj.Status.Stories {
		fmt.Fprintf(&b, "- %s (%s): %s\n", st.ID, st.Title, st.PullRequestURL)
	}
	return meithealv1alpha1.AgenticTask{
		ObjectMeta: metav1.ObjectMeta{
			Name:      taskName,
			Namespace: initObj.Namespace,
			Labels: map[string]string{
				initiativeLabelKey:      initObj.Name,
				initiativeBoardLabelKey: board.Name,
			},
		},
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind:     meithealv1alpha1.AgenticTaskKindFreeform,
			AgentRef: qaRef.DeepCopy(),
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:       board.Spec.Repo,
				BaseBranch: board.Spec.EffectiveDefaultBranch(),
				Prompt:     b.String(),
			},
		},
	}
}

func (r *InitiativeReconciler) ensurePRDDecision(
	ctx context.Context, initObj *meithealv1alpha1.Initiative, res *PMDiscoveryResult,
) (*meithealv1alpha1.Decision, error) {
	decName := fmt.Sprintf("%s-prd-approval", initObj.Name)
	kind := meithealv1alpha1.DecisionKindPRDApproval
	summary := fmt.Sprintf("Approve PRD and %d story slices for Initiative %q", len(res.Stories), initObj.Spec.Title)
	options := []string{"approve", "revise", "dismiss"}
	evidence := map[string]string{
		"initiative": initObj.Name,
		"stories":    fmt.Sprintf("%d", len(res.Stories)),
	}
	if res.PRD != nil && res.PRD.Summary != "" {
		evidence["prdSummary"] = res.PRD.Summary
	}
	if res.PRD != nil && len(res.PRD.DecisionsLocked) > 0 {
		evidence["decisionsLocked"] = strings.Join(res.PRD.DecisionsLocked, "\n")
	}
	if len(res.Stories) > 0 {
		storyLines := make([]string, 0, len(res.Stories))
		for _, s := range res.Stories {
			storyLines = append(storyLines, fmt.Sprintf("%s: %s", s.ID, s.Title))
		}
		evidence["storiesList"] = strings.Join(storyLines, "\n")
	}
	if len(res.OpenQuestions) > 0 || len(res.StructuredQuestions) > 0 {
		qCount := len(res.StructuredQuestions)
		if qCount == 0 {
			qCount = len(res.OpenQuestions)
		}
		kind = meithealv1alpha1.DecisionKindProductDecision
		decName = fmt.Sprintf("%s-product-decision", initObj.Name)
		if qCount == 1 {
			summary = fmt.Sprintf("1 product decision needed for %q", initObj.Spec.Title)
		} else {
			summary = fmt.Sprintf("%d product decisions needed for %q", qCount, initObj.Spec.Title)
		}
		options = []string{"decide", "approve", "revise", "dismiss"}
		if len(res.OpenQuestions) > 0 {
			evidence["openQuestions"] = strings.Join(res.OpenQuestions, "\n")
		}
		if len(res.StructuredQuestions) > 0 {
			if rawQ, err := json.Marshal(res.StructuredQuestions); err == nil {
				evidence["questionsJSON"] = string(rawQ)
			}
		}
	}

	var existing meithealv1alpha1.Decision
	if err := r.Get(ctx, types.NamespacedName{Namespace: initObj.Namespace, Name: decName}, &existing); err == nil {
		return &existing, nil
	} else if !apierrors.IsNotFound(err) {
		return nil, err
	}

	dec := meithealv1alpha1.Decision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      decName,
			Namespace: initObj.Namespace,
			Labels: map[string]string{
				initiativeLabelKey:      initObj.Name,
				initiativeBoardLabelKey: initObj.Spec.BoardRef.Name,
			},
		},
		Spec: meithealv1alpha1.DecisionSpec{
			InitiativeRef: &corev1.LocalObjectReference{Name: initObj.Name},
			Repo:          initObj.Status.Repo,
			Stage:         "prd",
			Kind:          kind,
			Summary:       summary,
			Evidence:      evidence,
			Options:       options,
		},
	}
	if err := controllerutil.SetControllerReference(initObj, &dec, r.Scheme); err != nil {
		return nil, err
	}
	if err := r.Create(ctx, &dec); err != nil {
		return nil, err
	}
	return &dec, nil
}

func (r *InitiativeReconciler) ensureQAWaiverDecision(
	ctx context.Context, initObj *meithealv1alpha1.Initiative, qaTask *meithealv1alpha1.AgenticTask,
) (*meithealv1alpha1.Decision, error) {
	decName := fmt.Sprintf("%s-qa-waiver", initObj.Name)
	var existing meithealv1alpha1.Decision
	if err := r.Get(ctx, types.NamespacedName{Namespace: initObj.Namespace, Name: decName}, &existing); err == nil {
		return &existing, nil
	} else if !apierrors.IsNotFound(err) {
		return nil, err
	}
	summary := fmt.Sprintf("QA validation failed on Initiative %q (task %s)", initObj.Spec.Title, qaTask.Name)
	evidence := map[string]string{
		"task":    qaTask.Name,
		"verdict": string(qaTask.Status.Verdict),
	}
	if qaTask.Status.Result != nil && len(qaTask.Status.Result.Raw) > 0 {
		var qaRes struct {
			Summary string `json:"summary"`
			Extra   struct {
				ModelExtra map[string]any `json:"modelExtra"`
			} `json:"extra"`
		}
		if err := json.Unmarshal(qaTask.Status.Result.Raw, &qaRes); err == nil {
			if s := strings.TrimSpace(qaRes.Summary); s != "" {
				evidence["summary"] = s
				if len(s) > 280 {
					s = strings.TrimSpace(s[:280]) + "..."
				}
				summary = fmt.Sprintf("QA validation failed on Initiative %q: %s", initObj.Spec.Title, s)
			}
			if ask, ok := qaRes.Extra.ModelExtra["issueAsk"].(string); ok && strings.TrimSpace(ask) != "" {
				evidence["issueAsk"] = strings.TrimSpace(ask)
			}
		}
	}
	dec := meithealv1alpha1.Decision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      decName,
			Namespace: initObj.Namespace,
			Labels: map[string]string{
				initiativeLabelKey:      initObj.Name,
				initiativeBoardLabelKey: initObj.Spec.BoardRef.Name,
			},
		},
		Spec: meithealv1alpha1.DecisionSpec{
			InitiativeRef: &corev1.LocalObjectReference{Name: initObj.Name},
			TaskRef:       &corev1.LocalObjectReference{Name: qaTask.Name},
			Repo:          initObj.Status.Repo,
			Stage:         "qa",
			Kind:          meithealv1alpha1.DecisionKindQAWaiver,
			Summary:       summary,
			Evidence:      evidence,
			Options:       []string{"retry", "waive", "dismiss"},
		},
	}
	if err := controllerutil.SetControllerReference(initObj, &dec, r.Scheme); err != nil {
		return nil, err
	}
	if err := r.Create(ctx, &dec); err != nil {
		return nil, err
	}
	return &dec, nil
}

func resolvePMAgentRef(initObj *meithealv1alpha1.Initiative, board *meithealv1alpha1.RepositoryBoard) *corev1.LocalObjectReference {
	if initObj.Spec.Agents.PMAgentRef != nil && initObj.Spec.Agents.PMAgentRef.Name != "" {
		return initObj.Spec.Agents.PMAgentRef.DeepCopy()
	}
	if board.Spec.Defaults.PMAgentRef != nil && board.Spec.Defaults.PMAgentRef.Name != "" {
		return board.Spec.Defaults.PMAgentRef.DeepCopy()
	}
	if board.Spec.Defaults.PlannerAgentRef != nil && board.Spec.Defaults.PlannerAgentRef.Name != "" {
		return board.Spec.Defaults.PlannerAgentRef.DeepCopy()
	}
	return nil
}

func resolveQAAgentRef(initObj *meithealv1alpha1.Initiative, board *meithealv1alpha1.RepositoryBoard) *corev1.LocalObjectReference {
	if initObj.Spec.Agents.QAAgentRef != nil && initObj.Spec.Agents.QAAgentRef.Name != "" {
		return initObj.Spec.Agents.QAAgentRef.DeepCopy()
	}
	if board.Spec.Defaults.QAAgentRef != nil && board.Spec.Defaults.QAAgentRef.Name != "" {
		return board.Spec.Defaults.QAAgentRef.DeepCopy()
	}
	return nil
}

// flexibleStringList unmarshals a JSON array whose items are either plain
// strings or structured objects (e.g. {"id":"OQ-1","question":"..."} or
// {"id":"D-1","decision":"..."}). LLMs regularly emit structured objects for
// openQuestions and decisionsLocked to match acceptanceCriteria; normalizing
// both forms keeps Initiative parsing resilient without losing IDs.
type flexibleStringList []string

func (l *flexibleStringList) UnmarshalJSON(data []byte) error {
	var rawItems []json.RawMessage
	if err := json.Unmarshal(data, &rawItems); err != nil {
		return err
	}
	out := make([]string, 0, len(rawItems))
	for _, item := range rawItems {
		var s string
		if err := json.Unmarshal(item, &s); err == nil {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(item, &obj); err == nil {
			id, _ := obj["id"].(string)
			var text string
			for _, key := range []string{"question", "decision", "description", "text", "summary", "title"} {
				if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
					text = strings.TrimSpace(v)
					break
				}
			}
			switch {
			case id != "" && text != "":
				out = append(out, fmt.Sprintf("%s: %s", strings.TrimSpace(id), text))
			case text != "":
				out = append(out, text)
			case id != "":
				out = append(out, strings.TrimSpace(id))
			}
			continue
		}
		return fmt.Errorf("cannot unmarshal list item %s as string or object", string(item))
	}
	*l = out
	return nil
}

type rawInitiativeAC meithealv1alpha1.AcceptanceCriterion

func (a *rawInitiativeAC) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		a.Description = strings.TrimSpace(s)
		return nil
	}
	var std meithealv1alpha1.AcceptanceCriterion
	if err := json.Unmarshal(data, &std); err != nil {
		return err
	}
	*a = rawInitiativeAC(std)
	return nil
}

type flexibleOpenQuestionList []PMOpenQuestion

func (l *flexibleOpenQuestionList) UnmarshalJSON(data []byte) error {
	var rawItems []json.RawMessage
	if err := json.Unmarshal(data, &rawItems); err != nil {
		return err
	}
	out := make([]PMOpenQuestion, 0, len(rawItems))
	for i, item := range rawItems {
		var s string
		if err := json.Unmarshal(item, &s); err == nil {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, PMOpenQuestion{
					ID:       fmt.Sprintf("OQ-%d", i+1),
					Question: trimmed,
				})
			}
			continue
		}
		var q PMOpenQuestion
		if err := json.Unmarshal(item, &q); err == nil {
			q.ID = strings.TrimSpace(q.ID)
			q.Question = strings.TrimSpace(q.Question)
			if q.Question == "" {
				// Fallback if model used text/description/title instead of question.
				var obj map[string]any
				if json.Unmarshal(item, &obj) == nil {
					for _, key := range []string{"text", "description", "summary", "title"} {
						if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
							q.Question = strings.TrimSpace(v)
							break
						}
					}
				}
			}
			if q.ID == "" {
				q.ID = fmt.Sprintf("OQ-%d", i+1)
			}
			if q.Question != "" {
				out = append(out, q)
			}
			continue
		}
		return fmt.Errorf("cannot unmarshal openQuestion item %s", string(item))
	}
	*l = out
	return nil
}

type rawPMDiscoveryPayload struct {
	PRD *struct {
		Summary            string             `json:"summary"`
		NonGoals           flexibleStringList `json:"nonGoals"`
		DecisionsLocked    flexibleStringList `json:"decisionsLocked"`
		AcceptanceCriteria []rawInitiativeAC  `json:"acceptanceCriteria"`
	} `json:"prd"`
	OpenQuestions flexibleOpenQuestionList           `json:"openQuestions"`
	Stories       []meithealv1alpha1.InitiativeStory `json:"stories"`
}

func (p *rawPMDiscoveryPayload) toPMDiscoveryResult() *PMDiscoveryResult {
	if p == nil {
		return nil
	}
	structured := []PMOpenQuestion(p.OpenQuestions)
	flatQ := make([]string, 0, len(structured))
	for _, q := range structured {
		if q.ID != "" && !strings.HasPrefix(q.Question, q.ID+":") {
			flatQ = append(flatQ, fmt.Sprintf("%s: %s", q.ID, q.Question))
		} else {
			flatQ = append(flatQ, q.Question)
		}
	}
	res := &PMDiscoveryResult{
		OpenQuestions:       flatQ,
		StructuredQuestions: structured,
		Stories:             p.Stories,
	}
	if p.PRD != nil {
		ac := make([]meithealv1alpha1.AcceptanceCriterion, 0, len(p.PRD.AcceptanceCriteria))
		for i, item := range p.PRD.AcceptanceCriteria {
			converted := meithealv1alpha1.AcceptanceCriterion(item)
			if converted.ID == "" {
				converted.ID = fmt.Sprintf("AC-%d", i+1)
			}
			ac = append(ac, converted)
		}
		res.PRD = &meithealv1alpha1.InitiativePRD{
			Summary:            p.PRD.Summary,
			NonGoals:           []string(p.PRD.NonGoals),
			DecisionsLocked:    []string(p.PRD.DecisionsLocked),
			AcceptanceCriteria: ac,
		}
	}
	return res
}

func decodePMDiscoveryPayload(data []byte) (*PMDiscoveryResult, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var raw rawPMDiscoveryPayload
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	return raw.toPMDiscoveryResult(), nil
}

func parsePMDiscoveryResult(raw *runtime.RawExtension) (*PMDiscoveryResult, error) {
	if raw == nil || len(raw.Raw) == 0 {
		return nil, fmt.Errorf("PM discovery task succeeded without status.result payload")
	}
	hasPayload := func(r *PMDiscoveryResult) bool {
		return r != nil && (r.PRD != nil || len(r.Stories) > 0 || len(r.OpenQuestions) > 0)
	}

	if direct, err := decodePMDiscoveryPayload(raw.Raw); err == nil && hasPayload(direct) {
		return direct, nil
	}

	// Unwrap {"extra": {"modelExtra": {...}}} or {"extra": {...}} emitted by
	// meitheal-agent's modelDecidedResult envelope.
	var envelope struct {
		Summary string          `json:"summary"`
		Extra   json.RawMessage `json:"extra"`
	}
	if err := json.Unmarshal(raw.Raw, &envelope); err != nil {
		return nil, fmt.Errorf("decode PM discovery result: %w", err)
	}
	if len(envelope.Extra) > 0 {
		var extraBox struct {
			ModelExtra json.RawMessage `json:"modelExtra"`
		}
		if err := json.Unmarshal(envelope.Extra, &extraBox); err == nil && len(extraBox.ModelExtra) > 0 {
			res, err := decodePMDiscoveryPayload(extraBox.ModelExtra)
			if err != nil {
				return nil, fmt.Errorf("decode PM discovery extra.modelExtra: %w", err)
			}
			if hasPayload(res) {
				return res, nil
			}
		}
		if res, err := decodePMDiscoveryPayload(envelope.Extra); err == nil && hasPayload(res) {
			return res, nil
		}
	}
	// Fallback: model occasionally puts raw JSON inside summary text.
	if start := strings.IndexByte(envelope.Summary, '{'); start >= 0 {
		if end := strings.LastIndexByte(envelope.Summary, '}'); end > start {
			if res, err := decodePMDiscoveryPayload([]byte(envelope.Summary[start : end+1])); err == nil && hasPayload(res) {
				return res, nil
			}
		}
	}
	return nil, fmt.Errorf("PM discovery result contained neither prd, stories, nor openQuestions")
}

func checkStoryDependencies(
	st *meithealv1alpha1.InitiativeStory,
	byID map[string]*meithealv1alpha1.InitiativeStory,
) (ready bool, failed bool) {
	for _, depID := range st.DependsOn {
		dep, ok := byID[depID]
		if !ok {
			return false, true
		}
		if dep.Phase == meithealv1alpha1.InitiativeStoryPhaseFailed {
			return false, true
		}
		if dep.Phase != meithealv1alpha1.InitiativeStoryPhaseSucceeded {
			return false, false
		}
	}
	return true, false
}

func setInitiativeCondition(initObj *meithealv1alpha1.Initiative, status metav1.ConditionStatus, reason, msg string) {
	apimeta.SetStatusCondition(&initObj.Status.Conditions, metav1.Condition{
		Type:               conditionInitiativeReady,
		Status:             status,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: initObj.Generation,
	})
}

// SetupWithManager registers InitiativeReconciler with the manager.
func (r *InitiativeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&meithealv1alpha1.Initiative{}).
		Owns(&meithealv1alpha1.AgenticTask{}).
		Owns(&meithealv1alpha1.Decision{}).
		Owns(&meithealv1alpha1.Workload{}).
		Named("initiative").
		Complete(r)
}
