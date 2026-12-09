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
	"encoding/json"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

func boolPtr(b bool) *bool { return &b }

func rawResult(t map[string]any) *runtime.RawExtension {
	b, err := json.Marshal(t)
	Expect(err).NotTo(HaveOccurred())
	return &runtime.RawExtension{Raw: b}
}

var _ = Describe("WorkloadReconciler in-cluster planner", func() {
	var (
		ns     string
		suffix string
	)

	createAgent := func(name string, role meithealv1alpha1.AgentRole, provider meithealv1alpha1.AgentProvider, model string) {
		a := &meithealv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: meithealv1alpha1.AgentSpec{
				Role:         role,
				Provider:     provider,
				Model:        model,
				SystemPrompt: "test prompt",
				Tools:        []string{"read_file", "submit_result"},
			},
		}
		if provider == meithealv1alpha1.AgentProviderLocal || provider == "" {
			a.Spec.InferenceServiceRef = corev1.LocalObjectReference{Name: "local-isvc"}
		} else {
			a.Spec.ProviderConfig = &meithealv1alpha1.ProviderConfig{
				BaseURL: "http://gateway.local:8080/v1",
				Model:   model,
			}
		}
		Expect(k8sClient.Create(ctx, a)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, a) })
	}

	BeforeEach(func() {
		ns = "default"
		suffix = fmt.Sprintf("%d", time.Now().UnixNano())
	})

	It("blocks cloud planner by default and when operator kill-switch is false", func() {
		plannerName := "planner-neon-" + suffix
		coderName := "coder-" + suffix
		createAgent(plannerName, meithealv1alpha1.AgentRolePlanner, meithealv1alpha1.AgentProviderCloudProxy, "gemini-4-neon")
		createAgent(coderName, meithealv1alpha1.AgentRoleCoder, meithealv1alpha1.AgentProviderLocal, "qwen38-27b")

		// Case 1: AllowCloudProviders=true, Workload AllowCloudPlanners=nil (defaults closed).
		wl := &meithealv1alpha1.Workload{
			ObjectMeta: metav1.ObjectMeta{Name: "wl-cloud-default-" + suffix, Namespace: ns},
			Spec: meithealv1alpha1.WorkloadSpec{
				Intent:          "plan with neon",
				Repo:            "defilantech/dluth",
				Issues:          []int32{12},
				PlannerAgentRef: &corev1.LocalObjectReference{Name: plannerName},
				CoderAgentRef:   &corev1.LocalObjectReference{Name: coderName},
			},
		}
		Expect(k8sClient.Create(ctx, wl)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, wl) })

		rec := &WorkloadReconciler{
			Client:              k8sClient,
			Scheme:              k8sClient.Scheme(),
			AllowCloudProviders: true,
		}
		_, err := rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: wl.Name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())

		var got meithealv1alpha1.Workload
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: wl.Name, Namespace: ns}, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.WorkloadPhaseFailed))
		cond := apimeta.FindStatusCondition(got.Status.Conditions, conditionTypeCloudPlannerSuppressed)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Message).To(ContainSubstring("allowCloudPlanners"))

		// Case 2: AllowCloudPlanners=true, but operator AllowCloudProviders=false.
		wl2 := &meithealv1alpha1.Workload{
			ObjectMeta: metav1.ObjectMeta{Name: "wl-cloud-opkill-" + suffix, Namespace: ns},
			Spec: meithealv1alpha1.WorkloadSpec{
				Intent:             "plan with neon",
				Repo:               "defilantech/dluth",
				Issues:             []int32{13},
				PlannerAgentRef:    &corev1.LocalObjectReference{Name: plannerName},
				AllowCloudPlanners: boolPtr(true),
				CoderAgentRef:      &corev1.LocalObjectReference{Name: coderName},
			},
		}
		Expect(k8sClient.Create(ctx, wl2)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, wl2) })

		recClosed := &WorkloadReconciler{
			Client:              k8sClient,
			Scheme:              k8sClient.Scheme(),
			AllowCloudProviders: false,
		}
		_, err = recClosed.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: wl2.Name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: wl2.Name, Namespace: ns}, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.WorkloadPhaseFailed))
		cond = apimeta.FindStatusCondition(got.Status.Conditions, conditionTypeCloudPlannerSuppressed)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Message).To(ContainSubstring("--allow-cloud-providers=false"))
	})

	It("runs full multi-slice plan -> approval Decision -> sliced expansion -> PR URL rollup", func() {
		plannerName := "planner-local-" + suffix
		coderName := "coder-" + suffix
		verifierName := "verifier-" + suffix
		reviewerName := "reviewer-" + suffix
		createAgent(plannerName, meithealv1alpha1.AgentRolePlanner, meithealv1alpha1.AgentProviderLocal, "dsv41-ring")
		createAgent(coderName, meithealv1alpha1.AgentRoleCoder, meithealv1alpha1.AgentProviderLocal, "qwen38-27b")
		createAgent(verifierName, meithealv1alpha1.AgentRoleVerifier, meithealv1alpha1.AgentProviderLocal, "")
		createAgent(reviewerName, meithealv1alpha1.AgentRoleReviewer, meithealv1alpha1.AgentProviderLocal, "qwen38fn")

		wl := &meithealv1alpha1.Workload{
			ObjectMeta: metav1.ObjectMeta{Name: "wl-plan-full-" + suffix, Namespace: ns},
			Spec: meithealv1alpha1.WorkloadSpec{
				Intent:            "Add Decision CRD and webhook",
				Repo:              "defilantech/meitheal",
				Issues:            []int32{66},
				PlannerAgentRef:   &corev1.LocalObjectReference{Name: plannerName},
				CoderAgentRef:     &corev1.LocalObjectReference{Name: coderName},
				VerifierAgentRef:  &corev1.LocalObjectReference{Name: verifierName},
				ReviewerAgentRefs: []corev1.LocalObjectReference{{Name: reviewerName}},
			},
		}
		Expect(k8sClient.Create(ctx, wl)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, wl) })

		rec := &WorkloadReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), AllowCloudProviders: true}
		wlKey := types.NamespacedName{Name: wl.Name, Namespace: ns}

		// 1. First reconcile creates <wl>-plan and marks Planning.
		_, err := rec.Reconcile(ctx, ctrl.Request{NamespacedName: wlKey})
		Expect(err).NotTo(HaveOccurred())

		var got meithealv1alpha1.Workload
		Expect(k8sClient.Get(ctx, wlKey, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.WorkloadPhasePlanning))
		Expect(got.Status.PlannerModel).To(Equal("dsv41-ring"))

		planKey := types.NamespacedName{Name: wl.Name + "-plan", Namespace: ns}
		var planTask meithealv1alpha1.AgenticTask
		Expect(k8sClient.Get(ctx, planKey, &planTask)).To(Succeed())
		Expect(planTask.Spec.Kind).To(Equal(meithealv1alpha1.AgenticTaskKindPlan))

		// 2. Complete plan task with a 2-slice SlicePlanSpec.
		plan := meithealv1alpha1.SlicePlanSpec{
			Contract: "Add Decision CRD and webhook enforcing immutable resolutions.",
			SharedIdentifiers: []meithealv1alpha1.SharedIdentifier{
				{ID: "DecisionKindPlanApproval", DefinedBy: "api", ReferencedBy: []string{"webhook"}},
			},
			Slices: []meithealv1alpha1.PlannedSlice{
				{
					Name:  "api",
					Files: []string{"api/v1alpha1/decision_types.go"},
					Task:  "Define DecisionKindPlanApproval.",
				},
				{
					Name:  "webhook",
					Files: []string{"internal/webhook/decision_webhook.go"},
					Task:  "Validate Decision creation and update.",
				},
			},
		}
		planTask.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
		planTask.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictGo
		planTask.Status.Result = rawResult(map[string]any{
			"summary": "planned 2 slices",
			"extra":   map[string]any{"slicePlan": plan},
		})
		Expect(k8sClient.Status().Update(ctx, &planTask)).To(Succeed())

		// 3. Reconcile pauses in Planned and parks Decision(kind=plan-approval).
		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: wlKey})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, wlKey, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.WorkloadPhasePlanned))
		Expect(got.Status.PendingDecisions).To(Equal(int32(1)))
		Expect(got.Status.ActivePlan).NotTo(BeNil())
		Expect(got.Status.ActivePlan.Slices).To(HaveLen(2))

		decKey := types.NamespacedName{Name: wl.Name + "-plan-approval", Namespace: ns}
		var dec meithealv1alpha1.Decision
		Expect(k8sClient.Get(ctx, decKey, &dec)).To(Succeed())
		Expect(dec.Spec.Kind).To(Equal(meithealv1alpha1.DecisionKindPlanApproval))
		Expect(dec.Spec.PlanSnapshot).NotTo(BeNil())

		// 4. Human approves the Decision -> expands sliced pipeline and transitions Dispatched.
		dec.Spec.Resolution = &meithealv1alpha1.DecisionResolution{Answer: "approve", AnsweredBy: "chris"}
		Expect(k8sClient.Update(ctx, &dec)).To(Succeed())

		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: wlKey})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, decKey, &dec)).To(Succeed())
		Expect(dec.Status.Phase).To(Equal(meithealv1alpha1.DecisionPhaseApplied))

		Expect(k8sClient.Get(ctx, wlKey, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.WorkloadPhaseDispatched))
		Expect(got.Status.PendingDecisions).To(Equal(int32(0)))

		// Verify all 6 downstream tasks exist: code-api, code-webhook, integrate, reconcile, verify, review-0.
		for _, step := range []string{"code-api", "code-webhook", "integrate", "reconcile", "verify", "review-0"} {
			var child meithealv1alpha1.AgenticTask
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: wl.Name + "-" + step, Namespace: ns}, &child)).To(Succeed())
		}

		// Mark all downstream tasks Succeeded/GO with review-0 emitting pullRequestURL.
		var tasks meithealv1alpha1.AgenticTaskList
		Expect(k8sClient.List(ctx, &tasks, client.InNamespace(ns), client.MatchingLabels{labelWorkload: wl.Name})).To(Succeed())
		for i := range tasks.Items {
			t := &tasks.Items[i]
			if t.Spec.Kind == meithealv1alpha1.AgenticTaskKindPlan {
				continue
			}
			t.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
			t.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictGo
			if t.Spec.Kind == meithealv1alpha1.AgenticTaskKindReview {
				t.Status.Result = rawResult(map[string]any{
					"extra": map[string]any{"pullRequestURL": "https://github.com/defilantech/meitheal/pull/999"},
				})
			}
			Expect(k8sClient.Status().Update(ctx, t)).To(Succeed())
		}

		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: wlKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, wlKey, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.WorkloadPhaseCompleted))
		Expect(got.Status.PullRequestURL).To(Equal("https://github.com/defilantech/meitheal/pull/999"))
	})

	It("rejects path-traversal planner output, parks unsliceable, and recovers via replan-escalation", func() {
		localPlanner := "planner-local-esc-" + suffix
		neonPlanner := "planner-neon-esc-" + suffix
		coderName := "coder-esc-" + suffix
		createAgent(localPlanner, meithealv1alpha1.AgentRolePlanner, meithealv1alpha1.AgentProviderLocal, "dsv41")
		createAgent(neonPlanner, meithealv1alpha1.AgentRolePlanner, meithealv1alpha1.AgentProviderCloudProxy, "gemini-4-neon")
		createAgent(coderName, meithealv1alpha1.AgentRoleCoder, meithealv1alpha1.AgentProviderLocal, "qwen38-27b")

		wl := &meithealv1alpha1.Workload{
			ObjectMeta: metav1.ObjectMeta{Name: "wl-esc-" + suffix, Namespace: ns},
			Spec: meithealv1alpha1.WorkloadSpec{
				Intent:                    "Fix crate build",
				Repo:                      "defilantech/dluth",
				Issues:                    []int32{7},
				PlannerAgentRef:           &corev1.LocalObjectReference{Name: localPlanner},
				EscalationPlannerAgentRef: &corev1.LocalObjectReference{Name: neonPlanner},
				AllowCloudPlanners:        boolPtr(true),
				RequirePlanApproval:       boolPtr(false),
				CoderAgentRef:             &corev1.LocalObjectReference{Name: coderName},
			},
		}
		Expect(k8sClient.Create(ctx, wl)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, wl) })

		rec := &WorkloadReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), AllowCloudProviders: true}
		wlKey := types.NamespacedName{Name: wl.Name, Namespace: ns}

		// Round 0 plan dispatched.
		_, err := rec.Reconcile(ctx, ctrl.Request{NamespacedName: wlKey})
		Expect(err).NotTo(HaveOccurred())

		// Malicious / invalid path traversal emitted by planner round 0.
		var plan0 meithealv1alpha1.AgenticTask
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: wl.Name + "-plan", Namespace: ns}, &plan0)).To(Succeed())
		plan0.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
		plan0.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictGo
		plan0.Status.Result = rawResult(map[string]any{
			"extra": map[string]any{
				"slicePlan": meithealv1alpha1.SlicePlanSpec{
					Contract: "bad",
					Slices: []meithealv1alpha1.PlannedSlice{
						{Name: "evil", Files: []string{"../etc/passwd"}, Task: "nope"},
					},
				},
			},
		})
		Expect(k8sClient.Status().Update(ctx, &plan0)).To(Succeed())

		// Controller rejects invalid plan, parks unsliceable Decision, dispatches ZERO coders.
		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: wlKey})
		Expect(err).NotTo(HaveOccurred())

		decKey := types.NamespacedName{Name: wl.Name + "-unsliceable", Namespace: ns}
		var dec meithealv1alpha1.Decision
		Expect(k8sClient.Get(ctx, decKey, &dec)).To(Succeed())
		Expect(dec.Spec.Kind).To(Equal(meithealv1alpha1.DecisionKindUnsliceable))
		Expect(dec.Spec.Options).To(ContainElement("replan-escalation"))

		// Maintainer chooses replan-escalation (Neon) with guidance note.
		dec.Spec.Resolution = &meithealv1alpha1.DecisionResolution{
			Answer: "replan-escalation",
			Note:   "Scope strictly to crates/dluth-core/src/lib.rs",
		}
		Expect(k8sClient.Update(ctx, &dec)).To(Succeed())

		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: wlKey})
		Expect(err).NotTo(HaveOccurred())

		// Round 1 plan task targets Neon planner with human guidance.
		var plan1 meithealv1alpha1.AgenticTask
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: wl.Name + "-plan-r1", Namespace: ns}, &plan1)).To(Succeed())
		Expect(plan1.Spec.AgentRef.Name).To(Equal(neonPlanner))
		Expect(plan1.Spec.Payload.PromptPrefix).To(ContainSubstring("Scope strictly to crates/dluth-core/src/lib.rs"))

		// Round 1 succeeds with a valid 1-slice plan; RequirePlanApproval=false auto-dispatches.
		plan1.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
		plan1.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictGo
		plan1.Status.Result = rawResult(map[string]any{
			"extra": map[string]any{
				"slicePlan": meithealv1alpha1.SlicePlanSpec{
					Contract: "Fix tensor shape check.",
					Slices: []meithealv1alpha1.PlannedSlice{
						{Name: "core", Files: []string{"crates/dluth-core/src/lib.rs"}, Task: "Add shape guard."},
					},
				},
			},
		})
		Expect(k8sClient.Status().Update(ctx, &plan1)).To(Succeed())

		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: wlKey})
		Expect(err).NotTo(HaveOccurred())

		// Single-slice plan dispatches code-core directly (no integrate/reconcile).
		var codeTask meithealv1alpha1.AgenticTask
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: wl.Name + "-code-core", Namespace: ns}, &codeTask)).To(Succeed())
		Expect(codeTask.Spec.Payload.OwnedFiles).To(Equal([]string{"crates/dluth-core/src/lib.rs"}))

		// Completing code-core completes the Workload (superseded bad plan0 does NOT poison rollup).
		codeTask.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
		codeTask.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictGo
		Expect(k8sClient.Status().Update(ctx, &codeTask)).To(Succeed())

		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: wlKey})
		Expect(err).NotTo(HaveOccurred())
		var got meithealv1alpha1.Workload
		Expect(k8sClient.Get(ctx, wlKey, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.WorkloadPhaseCompleted))
	})

	It("auto-serializes overlapping slices inside a multi-slice plan", func() {
		w := &meithealv1alpha1.Workload{
			ObjectMeta: metav1.ObjectMeta{Name: "wl-overlap", Namespace: ns},
			Spec: meithealv1alpha1.WorkloadSpec{
				Repo:          "defilantech/meitheal",
				Issues:        []int32{9},
				CoderAgentRef: &corev1.LocalObjectReference{Name: "coder"},
			},
		}
		plan := &meithealv1alpha1.SlicePlanSpec{
			Contract: "Two slices touching shared file.",
			Slices: []meithealv1alpha1.PlannedSlice{
				{Name: "first", Files: []string{"pkg/shared.go", "pkg/a.go"}, Task: "A"},
				{Name: "second", Files: []string{"pkg/shared.go", "pkg/b.go"}, Task: "B"},
			},
		}
		steps := expandApprovedPlan(w, plan)
		Expect(steps[0].Name).To(Equal("code-first"))
		Expect(steps[0].DependsOn).To(BeEmpty())
		Expect(steps[1].Name).To(Equal("code-second"))
		Expect(steps[1].DependsOn).To(Equal([]string{"code-first"}))
	})
})
