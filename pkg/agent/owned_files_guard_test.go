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

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/agent/oai"
)

func TestOwnedFilesGate_BlocksOutOfScopeBuildTampering(t *testing.T) {
	stubRunner := func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, error) {
		if len(args) >= 1 && args[0] == "diff" {
			return "api/v1alpha1/costprofile_types_test.go\nMakefile\n.custom-gcl.yml\n", nil
		}
		return "", nil
	}

	calledBase := false
	base := func(_ context.Context, _ *ToolResult, _ []oai.Message) (bool, string, error) {
		calledBase = true
		return true, "", nil
	}

	v := wrapOwnedFilesGate(
		base,
		"/tmp/ws",
		"abc123",
		[]string{"api/v1alpha1/costprofile_types_test.go"},
		stubRunner,
	)

	pass, fb, err := v(context.Background(), &ToolResult{Verdict: "GO"}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pass {
		t.Fatalf("expected gate failure on out-of-scope Makefile/.custom-gcl.yml edits")
	}
	if calledBase {
		t.Errorf("base gate should not run when ownedFiles check already failed")
	}
	for _, want := range []string{"Makefile", ".custom-gcl.yml", "owned-files"} {
		if !strings.Contains(fb, want) {
			t.Errorf("feedback missing %q:\n%s", want, fb)
		}
	}
}

func TestOwnedFilesGate_AllowsOwnedPathsAndGeneratedCRDs(t *testing.T) {
	stubRunner := func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, error) {
		if len(args) >= 1 && args[0] == "diff" {
			return strings.Join([]string{
				"api/v1alpha1/costprofile_types.go",
				"api/v1alpha1/zz_generated.deepcopy.go",
				"config/crd/bases/finops.infercost.ai_costprofiles.yaml",
				"charts/infercost/templates/crds/costprofiles.yaml",
				"go.mod",
			}, "\n"), nil
		}
		return "api/v1alpha1/costprofile_types_test.go\n", nil
	}

	calledBase := false
	base := func(_ context.Context, _ *ToolResult, _ []oai.Message) (bool, string, error) {
		calledBase = true
		return true, "", nil
	}

	v := wrapOwnedFilesGate(base, "/tmp/ws", "abc123", []string{"api/v1alpha1/"}, stubRunner)
	pass, fb, err := v(context.Background(), &ToolResult{Verdict: "GO"}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !pass || !calledBase {
		t.Fatalf("expected owned + generated CRD paths to pass; pass=%v calledBase=%v fb=%s", pass, calledBase, fb)
	}
}

func TestGateFailedTargetBranch_ProtectsOpenPRBranchOnRebase(t *testing.T) {
	freshTask := &meithealv1alpha1.AgenticTask{
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Payload: meithealv1alpha1.AgenticTaskPayload{
				BranchStrategy: meithealv1alpha1.BranchStrategyReset,
			},
		},
	}
	if got := gateFailedTargetBranch(freshTask, "meitheal/story-1"); got != "meitheal/story-1" {
		t.Errorf("fresh branch = %q, want meitheal/story-1", got)
	}

	reviseTask := &meithealv1alpha1.AgenticTask{
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Payload: meithealv1alpha1.AgenticTaskPayload{
				BranchStrategy:   meithealv1alpha1.BranchStrategyRebase,
				ReviseFromBranch: "meitheal/story-1",
			},
		},
	}
	if got := gateFailedTargetBranch(reviseTask, "meitheal/story-1"); got != "meitheal-wip/story-1" {
		t.Errorf("revise branch = %q, want meitheal-wip/story-1", got)
	}

	if msg := formatGateFailedCommitMessage(0); strings.Contains(msg, "#0") {
		t.Errorf("issue=0 WIP message must not contain #0: %q", msg)
	}
	if msg := formatGateFailedCommitMessage(109); !strings.Contains(msg, "Refs #109") {
		t.Errorf("issue=109 WIP message missing Refs #109: %q", msg)
	}
}
