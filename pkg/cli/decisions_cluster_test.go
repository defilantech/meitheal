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

package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

func newDecisionTestClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := meithealv1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("add scheme: %v", err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

func TestListAndAnswerClusterDecision(t *testing.T) {
	ctx := context.Background()
	ns := "meitheal-system"
	t1 := metav1.NewTime(time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))
	t2 := metav1.NewTime(time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC))

	newer := &meithealv1alpha1.Decision{
		ObjectMeta: metav1.ObjectMeta{Name: "dec-newer", Namespace: ns, CreationTimestamp: t2},
		Spec: meithealv1alpha1.DecisionSpec{
			Repo:    "defilantech/dluth",
			Issue:   88,
			Stage:   "plan",
			Kind:    meithealv1alpha1.DecisionKindPlanApproval,
			Summary: "Approve 2-slice plan",
			Options: []string{"approve", "replan-neon", "abort"},
		},
		Status: meithealv1alpha1.DecisionStatus{Phase: meithealv1alpha1.DecisionPhasePending},
	}
	older := &meithealv1alpha1.Decision{
		ObjectMeta: metav1.ObjectMeta{Name: "dec-older", Namespace: ns, CreationTimestamp: t1},
		Spec: meithealv1alpha1.DecisionSpec{
			Repo:    "defilantech/meitheal",
			Issue:   42,
			Stage:   "watch",
			Kind:    meithealv1alpha1.DecisionKindOpenCodeForm,
			Summary: "Should retry keep backoff?",
		},
		Status: meithealv1alpha1.DecisionStatus{Phase: meithealv1alpha1.DecisionPhasePending},
	}
	otherNS := &meithealv1alpha1.Decision{
		ObjectMeta: metav1.ObjectMeta{Name: "dec-other", Namespace: "other", CreationTimestamp: t1},
		Spec: meithealv1alpha1.DecisionSpec{
			Stage:   "plan",
			Kind:    meithealv1alpha1.DecisionKindEscalate,
			Summary: "Different namespace",
		},
	}

	c := newDecisionTestClient(t, newer, older, otherNS)

	got, err := ListClusterDecisions(ctx, c, ns)
	if err != nil {
		t.Fatalf("ListClusterDecisions: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 decisions in %s, got %d", ns, len(got))
	}
	if got[0].Name != "dec-older" || got[1].Name != "dec-newer" {
		t.Fatalf("expected oldest-first ordering [dec-older, dec-newer], got [%s, %s]", got[0].Name, got[1].Name)
	}

	var buf bytes.Buffer
	renderClusterDecisions(&buf, got)
	rendered := buf.String()
	wantCols := []string{
		"NAME", "dec-older", "dec-newer", "defilantech/dluth", "approve|replan-neon|abort", "any",
	}
	for _, want := range wantCols {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered table missing %q:\n%s", want, rendered)
		}
	}

	// Unlisted option must be rejected before patching.
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	err = AnswerClusterDecision(ctx, c, ns, "dec-newer", "ship-it", "", "chris", now)
	if !errors.Is(err, meithealv1alpha1.ErrDecisionAnswerNotOffered) {
		t.Fatalf("expected ErrDecisionAnswerNotOffered, got %v", err)
	}

	// Valid answer patches spec.resolution.
	if err := AnswerClusterDecision(ctx, c, ns, "dec-newer", "approve", "looks clean", "chris", now); err != nil {
		t.Fatalf("AnswerClusterDecision: %v", err)
	}
	var updated meithealv1alpha1.Decision
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: "dec-newer"}, &updated); err != nil {
		t.Fatalf("get updated decision: %v", err)
	}
	if updated.Spec.Resolution == nil {
		t.Fatalf("expected Resolution to be persisted")
	}
	if updated.Spec.Resolution.Answer != "approve" ||
		updated.Spec.Resolution.Note != "looks clean" ||
		updated.Spec.Resolution.AnsweredBy != "chris" {
		t.Fatalf("unexpected resolution persisted: %+v", updated.Spec.Resolution)
	}
	if updated.Spec.Resolution.AnsweredAt == nil || !updated.Spec.Resolution.AnsweredAt.Time.Equal(now) {
		t.Fatalf("expected AnsweredAt %v, got %v", now, updated.Spec.Resolution.AnsweredAt)
	}

	// Re-answering an already-answered Decision must fail.
	err = AnswerClusterDecision(ctx, c, ns, "dec-newer", "abort", "", "chris", now)
	if err == nil || !strings.Contains(err.Error(), "already answered") {
		t.Fatalf("expected already-answered error, got %v", err)
	}
}
