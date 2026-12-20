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
	"fmt"
	"strings"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/agent/githubpr"
)

const maxPRTemplatePromptBytes = 4096

// appendPRDescriptionGuidance instructs issue-fix coders to author a complete,
// diff-grounded PR description in submit_result's extra.prBody (and optional
// extra.prTitle), automatically embedding the target repository's PR template
// discovered via githubpr.FindTemplate(workspace) when present.
func appendPRDescriptionGuidance(userPrompt, workspace string, task *meithealv1alpha1.AgenticTask) string {
	if task == nil || task.Spec.Kind != meithealv1alpha1.AgenticTaskKindIssueFix {
		return userPrompt
	}

	var b strings.Builder
	b.WriteString(strings.TrimRight(userPrompt, "\n"))
	b.WriteString("\n\n## Pull Request Description\n\n")
	b.WriteString("When calling `submit_result` with `verdict: \"GO\"`, populate:\n")
	b.WriteString("- `extra.prTitle`: a concise PR title matching the repository's convention " +
		"(typically a conventional commit title such as `feat(scope): ...` or `fix(scope): ...`, " +
		"matching your commit subject).\n")

	tmpl := strings.TrimSpace(githubpr.FindTemplate(workspace))
	if tmpl != "" {
		if len(tmpl) > maxPRTemplatePromptBytes {
			tmpl = strings.TrimSpace(tmpl[:maxPRTemplatePromptBytes]) + "\n..."
		}
		b.WriteString("- `extra.prBody`: a complete, ready-to-review PR description following this " +
			"repository's PR template below. Replace every HTML comment placeholder with concrete " +
			"details grounded in your diff and test runs, and only check checklist items you actually verified.\n\n")
		fmt.Fprintf(&b, "Repository PR template:\n```markdown\n%s\n```\n", tmpl)
	} else {
		b.WriteString("- `extra.prBody`: a complete, diff-grounded PR description with " +
			"`## What`, `## Why`, `## How`, and `## Verification` sections.\n")
	}

	return b.String()
}

// sanitizePRTitle normalizes a candidate PR title to a single clean line.
func sanitizePRTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if nl := strings.IndexAny(s, "\r\n"); nl >= 0 {
		s = strings.TrimSpace(s[:nl])
	}
	return s
}
