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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

var _ = Describe("InitiativeReconciler", func() {
	var (
		reconciler *InitiativeReconciler
		ns         string
	)

	BeforeEach(func() {
		ns = "default"
		reconciler = &InitiativeReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
		}
	})

	It("drives PM discovery -> PRD Decision -> disjoint story Workloads -> QA -> ReadyForRelease", func() {
		suffix := fmt.Sprintf("%d", time.Now().UnixNano())
		boardName := "board-init-" + suffix
		initName := "init-" + suffix

		board := &meithealv1alpha1.RepositoryBoard{
			ObjectMeta: metav1.ObjectMeta{Name: boardName, Namespace: ns},
			Spec: meithealv1alpha1.RepositoryBoardSpec{
				Repo:          "defilantech/socair",
				DefaultBranch: "main",
				Defaults: meithealv1alpha1.RepositoryBoardDefaults{
					PMAgentRef:    &corev1.LocalObjectReference{Name: "org-pm"},
					CoderAgentRef: &corev1.LocalObjectReference{Name: "org-coder"},
					QAAgentRef:    &corev1.LocalObjectReference{Name: "org-qa"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, board)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, board) })

		initObj := &meithealv1alpha1.Initiative{
			ObjectMeta: metav1.ObjectMeta{Name: initName, Namespace: ns},
			Spec: meithealv1alpha1.InitiativeSpec{
				BoardRef: corev1.LocalObjectReference{Name: boardName},
				Title:    "Air-gapped OCI bundle export",
				Goal:     "Export and verify Socair attestation bundles offline.",
			},
		}
		Expect(k8sClient.Create(ctx, initObj)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, initObj) })

		initKey := types.NamespacedName{Name: initName, Namespace: ns}

		// 1. First reconcile emits PM discovery AgenticTask.
		_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: initKey})
		Expect(err).NotTo(HaveOccurred())

		var got meithealv1alpha1.Initiative
		Expect(k8sClient.Get(ctx, initKey, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.InitiativePhaseResearching))
		Expect(got.Status.ActiveTaskRef).To(Equal(initName + "-pm-discovery"))

		var pmTask meithealv1alpha1.AgenticTask
		pmTaskKey := types.NamespacedName{Name: got.Status.ActiveTaskRef, Namespace: ns}
		Expect(k8sClient.Get(ctx, pmTaskKey, &pmTask)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, &pmTask) })
		Expect(pmTask.Spec.AgentRef.Name).To(Equal("org-pm"))

		// 2. Complete PM task with PRD + 3 stories:
		//    - story-1 (internal/bundle/)
		//    - story-2 (internal/bundle/writer.go -> overlaps story-1, must be blocked!)
		//    - story-3 (internal/verify/ -> disjoint, dependsOn story-1!)
		pmRes := PMDiscoveryResult{
			PRD: &meithealv1alpha1.InitiativePRD{
				Summary:         "Export OCI bundle tar and verify offline.",
				DecisionsLocked: []string{"Use OCI image layout v1"},
				AcceptanceCriteria: []meithealv1alpha1.AcceptanceCriterion{
					{ID: "AC-1", Description: "socair bundle verify succeeds offline"},
				},
			},
			Stories: []meithealv1alpha1.InitiativeStory{
				{
					ID:         "story-1",
					Title:      "Add OCI writer",
					Intent:     "Implement OCI layout writer in internal/bundle",
					OwnedPaths: []string{"internal/bundle/"},
				},
				{
					ID:         "story-2",
					Title:      "Add manifest digest check",
					Intent:     "Check digest in internal/bundle/writer.go",
					OwnedPaths: []string{"internal/bundle/writer.go"},
				},
				{
					ID:         "story-3",
					Title:      "Add offline verify CLI",
					Intent:     "Wire verify command in internal/verify",
					DependsOn:  []string{"story-1"},
					OwnedPaths: []string{"internal/verify/"},
				},
			},
		}
		rawResult, err := json.Marshal(pmRes)
		Expect(err).NotTo(HaveOccurred())
		pmTask.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
		pmTask.Status.Result = &runtime.RawExtension{Raw: rawResult}
		Expect(k8sClient.Status().Update(ctx, &pmTask)).To(Succeed())

		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: initKey})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, initKey, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.InitiativePhaseAwaitingDecisions))
		Expect(got.Status.PendingDecisions).To(HaveLen(1))

		// 3. Approve PRD Decision as human -> transitions to Executing.
		var dec meithealv1alpha1.Decision
		decKey := types.NamespacedName{Name: got.Status.PendingDecisions[0], Namespace: ns}
		Expect(k8sClient.Get(ctx, decKey, &dec)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, &dec) })
		Expect(dec.Spec.Kind).To(Equal(meithealv1alpha1.DecisionKindPRDApproval))
		dec.Spec.Resolution = &meithealv1alpha1.DecisionResolution{
			Answer:     "approve",
			Note:       "Pin operator key by default",
			AnsweredBy: "chris",
		}
		Expect(k8sClient.Update(ctx, &dec)).To(Succeed())

		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: initKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, initKey, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.InitiativePhaseExecuting))
		Expect(got.Status.PRD.DecisionsLocked).To(ContainElement("Founder decision: Pin operator key by default"))

		// 4. First Executing pass: ONLY story-1 dispatches; story-2 is Blocked (overlapping ownedPaths),
		//    story-3 is Pending (dependsOn story-1).
		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: initKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, initKey, &got)).To(Succeed())
		Expect(got.Status.Stories[0].Phase).To(Equal(meithealv1alpha1.InitiativeStoryPhaseRunning))
		Expect(got.Status.Stories[0].WorkloadRef).To(Equal(initName + "-story-1"))
		Expect(got.Status.Stories[1].Phase).To(Equal(meithealv1alpha1.InitiativeStoryPhaseBlocked))
		Expect(got.Status.Stories[1].WorkloadRef).To(BeEmpty())
		Expect(got.Status.Stories[2].Phase).To(Equal(meithealv1alpha1.InitiativeStoryPhasePending))
		Expect(got.Status.Stories[2].WorkloadRef).To(BeEmpty())

		// 5. Mark story-1 Workload Completed -> BOTH story-2 and story-3 are now disjoint and eligible!
		var wl1 meithealv1alpha1.Workload
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: initName + "-story-1", Namespace: ns}, &wl1)).To(Succeed())
		Expect(wl1.Spec.Intent).To(ContainSubstring("Founder decision: Pin operator key by default"))
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, &wl1) })
		wl1.Status.Phase = meithealv1alpha1.WorkloadPhaseCompleted
		wl1.Status.PullRequestURL = "https://github.com/defilantech/socair/pull/101"
		Expect(k8sClient.Status().Update(ctx, &wl1)).To(Succeed())

		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: initKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, initKey, &got)).To(Succeed())
		Expect(got.Status.Stories[0].Phase).To(Equal(meithealv1alpha1.InitiativeStoryPhaseSucceeded))
		Expect(got.Status.Stories[0].PullRequestURL).To(Equal("https://github.com/defilantech/socair/pull/101"))
		Expect(got.Status.Stories[1].Phase).To(Equal(meithealv1alpha1.InitiativeStoryPhaseRunning))
		Expect(got.Status.Stories[2].Phase).To(Equal(meithealv1alpha1.InitiativeStoryPhaseRunning))

		// 6. Complete story-2 and story-3 -> enters QAValidating.
		for _, sid := range []string{"story-2", "story-3"} {
			var wl meithealv1alpha1.Workload
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: initName + "-" + sid, Namespace: ns}, &wl)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, &wl) })
			wl.Status.Phase = meithealv1alpha1.WorkloadPhaseCompleted
			Expect(k8sClient.Status().Update(ctx, &wl)).To(Succeed())
		}

		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: initKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, initKey, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.InitiativePhaseQAValidating))

		// 7. Reconcile QAValidating creates QA task, then Succeeded+GO transitions to ReadyForRelease.
		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: initKey})
		Expect(err).NotTo(HaveOccurred())

		var qaTask meithealv1alpha1.AgenticTask
		qaKey := types.NamespacedName{Name: initName + "-qa", Namespace: ns}
		Expect(k8sClient.Get(ctx, qaKey, &qaTask)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, &qaTask) })
		qaTask.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
		qaTask.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictGo
		Expect(k8sClient.Status().Update(ctx, &qaTask)).To(Succeed())

		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: initKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, initKey, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.InitiativePhaseReadyForRelease))
		Expect(got.Status.PRD.AcceptanceCriteria[0].VerifiedByQA).To(BeTrue())
	})

	It("unwraps modelDecidedResult extra.modelExtra envelope emitted by meitheal-agent", func() {
		raw := []byte(`{"verdict":"GO","summary":"Done","extra":{"modelExtra":{"prd":{"summary":"Use Sigstore policy-controller"},"stories":[{"id":"story-1","title":"Add policy","ownedPaths":["policies/"]}]}}}`)
		parsed, err := parsePMDiscoveryResult(&runtime.RawExtension{Raw: raw})
		Expect(err).NotTo(HaveOccurred())
		Expect(parsed.PRD).NotTo(BeNil())
		Expect(parsed.PRD.Summary).To(Equal("Use Sigstore policy-controller"))
		Expect(parsed.Stories).To(HaveLen(1))
		Expect(parsed.Stories[0].ID).To(Equal("story-1"))
	})

	It("accepts structured id/question and id/decision objects in openQuestions and decisionsLocked", func() {
		raw := []byte(`{
			"verdict": "GO",
			"summary": "PRD ready",
			"extra": {
				"outcome": "MODEL-DECIDED",
				"modelExtra": {
					"prd": {
						"summary": "Sigstore policy-controller gate",
						"nonGoals": ["No Helm chart changes"],
						"decisionsLocked": [
							{"id": "D-1", "decision": "Place policies under policies/sigstore-policy-controller/"}
						],
						"acceptanceCriteria": [
							{"id": "AC-1", "description": "Valid ClusterImagePolicy manifests"}
						]
					},
					"openQuestions": [
						{
							"id": "OQ-1",
							"question": "Keyless or key-pinned default?",
							"rationale": "Matches Kyverno policy default",
							"options": [
								{"label": "Pin operator key", "description": "Match policies/kyverno", "recommended": true},
								{"label": "Keyless Fulcio/Rekor", "description": "OIDC issuer + subject"}
							]
						}
					],
					"stories": [
						{"id": "story-1", "title": "Ship manifests", "ownedPaths": ["policies/sigstore-policy-controller/"]}
					]
				}
			}
		}`)
		parsed, err := parsePMDiscoveryResult(&runtime.RawExtension{Raw: raw})
		Expect(err).NotTo(HaveOccurred())
		Expect(parsed.PRD).NotTo(BeNil())
		Expect(parsed.PRD.DecisionsLocked).To(Equal([]string{"D-1: Place policies under policies/sigstore-policy-controller/"}))
		Expect(parsed.OpenQuestions).To(Equal([]string{"OQ-1: Keyless or key-pinned default?"}))
		Expect(parsed.StructuredQuestions).To(HaveLen(1))
		Expect(parsed.StructuredQuestions[0].Rationale).To(Equal("Matches Kyverno policy default"))
		Expect(parsed.StructuredQuestions[0].Options).To(HaveLen(2))
		Expect(parsed.StructuredQuestions[0].Options[0].Recommended).To(BeTrue())
		Expect(parsed.PRD.AcceptanceCriteria).To(HaveLen(1))
		Expect(parsed.Stories).To(HaveLen(1))
	})
})
