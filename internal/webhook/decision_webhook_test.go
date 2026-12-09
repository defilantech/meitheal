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

package webhook

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

func validDecision() *meithealv1alpha1.Decision {
	return &meithealv1alpha1.Decision{
		ObjectMeta: metav1.ObjectMeta{Name: "dec-1", Namespace: "meitheal-system"},
		Spec: meithealv1alpha1.DecisionSpec{
			Repo:    "defilantech/meitheal",
			Issue:   42,
			Stage:   "plan",
			Kind:    meithealv1alpha1.DecisionKindPlanApproval,
			Summary: "Approve 2-slice plan for issue #42",
			Options: []string{"approve", "replan-neon", "abort"},
			PlanSnapshot: &meithealv1alpha1.SlicePlanSpec{
				Contract: "Keep resolution immutable.",
				Slices: []meithealv1alpha1.PlannedSlice{
					{
						Name:  "api",
						Files: []string{"api/v1alpha1/decision_types.go"},
						Task:  "Add Decision types.",
					},
				},
			},
		},
	}
}

func TestDecisionValidator_ValidateCreate(t *testing.T) {
	v := &DecisionValidator{}
	ctx := context.Background()

	tests := []struct {
		name    string
		mutate  func(*meithealv1alpha1.Decision)
		wantErr string
	}{
		{
			name:   "valid pending decision accepted",
			mutate: func(*meithealv1alpha1.Decision) {},
		},
		{
			name: "pre-populated resolution forbidden on create",
			mutate: func(d *meithealv1alpha1.Decision) {
				d.Spec.Resolution = &meithealv1alpha1.DecisionResolution{Answer: "approve"}
			},
			wantErr: "resolution cannot be set on create",
		},
		{
			name: "blank stage rejected",
			mutate: func(d *meithealv1alpha1.Decision) {
				d.Spec.Stage = "  "
			},
			wantErr: "stage must not be blank",
		},
		{
			name: "blank summary rejected",
			mutate: func(d *meithealv1alpha1.Decision) {
				d.Spec.Summary = ""
			},
			wantErr: "summary must not be blank",
		},
		{
			name: "plan snapshot with path traversal rejected",
			mutate: func(d *meithealv1alpha1.Decision) {
				d.Spec.PlanSnapshot.Slices[0].Files = []string{"../etc/passwd"}
			},
			wantErr: "traverse parent",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := validDecision()
			tc.mutate(d)
			_, err := v.ValidateCreate(ctx, d)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}

func TestDecisionValidator_ValidateUpdate(t *testing.T) {
	v := &DecisionValidator{}
	ctx := context.Background()

	tests := []struct {
		name      string
		mutateOld func(*meithealv1alpha1.Decision)
		mutateNew func(*meithealv1alpha1.Decision)
		wantErr   string
	}{
		{
			name:      "metadata-only update skips spec validation",
			mutateOld: func(d *meithealv1alpha1.Decision) { d.Spec.Summary = "" },
			mutateNew: func(d *meithealv1alpha1.Decision) {
				d.Spec.Summary = ""
				d.Labels = map[string]string{"a": "b"}
			},
		},
		{
			name:      "valid human answer accepted",
			mutateOld: func(*meithealv1alpha1.Decision) {},
			mutateNew: func(d *meithealv1alpha1.Decision) {
				d.Spec.Resolution = &meithealv1alpha1.DecisionResolution{
					Answer:     "approve",
					AnsweredBy: "chris",
				}
			},
		},
		{
			name: "decide free-text answer accepted when decide offered",
			mutateOld: func(d *meithealv1alpha1.Decision) {
				d.Spec.Kind = meithealv1alpha1.DecisionKindNeedsDecision
				d.Spec.Options = []string{"decide", "drop"}
			},
			mutateNew: func(d *meithealv1alpha1.Decision) {
				d.Spec.Kind = meithealv1alpha1.DecisionKindNeedsDecision
				d.Spec.Options = []string{"decide", "drop"}
				d.Spec.Resolution = &meithealv1alpha1.DecisionResolution{
					Answer: "decide: keep fail-closed default",
				}
			},
		},
		{
			name:      "answer not in options rejected",
			mutateOld: func(*meithealv1alpha1.Decision) {},
			mutateNew: func(d *meithealv1alpha1.Decision) {
				d.Spec.Resolution = &meithealv1alpha1.DecisionResolution{Answer: "ship-it"}
			},
			wantErr: "answer not offered",
		},
		{
			name:      "editedPlan with traversal rejected",
			mutateOld: func(*meithealv1alpha1.Decision) {},
			mutateNew: func(d *meithealv1alpha1.Decision) {
				d.Spec.Resolution = &meithealv1alpha1.DecisionResolution{
					Answer: "approve",
					EditedPlan: &meithealv1alpha1.SlicePlanSpec{
						Contract: "bad edit",
						Slices: []meithealv1alpha1.PlannedSlice{
							{Name: "s1", Files: []string{".git/HEAD"}, Task: "oops"},
						},
					},
				}
			},
			wantErr: ".git metadata",
		},
		{
			name: "mutating existing resolution forbidden",
			mutateOld: func(d *meithealv1alpha1.Decision) {
				d.Spec.Resolution = &meithealv1alpha1.DecisionResolution{Answer: "approve"}
			},
			mutateNew: func(d *meithealv1alpha1.Decision) {
				d.Spec.Resolution = &meithealv1alpha1.DecisionResolution{Answer: "abort"}
			},
			wantErr: "resolution is immutable once answered",
		},
		{
			name: "clearing existing resolution forbidden",
			mutateOld: func(d *meithealv1alpha1.Decision) {
				d.Spec.Resolution = &meithealv1alpha1.DecisionResolution{Answer: "approve"}
			},
			mutateNew: func(d *meithealv1alpha1.Decision) {
				d.Spec.Resolution = nil
			},
			wantErr: "resolution is immutable once answered",
		},
		{
			name:      "mutating kind rejected",
			mutateOld: func(*meithealv1alpha1.Decision) {},
			mutateNew: func(d *meithealv1alpha1.Decision) {
				d.Spec.Kind = meithealv1alpha1.DecisionKindEscalate
			},
			wantErr: "kind is immutable",
		},
		{
			name:      "mutating stage rejected",
			mutateOld: func(*meithealv1alpha1.Decision) {},
			mutateNew: func(d *meithealv1alpha1.Decision) {
				d.Spec.Stage = "review"
			},
			wantErr: "stage is immutable",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldD := validDecision()
			newD := validDecision()
			tc.mutateOld(oldD)
			tc.mutateNew(newD)
			_, err := v.ValidateUpdate(ctx, oldD, newD)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}
