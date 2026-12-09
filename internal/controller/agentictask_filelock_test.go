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
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

var _ = Describe("AgenticTaskReconciler cross-workload file-overlap serialization", func() {
	var (
		ns     string
		suffix string
		rec    *AgenticTaskReconciler
	)

	createReadyNode := func(name string) {
		node := &meithealv1alpha1.FleetNode{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: meithealv1alpha1.FleetNodeSpec{
				NodeName: name,
				Roles:    []string{"worker"},
			},
		}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, node) })

		now := metav1.Now()
		node.Status.Phase = meithealv1alpha1.FleetNodePhaseReady
		node.Status.LastHeartbeatTime = &now
		Expect(k8sClient.Status().Update(ctx, node)).To(Succeed())
	}

	createPendingIssueFix := func(name, wlName, repo string, files []string) *meithealv1alpha1.AgenticTask {
		labels := map[string]string{}
		if wlName != "" {
			labels[labelWorkload] = wlName
		}
		t := &meithealv1alpha1.AgenticTask{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				Labels:    labels,
			},
			Spec: meithealv1alpha1.AgenticTaskSpec{
				Kind: meithealv1alpha1.AgenticTaskKindIssueFix,
				Payload: meithealv1alpha1.AgenticTaskPayload{
					Repo:       repo,
					Issue:      42,
					OwnedFiles: files,
				},
			},
		}
		Expect(k8sClient.Create(ctx, t)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, t) })

		t.Status.Phase = meithealv1alpha1.AgenticTaskPhasePending
		Expect(k8sClient.Status().Update(ctx, t)).To(Succeed())
		return t
	}

	BeforeEach(func() {
		ns = "default"
		suffix = fmt.Sprintf("%d", time.Now().UnixNano())
		rec = &AgenticTaskReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
		}
	})

	It("holds overlapping task while another task is in-flight, and dispatches disjoint/other-repo tasks", func() {
		nodeA := "fl-node-a-" + suffix
		nodeB := "fl-node-b-" + suffix
		nodeC := "fl-node-c-" + suffix
		createReadyNode(nodeA)
		createReadyNode(nodeB)
		createReadyNode(nodeC)

		// Task A is already Running and owns crates/dluth-model/src/qwen3.rs.
		taskA := createPendingIssueFix("fl-task-a-"+suffix, "wl-a-"+suffix, "defilantech/dluth",
			[]string{"crates/dluth-model/src/qwen3.rs"})
		taskA.Status.Phase = meithealv1alpha1.AgenticTaskPhaseRunning
		taskA.Status.AssignedNode = nodeA
		Expect(k8sClient.Status().Update(ctx, taskA)).To(Succeed())

		// Task B overlaps on qwen3.rs in the same repo -> must stay Pending with WaitingFileLock.
		taskB := createPendingIssueFix("fl-task-b-"+suffix, "wl-b-"+suffix, "defilantech/dluth",
			[]string{"crates/dluth-model/src/qwen3.rs", "crates/dluth-model/src/lib.rs"})

		res, err := rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: taskB.Name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(requeueWaitingForFileLock))

		var gotB meithealv1alpha1.AgenticTask
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: taskB.Name, Namespace: ns}, &gotB)).To(Succeed())
		Expect(gotB.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhasePending))
		cond := apimeta.FindStatusCondition(gotB.Status.Conditions, conditionTypeFileLock)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("WaitingFileLock"))
		Expect(cond.Message).To(ContainSubstring(taskA.Name))
		Expect(cond.Message).To(ContainSubstring("crates/dluth-model/src/qwen3.rs"))

		// Disjoint file on same repo schedules immediately.
		taskDisjoint := createPendingIssueFix("fl-task-disjoint-"+suffix, "wl-c-"+suffix, "defilantech/dluth",
			[]string{"README.md"})
		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: taskDisjoint.Name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())
		var gotDisjoint meithealv1alpha1.AgenticTask
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: taskDisjoint.Name, Namespace: ns}, &gotDisjoint)).To(Succeed())
		Expect(gotDisjoint.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhaseScheduled))

		// Same file path in a DIFFERENT repo schedules immediately.
		taskOtherRepo := createPendingIssueFix("fl-task-other-repo-"+suffix, "wl-d-"+suffix, "defilantech/llmkube",
			[]string{"crates/dluth-model/src/qwen3.rs"})
		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: taskOtherRepo.Name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())
		var gotOther meithealv1alpha1.AgenticTask
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: taskOtherRepo.Name, Namespace: ns}, &gotOther)).To(Succeed())
		Expect(gotOther.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhaseScheduled))

		// Once Task A completes (and nodeA is freed), Task B acquires lock and schedules.
		taskA.Status.Phase = meithealv1alpha1.AgenticTaskPhaseSucceeded
		taskA.Status.Verdict = meithealv1alpha1.AgenticTaskVerdictGo
		Expect(k8sClient.Status().Update(ctx, taskA)).To(Succeed())

		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: taskB.Name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: taskB.Name, Namespace: ns}, &gotB)).To(Succeed())
		Expect(gotB.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhaseScheduled))
		cond = apimeta.FindStatusCondition(gotB.Status.Conditions, conditionTypeFileLock)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		Expect(cond.Reason).To(Equal("LockAcquired"))
	})

	It("holds overlapping task while another Dispatched Workload still owns the file during verify/review", func() {
		createReadyNode("fl-wl-node-" + suffix)

		wlA := &meithealv1alpha1.Workload{
			ObjectMeta: metav1.ObjectMeta{Name: "fl-wl-a-" + suffix, Namespace: ns},
			Spec: meithealv1alpha1.WorkloadSpec{
				Intent:        "Active workload in review",
				Repo:          "defilantech/dluth",
				CoderAgentRef: &corev1.LocalObjectReference{Name: "coder"},
			},
		}
		Expect(k8sClient.Create(ctx, wlA)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, wlA) })

		wlA.Status.Phase = meithealv1alpha1.WorkloadPhaseDispatched
		wlA.Status.ActivePlan = &meithealv1alpha1.SlicePlanSpec{
			Contract: "Update qwen3 forward pass.",
			Slices: []meithealv1alpha1.PlannedSlice{
				{Name: "model", Files: []string{"crates/dluth-model/src/qwen3.rs"}, Task: "Edit qwen3"},
			},
		}
		Expect(k8sClient.Status().Update(ctx, wlA)).To(Succeed())

		// Workload B's coder wants the same file even though Workload A has no running coder task.
		taskB := createPendingIssueFix("fl-wl-b-code-"+suffix, "fl-wl-b-"+suffix, "defilantech/dluth",
			[]string{"crates/dluth-model/src/qwen3.rs"})

		res, err := rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: taskB.Name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(requeueWaitingForFileLock))

		var gotB meithealv1alpha1.AgenticTask
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: taskB.Name, Namespace: ns}, &gotB)).To(Succeed())
		Expect(gotB.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhasePending))
		cond := apimeta.FindStatusCondition(gotB.Status.Conditions, conditionTypeFileLock)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Reason).To(Equal("WaitingFileLock"))
		Expect(cond.Message).To(ContainSubstring(wlA.Name))

		// Once Workload A reaches Completed, Workload B's coder schedules cleanly.
		wlA.Status.Phase = meithealv1alpha1.WorkloadPhaseCompleted
		Expect(k8sClient.Status().Update(ctx, wlA)).To(Succeed())

		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: taskB.Name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: taskB.Name, Namespace: ns}, &gotB)).To(Succeed())
		Expect(gotB.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhaseScheduled))
	})

	It("breaks simultaneous Pending ties deterministically without deadlock", func() {
		createReadyNode("fl-tie-node-1-" + suffix)
		createReadyNode("fl-tie-node-2-" + suffix)

		// Name ordering ensures t1 < t2 even within the same 1-second CreationTimestamp.
		t1 := createPendingIssueFix("fl-tie-1-"+suffix, "wl-tie-1-"+suffix, "defilantech/meitheal",
			[]string{"internal/controller/workload_controller.go"})
		t2 := createPendingIssueFix("fl-tie-2-"+suffix, "wl-tie-2-"+suffix, "defilantech/meitheal",
			[]string{"internal/controller/workload_controller.go"})

		// Reconcile the newer task first: must defer to the older task.
		res2, err := rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: t2.Name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())
		Expect(res2.RequeueAfter).To(Equal(requeueWaitingForFileLock))

		// Reconcile the older task: acquires lock and schedules immediately (no deadlock).
		_, err = rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: t1.Name, Namespace: ns}})
		Expect(err).NotTo(HaveOccurred())

		var got1, got2 meithealv1alpha1.AgenticTask
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: t1.Name, Namespace: ns}, &got1)).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: t2.Name, Namespace: ns}, &got2)).To(Succeed())
		Expect(got1.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhaseScheduled))
		Expect(got2.Status.Phase).To(Equal(meithealv1alpha1.AgenticTaskPhasePending))
	})
})
