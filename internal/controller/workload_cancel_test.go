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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

var _ = Describe("WorkloadReconciler cancel-requested", func() {
	const ns = "default"
	var reconciler *WorkloadReconciler

	BeforeEach(func() {
		reconciler = &WorkloadReconciler{
			Client:    k8sClient,
			APIReader: k8sClient,
			Scheme:    k8sClient.Scheme(),
		}
	})

	It("cancels non-terminal child tasks, dismisses pending Decisions, and preserves Completed tasks", func() {
		wl := &meithealv1alpha1.Workload{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "wl-cancel-active",
				Namespace: ns,
				Annotations: map[string]string{
					cancelRequestedAnnotation: "true",
					cancelledByAnnotation:     "chris@defilan.dev",
				},
			},
			Spec: meithealv1alpha1.WorkloadSpec{
				Intent: "Issue #55: test cancel",
				Repo:   "defilantech/meitheal",
				Issues: []int32{55},
			},
		}
		Expect(k8sClient.Create(ctx, wl)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, wl) })

		wlPatch := client.MergeFrom(wl.DeepCopy())
		wl.Status.Phase = meithealv1alpha1.WorkloadPhaseDispatched
		wl.Status.PendingDecisions = 1
		Expect(k8sClient.Status().Patch(ctx, wl, wlPatch)).To(Succeed())

		mkChild := func(name string, phase meithealv1alpha1.AgenticTaskPhase) *meithealv1alpha1.AgenticTask {
			t := &meithealv1alpha1.AgenticTask{
				ObjectMeta: metav1.ObjectMeta{
					Name:      name,
					Namespace: ns,
					Labels:    map[string]string{"meitheal.dev/workload": wl.Name},
				},
				Spec: meithealv1alpha1.AgenticTaskSpec{
					Kind:     meithealv1alpha1.AgenticTaskKindIssueFix,
					AgentRef: &corev1.LocalObjectReference{Name: "coder-local"},
					Payload:  meithealv1alpha1.AgenticTaskPayload{Repo: "defilantech/meitheal", Issue: 55},
				},
			}
			Expect(k8sClient.Create(ctx, t)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, t) })
			p := client.MergeFrom(t.DeepCopy())
			t.Status.Phase = phase
			Expect(k8sClient.Status().Patch(ctx, t, p)).To(Succeed())
			return t
		}

		doneTask := mkChild("wl-cancel-active-done", meithealv1alpha1.AgenticTaskPhaseSucceeded)
		runningTask := mkChild("wl-cancel-active-run", meithealv1alpha1.AgenticTaskPhaseRunning)
		pendingTask := mkChild("wl-cancel-active-pend", meithealv1alpha1.AgenticTaskPhasePending)

		dec := &meithealv1alpha1.Decision{
			ObjectMeta: metav1.ObjectMeta{Name: "wl-cancel-active-dec", Namespace: ns},
			Spec: meithealv1alpha1.DecisionSpec{
				WorkloadRef: &corev1.LocalObjectReference{Name: wl.Name},
				Kind:        meithealv1alpha1.DecisionKindPlanApproval,
				Stage:       "plan",
				Summary:     "Approve plan",
				Options:     []string{"approve", "abort"},
			},
		}
		Expect(k8sClient.Create(ctx, dec)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, dec) })

		_, err := reconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{Name: wl.Name, Namespace: ns},
		})
		Expect(err).NotTo(HaveOccurred())

		// Succeeded task must stay Succeeded; Running & Pending tasks become Failed/Skipped.
		var freshDone, freshRun, freshPend meithealv1alpha1.AgenticTask
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: doneTask.Name, Namespace: ns}, &freshDone)).To(Succeed())
		Expect(freshDone.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhaseSucceeded))

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: runningTask.Name, Namespace: ns}, &freshRun)).To(Succeed())
		Expect(freshRun.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhaseFailed))
		Expect(freshRun.Status.Verdict).To(Equal(meithealv1alpha1.AgenticTaskVerdictSkipped))

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pendingTask.Name, Namespace: ns}, &freshPend)).To(Succeed())
		Expect(freshPend.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhaseFailed))

		// Pending Decision must be Dismissed.
		var freshDec meithealv1alpha1.Decision
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: dec.Name, Namespace: ns}, &freshDec)).To(Succeed())
		Expect(freshDec.Status.Phase).To(Equal(meithealv1alpha1.DecisionPhaseDismissed))

		// Workload must be Failed with Ready=False (Reason=Cancelled) and 0 PendingDecisions.
		var freshWL meithealv1alpha1.Workload
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: wl.Name, Namespace: ns}, &freshWL)).To(Succeed())
		Expect(freshWL.Status.Phase).To(Equal(meithealv1alpha1.WorkloadPhaseFailed))
		Expect(freshWL.Status.PendingDecisions).To(Equal(int32(0)))
		cond := apimeta.FindStatusCondition(freshWL.Status.Conditions, "Ready")
		Expect(cond).NotTo(BeNil())
		Expect(cond.Reason).To(Equal("Cancelled"))
		Expect(cond.Message).To(ContainSubstring("chris@defilan.dev"))
	})

	It("does not overwrite an already-Completed Workload when cancel-requested is stamped", func() {
		wl := &meithealv1alpha1.Workload{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "wl-cancel-completed",
				Namespace:   ns,
				Annotations: map[string]string{cancelRequestedAnnotation: "true"},
			},
			Spec: meithealv1alpha1.WorkloadSpec{
				Intent: "Already finished",
				Repo:   "defilantech/meitheal",
			},
		}
		Expect(k8sClient.Create(ctx, wl)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, wl) })

		p := client.MergeFrom(wl.DeepCopy())
		wl.Status.Phase = meithealv1alpha1.WorkloadPhaseCompleted
		Expect(k8sClient.Status().Patch(ctx, wl, p)).To(Succeed())

		_, err := reconciler.Reconcile(ctx, ctrl.Request{
			NamespacedName: types.NamespacedName{Name: wl.Name, Namespace: ns},
		})
		Expect(err).NotTo(HaveOccurred())

		var fresh meithealv1alpha1.Workload
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: wl.Name, Namespace: ns}, &fresh)).To(Succeed())
		Expect(fresh.Status.Phase).To(Equal(meithealv1alpha1.WorkloadPhaseCompleted))
	})
})
