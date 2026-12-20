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
	"os"
	"path/filepath"
	"strings"
	"testing"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

func TestAppendPRDescriptionGuidance_EmbedsRepoTemplate(t *testing.T) {
	ws := t.TempDir()
	tmplDir := filepath.Join(ws, ".github")
	if err := os.MkdirAll(tmplDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tmpl := "## What\n\n<!-- describe -->\n\n## Why\n\n## How\n\n## Checklist\n- [ ] Tests\n"
	if err := os.WriteFile(filepath.Join(tmplDir, "PULL_REQUEST_TEMPLATE.md"), []byte(tmpl), 0o644); err != nil {
		t.Fatal(err)
	}

	task := &meithealv1alpha1.AgenticTask{
		Spec: meithealv1alpha1.AgenticTaskSpec{Kind: meithealv1alpha1.AgenticTaskKindIssueFix},
	}
	got := appendPRDescriptionGuidance("Base prompt.", ws, task)
	for _, want := range []string{
		"## Pull Request Description",
		"extra.prTitle",
		"extra.prBody",
		"Repository PR template:",
		"## What",
		"## Checklist",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in prompt:\n%s", want, got)
		}
	}
}

func TestAppendPRDescriptionGuidance_DefaultStructureWithoutTemplate(t *testing.T) {
	ws := t.TempDir()
	task := &meithealv1alpha1.AgenticTask{
		Spec: meithealv1alpha1.AgenticTaskSpec{Kind: meithealv1alpha1.AgenticTaskKindIssueFix},
	}
	got := appendPRDescriptionGuidance("Base prompt.", ws, task)
	if strings.Contains(got, "Repository PR template:") {
		t.Fatalf("unexpected template block when workspace has no template:\n%s", got)
	}
	for _, want := range []string{"## What", "## Why", "## How", "## Verification"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing default heading guidance %q:\n%s", want, got)
		}
	}
}

func TestAppendPRDescriptionGuidance_SkipsNonCoderTasks(t *testing.T) {
	ws := t.TempDir()
	for _, kind := range []meithealv1alpha1.AgenticTaskKind{
		meithealv1alpha1.AgenticTaskKindReview,
		meithealv1alpha1.AgenticTaskKindPlan,
	} {
		task := &meithealv1alpha1.AgenticTask{Spec: meithealv1alpha1.AgenticTaskSpec{Kind: kind}}
		if got := appendPRDescriptionGuidance("Base prompt.", ws, task); got != "Base prompt." {
			t.Fatalf("expected unchanged prompt for kind %s, got:\n%s", kind, got)
		}
	}
}

func TestBuildUserPrompt_IssueFix_ZeroIssueOmitsFixesZero(t *testing.T) {
	task := &meithealv1alpha1.AgenticTask{
		Spec: meithealv1alpha1.AgenticTaskSpec{
			Kind: meithealv1alpha1.AgenticTaskKindIssueFix,
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:   "defilantech/infercost",
				Issue:  0,
				Prompt: "Implement story-4.",
			},
		},
	}
	got := buildUserPrompt(task)
	if strings.Contains(got, "issue #0") || strings.Contains(got, "Fixes #0") {
		t.Fatalf("issue-fix prompt with Issue=0 must not emit #0:\n%s", got)
	}
	if !strings.Contains(got, "repository defilantech/infercost") {
		t.Fatalf("missing repo name in prompt:\n%s", got)
	}
}
