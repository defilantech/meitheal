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

package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

func TestParsePlannerOutput(t *testing.T) {
	tests := []struct {
		name            string
		raw             string
		wantSlices      int
		wantUnsliceable string
		wantErr         string
	}{
		{
			name: "snake_case YAML with think block and fence",
			raw: "<think>checking files</think>\n```yaml\n" +
				"contract: |\n" +
				"  Add Decision CRD and webhook.\n" +
				"shared_identifiers:\n" +
				"  - id: DecisionKindPlanApproval\n" +
				"    defined_by: api\n" +
				"    referenced_by: [webhook]\n" +
				"slices:\n" +
				"  - name: api\n" +
				"    files: [api/v1alpha1/decision_types.go]\n" +
				"    mirror_file: api/v1alpha1/agentrelease_types.go\n" +
				"    required_test: TestValidateDecisionAnswer\n" +
				"    task: Define DecisionKindPlanApproval.\n" +
				"  - name: webhook\n" +
				"    files: [internal/webhook/decision_webhook.go]\n" +
				"    task: Validate DecisionKindPlanApproval.\n" +
				"```",
			wantSlices: 2,
		},
		{
			name: "camelCase single-slice YAML with preamble",
			raw: "Here is the plan:\ncontract: Fix shape check.\nslices:\n" +
				"  - name: core\n" +
				"    files: [crates/dluth-core/src/lib.rs]\n" +
				"    requiredTest: test_shape_guard\n" +
				"    task: Guard mismatched tensor dims.\n",
			wantSlices: 1,
		},
		{
			name:            "UNSLICEABLE refusal surfaced cleanly",
			raw:             "UNSLICEABLE: requires live GB10 CUDA kernel benchmark",
			wantUnsliceable: "requires live GB10 CUDA kernel benchmark",
		},
		{
			name: "path traversal rejected",
			raw: "contract: bad\nslices:\n" +
				"  - name: evil\n" +
				"    files: [../etc/passwd]\n" +
				"    task: read secrets\n",
			wantErr: "traverse parent",
		},
		{
			name: "trailing underscore pin rejected",
			raw: "contract: bad pin\nshared_identifiers:\n" +
				"  - id: rocm_smi_\n" +
				"    defined_by: a\n" +
				"slices:\n" +
				"  - name: a\n" +
				"    files: [pkg/a.go]\n" +
				"    task: emit metric\n",
			wantErr: "trailing-underscore prefix",
		},
		{
			name:    "empty output rejected",
			raw:     "   ",
			wantErr: "empty",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spec, unsliceable, err := ParsePlannerOutput(tc.raw)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantUnsliceable != "" {
				if unsliceable != tc.wantUnsliceable {
					t.Fatalf("expected unsliceable %q, got %q", tc.wantUnsliceable, unsliceable)
				}
				return
			}
			if spec == nil || len(spec.Slices) != tc.wantSlices {
				t.Fatalf("expected %d slices, got %+v", tc.wantSlices, spec)
			}
		})
	}
}

func TestFinalizePlanTaskResult(t *testing.T) {
	exec := &NativeAgentLoopExecutor{}

	t.Run("valid YAML summary emits GO with slicePlan", func(t *testing.T) {
		loopRes := &LoopResult{
			Turns: 4,
			Terminal: &ToolResult{
				Verdict: "GO",
				Summary: "contract: Fix bug.\nslices:\n  - name: fix\n    files: [pkg/a.go]\n    task: Fix it.\n",
			},
		}
		res := exec.finalizePlanTaskResult(
			time.Now(), corev1.ObjectReference{Name: "cm-1"}, loopRes, meithealv1alpha1.AgenticTaskVerdictGo,
		)
		if res.Verdict != meithealv1alpha1.AgenticTaskVerdictGo {
			t.Fatalf("expected GO, got %s (%s)", res.Verdict, res.Summary)
		}
		if _, ok := res.Extra[planExtraKeySlicePlan].(meithealv1alpha1.SlicePlanSpec); !ok {
			t.Fatalf("expected SlicePlanSpec in extra.slicePlan, got %#v", res.Extra[planExtraKeySlicePlan])
		}
	})

	t.Run("UNSLICEABLE emits NO-GO with unsliceableReason", func(t *testing.T) {
		loopRes := &LoopResult{
			Turns: 2,
			Terminal: &ToolResult{
				Verdict: "NO-GO",
				Summary: "UNSLICEABLE: needs hardware measurement",
			},
		}
		res := exec.finalizePlanTaskResult(
			time.Now(), corev1.ObjectReference{Name: "cm-2"}, loopRes, meithealv1alpha1.AgenticTaskVerdictNoGo,
		)
		if res.Verdict != meithealv1alpha1.AgenticTaskVerdictNoGo {
			t.Fatalf("expected NO-GO, got %s", res.Verdict)
		}
		if got := res.Extra[planExtraKeyUnsliceable]; got != "needs hardware measurement" {
			t.Fatalf("unexpected unsliceableReason: %#v", got)
		}
	})

	t.Run("invalid traversal plan demotes GO to INCOMPLETE with planValidationError", func(t *testing.T) {
		loopRes := &LoopResult{
			Turns: 3,
			Terminal: &ToolResult{
				Verdict: "GO",
				Summary: "contract: Bad.\nslices:\n  - name: bad\n    files: [.git/config]\n    task: Bad.\n",
			},
		}
		res := exec.finalizePlanTaskResult(
			time.Now(), corev1.ObjectReference{Name: "cm-3"}, loopRes, meithealv1alpha1.AgenticTaskVerdictGo,
		)
		if res.Verdict != meithealv1alpha1.AgenticTaskVerdictIncomplete {
			t.Fatalf("expected INCOMPLETE, got %s", res.Verdict)
		}
		errMsg, _ := res.Extra[planExtraKeyValidationError].(string)
		if !strings.Contains(errMsg, ".git metadata") {
			t.Fatalf("expected .git metadata validation error, got %q", errMsg)
		}
	})

	t.Run("long YAML plan truncated in Summary still parses from RawSummary", func(t *testing.T) {
		longPlan := "contract: |\n  " + strings.Repeat("Shared semantics and decisions. ", 15) +
			"\nslices:\n  - name: policy-manifests\n    files:\n" +
			"      - policies/sigstore/a.yaml\n    required_test: TestPolicy\n    task: Create manifests.\n"
		loopRes := &LoopResult{
			Turns: 12,
			Terminal: &ToolResult{
				Verdict:    "GO",
				Summary:    longPlan[:250] + " …",
				RawSummary: longPlan,
			},
		}
		res := exec.finalizePlanTaskResult(
			time.Now(), corev1.ObjectReference{Name: "cm-4"}, loopRes, meithealv1alpha1.AgenticTaskVerdictGo,
		)
		if res.Verdict != meithealv1alpha1.AgenticTaskVerdictGo {
			t.Fatalf("expected GO, got %s (%s)", res.Verdict, res.Summary)
		}
		sp, ok := res.Extra[planExtraKeySlicePlan].(meithealv1alpha1.SlicePlanSpec)
		if !ok || len(sp.Slices) != 1 || sp.Slices[0].Name != "policy-manifests" {
			t.Fatalf("expected 1 parsed slice from RawSummary, got %#v", res.Extra[planExtraKeySlicePlan])
		}
	})
}

