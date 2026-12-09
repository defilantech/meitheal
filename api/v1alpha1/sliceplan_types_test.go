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

package v1alpha1

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation/field"
)

func validSlicePlan() *SlicePlanSpec {
	return &SlicePlanSpec{
		Contract: "Add Decision CRD with immutable human resolution.",
		SharedIdentifiers: []SharedIdentifier{
			{
				ID:           "DecisionKindPlanApproval",
				DefinedBy:    "api-types",
				ReferencedBy: []string{"webhook"},
			},
		},
		Slices: []PlannedSlice{
			{
				Name:         "api-types",
				Files:        []string{"api/v1alpha1/decision_types.go"},
				MirrorFile:   "api/v1alpha1/agentrelease_types.go",
				RequiredTest: "TestValidateDecisionAnswer",
				Task:         "Define DecisionKindPlanApproval and Decision CRD types.",
			},
			{
				Name:  "webhook",
				Files: []string{"internal/webhook/decision_webhook.go"},
				Task:  "Validate Decision creation and resolution immutability.",
			},
		},
	}
}

func TestValidateSlicePlan(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*SlicePlanSpec)
		wantErr string
	}{
		{
			name:   "valid multi-slice plan",
			mutate: func(*SlicePlanSpec) {},
		},
		{
			name: "valid single-slice plan without shared identifiers",
			mutate: func(p *SlicePlanSpec) {
				p.SharedIdentifiers = nil
				p.Slices = p.Slices[:1]
			},
		},
		{
			name:    "blank contract rejected",
			mutate:  func(p *SlicePlanSpec) { p.Contract = "   " },
			wantErr: "contract",
		},
		{
			name:    "empty slices rejected",
			mutate:  func(p *SlicePlanSpec) { p.Slices = nil },
			wantErr: "slices",
		},
		{
			name: "too many slices rejected",
			mutate: func(p *SlicePlanSpec) {
				p.SharedIdentifiers = nil
				p.Slices = make([]PlannedSlice, MaxPlannedSlices+1)
				for i := range p.Slices {
					p.Slices[i] = PlannedSlice{
						Name:  "slice-" + string(rune('a'+i)),
						Files: []string{"pkg/a.go"},
						Task:  "do work",
					}
				}
			},
			wantErr: "must have at most",
		},
		{
			name: "duplicate slice names rejected",
			mutate: func(p *SlicePlanSpec) {
				p.SharedIdentifiers = nil
				p.Slices[1].Name = p.Slices[0].Name
			},
			wantErr: "Duplicate value",
		},
		{
			name: "parent traversal in files rejected",
			mutate: func(p *SlicePlanSpec) {
				p.Slices[0].Files = []string{"../etc/passwd"}
			},
			wantErr: "traverse parent",
		},
		{
			name: "nested parent traversal in files rejected",
			mutate: func(p *SlicePlanSpec) {
				p.Slices[0].Files = []string{"api/../../secret.txt"}
			},
			wantErr: "traverse parent",
		},
		{
			name: "absolute path rejected",
			mutate: func(p *SlicePlanSpec) {
				p.Slices[0].Files = []string{"/etc/hosts"}
			},
			wantErr: "repo-relative",
		},
		{
			name: "git metadata path rejected",
			mutate: func(p *SlicePlanSpec) {
				p.Slices[0].Files = []string{".git/config"}
			},
			wantErr: ".git metadata",
		},
		{
			name: "backslash path rejected",
			mutate: func(p *SlicePlanSpec) {
				p.Slices[0].Files = []string{`api\v1alpha1\decision.go`}
			},
			wantErr: "forward slashes",
		},
		{
			name: "mirrorFile traversal rejected",
			mutate: func(p *SlicePlanSpec) {
				p.Slices[0].MirrorFile = "../outside.go"
			},
			wantErr: "mirrorFile",
		},
		{
			name: "trailing-underscore prefix pin rejected",
			mutate: func(p *SlicePlanSpec) {
				p.SharedIdentifiers[0].ID = "rocm_smi_"
			},
			wantErr: "trailing-underscore prefix",
		},
		{
			name: "unknown definedBy slice rejected",
			mutate: func(p *SlicePlanSpec) {
				p.SharedIdentifiers[0].DefinedBy = "ghost"
			},
			wantErr: "definedBy",
		},
		{
			name: "unknown referencedBy slice rejected",
			mutate: func(p *SlicePlanSpec) {
				p.SharedIdentifiers[0].ReferencedBy = []string{"ghost"}
			},
			wantErr: "referencedBy",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := validSlicePlan()
			tc.mutate(p)
			errs := ValidateSlicePlan(p, field.NewPath("spec", "planSnapshot"))
			if tc.wantErr == "" {
				if len(errs) != 0 {
					t.Fatalf("expected no errors, got %v", errs)
				}
				return
			}
			if len(errs) == 0 {
				t.Fatalf("expected error containing %q, got none", tc.wantErr)
			}
			if !strings.Contains(errs.ToAggregate().Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tc.wantErr, errs.ToAggregate().Error())
			}
		})
	}
}
