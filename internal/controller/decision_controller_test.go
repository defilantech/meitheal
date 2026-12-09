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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

var _ = Describe("DecisionReconciler", func() {
	var (
		reconciler *DecisionReconciler
		ns         string
	)

	BeforeEach(func() {
		ns = "default"
		reconciler = &DecisionReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
		}
	})

	It("transitions Pending -> Answered and preserves terminal Applied phase", func() {
		name := fmt.Sprintf("dec-lifecycle-%d", time.Now().UnixNano())
		d := &meithealv1alpha1.Decision{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: meithealv1alpha1.DecisionSpec{
				Repo:    "defilantech/meitheal",
				Issue:   101,
				Stage:   "plan",
				Kind:    meithealv1alpha1.DecisionKindPlanApproval,
				Summary: "Approve single-slice plan",
				Options: []string{"approve", "abort"},
			},
		}
		Expect(k8sClient.Create(ctx, d)).To(Succeed())
		DeferCleanup(func() {
			_ = k8sClient.Delete(ctx, d)
		})

		key := types.NamespacedName{Name: name, Namespace: ns}

		// First reconcile: Pending with Answered=False.
		_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())

		var got meithealv1alpha1.Decision
		Expect(k8sClient.Get(ctx, key, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.DecisionPhasePending))
		cond := apimeta.FindStatusCondition(got.Status.Conditions, conditionDecisionAnswered)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("AwaitingHuman"))

		// Record a human resolution: transitions to Answered with Answered=True.
		now := metav1.Now()
		got.Spec.Resolution = &meithealv1alpha1.DecisionResolution{
			Answer:     "approve",
			AnsweredBy: "chris",
			AnsweredAt: &now,
		}
		Expect(k8sClient.Update(ctx, &got)).To(Succeed())

		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, key, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.DecisionPhaseAnswered))
		cond = apimeta.FindStatusCondition(got.Status.Conditions, conditionDecisionAnswered)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Reason).To(Equal("HumanAnswered"))

		// Consumer marks Applied; subsequent reconcile must preserve Applied.
		appliedAt := metav1.Now()
		got.Status.Phase = meithealv1alpha1.DecisionPhaseApplied
		got.Status.AppliedAt = &appliedAt
		Expect(k8sClient.Status().Update(ctx, &got)).To(Succeed())

		_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, key, &got)).To(Succeed())
		Expect(got.Status.Phase).To(Equal(meithealv1alpha1.DecisionPhaseApplied))
	})
})