func TestMakePlannerYAMLVerifier(t *testing.T) {
	v := makePlannerYAMLVerifier(logr.Discard())

	// Malformed inline text after block scalar `|` must fail in-loop with actionable feedback.
	bad := &ToolResult{
		Verdict: "GO",
		Summary: "contract: | inline text after pipe\nslices:\n  - name: s1\n    files: [a.go]\n    task: do it\n",
	}
	pass, fb, err := v(context.Background(), bad, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pass {
		t.Fatalf("expected malformed YAML to be rejected in-loop")
	}
	if !strings.Contains(fb, "block scalar") || !strings.Contains(fb, "parse planner YAML") {
		t.Fatalf("expected actionable YAML feedback, got:\n%s", fb)
	}

	// Valid YAML passes immediately.
	good := &ToolResult{
		Verdict: "GO",
		Summary: "contract: |\n  wire power headroom\nslices:\n  - name: s1\n" +
			"    files:\n      - a.go\n    task: |\n      implement it\n",
	}
	pass, fb, err = v(context.Background(), good, nil)
	if err != nil || !pass || fb != "" {
		t.Fatalf("expected valid YAML to pass, got pass=%v fb=%q err=%v", pass, fb, err)
	}

	// Long valid YAML truncated in Summary (>280 bytes) must validate RawSummary and pass.
	longPlan := "contract: |\n  " + strings.Repeat("Shared semantics and pre-made decisions. ", 15) +
		"\nslices:\n  - name: crd-readme\n    files:\n      - README.md\n    task: Update README.\n"
	truncated := &ToolResult{
		Verdict:    "GO",
		Summary:    longPlan[:250] + " …",
		RawSummary: longPlan,
	}
	pass, fb, err = v(context.Background(), truncated, nil)
	if err != nil || !pass || fb != "" {
		t.Fatalf("expected long YAML in RawSummary to pass despite truncated Summary, "+
			"got pass=%v fb=%q err=%v", pass, fb, err)
	}

	// Structured extra.slicePlan passes even when Summary is plain prose.
	structured := &ToolResult{
		Verdict: "GO",
		Summary: "planned 1 slice",
		Extra: map[string]any{
			planExtraKeySlicePlan: map[string]any{
				"contract": "Update README",
				"slices": []map[string]any{
					{"name": "docs", "files": []string{"README.md"}, "task": "Add headroom section"},
				},
			},
		},
	}
	pass, fb, err = v(context.Background(), structured, nil)
	if err != nil || !pass || fb != "" {
		t.Fatalf("expected structured extra.slicePlan to pass, got pass=%v fb=%q err=%v", pass, fb, err)
	}
}

func TestProgressConfigDisablesEditFreeStreakForReadOnlyAgents(t *testing.T) {
	for _, role := range []meithealv1alpha1.AgentRole{
		meithealv1alpha1.AgentRolePlanner,
		meithealv1alpha1.AgentRoleReviewer,
		meithealv1alpha1.AgentRoleProductManager,
		meithealv1alpha1.AgentRoleResearcher,
		meithealv1alpha1.AgentRoleQA,
	} {
		ag := &meithealv1alpha1.Agent{Spec: meithealv1alpha1.AgentSpec{Role: role}}
		cfg := progressConfigFromAgent(ag)
		if cfg.EditFreeTurnsLimit != 0 {
			t.Errorf("role %q must disable EditFreeTurnsLimit, got %d", role, cfg.EditFreeTurnsLimit)
		}
	}

	// A coder agent with write_file keeps EditFreeTurnsLimit active.
	coder := &meithealv1alpha1.Agent{
		Spec: meithealv1alpha1.AgentSpec{
			Role:  meithealv1alpha1.AgentRoleCoder,
			Tools: []string{"read_file", "write_file", "bash", "submit_result"},
		},
	}
	if cfg := progressConfigFromAgent(coder); cfg.EditFreeTurnsLimit == 0 {
		t.Errorf("coder with write_file must retain non-zero EditFreeTurnsLimit")
	}
}
