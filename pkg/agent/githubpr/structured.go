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

package githubpr

import (
	"fmt"
	"regexp"
	"strings"
)

func mentionsIssue(text string, issue int32) bool {
	if issue <= 0 {
		return false
	}
	re := regexp.MustCompile(fmt.Sprintf(`#%d(\D|$)`, issue))
	return re.MatchString(text)
}

// StructuredPRSlice describes one planned slice for deterministic PR body rendering.
type StructuredPRSlice struct {
	Name         string
	Files        []string
	RequiredTest string
}

// StructuredPRInput supplies deterministic metadata from a Workload's approved
// SlicePlanSpec and review result so Meitheal can open clean PRs without
// prepending raw unfilled repository PR templates or relying on coder-supplied
// prBody prose.
type StructuredPRInput struct {
	Contract      string
	Why           string
	How           string
	Slices        []StructuredPRSlice
	ReviewSummary string
	Verification  string
	Issue         int32
	Workload      string
	PlannerModel  string
}

// StructuredPRBody renders a clean, template-free PR description with exact
// single Fixes #<N> linking and AI-assistance provenance.
func StructuredPRBody(in StructuredPRInput) string {
	var b strings.Builder

	b.WriteString("## What\n\n")
	if c := strings.TrimSpace(in.Contract); c != "" {
		b.WriteString(c)
		b.WriteString("\n\n")
	}

	if why := strings.TrimSpace(in.Why); why != "" {
		b.WriteString("## Why\n\n")
		b.WriteString(why)
		b.WriteString("\n\n")
	}

	if how := strings.TrimSpace(in.How); how != "" {
		b.WriteString("## How\n\n")
		b.WriteString(how)
		b.WriteString("\n\n")
	}

	if len(in.Slices) > 0 {
		b.WriteString("## Slices & Files\n\n")
		for _, s := range in.Slices {
			quoted := make([]string, 0, len(s.Files))
			for _, f := range s.Files {
				quoted = append(quoted, "`"+f+"`")
			}
			fmt.Fprintf(&b, "- **%s**: %s", s.Name, strings.Join(quoted, ", "))
			if t := strings.TrimSpace(s.RequiredTest); t != "" {
				fmt.Fprintf(&b, " (test: `%s`)", t)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	if rev := strings.TrimSpace(in.ReviewSummary); rev != "" {
		b.WriteString("## Review\n\n")
		b.WriteString(rev)
		b.WriteString("\n\n")
	}

	if ver := strings.TrimSpace(in.Verification); ver != "" {
		b.WriteString("## Verification\n\n")
		b.WriteString(ver)
		b.WriteString("\n\n")
	}

	// Emit at most one Fixes #<N> line (never duplicating an existing reference).
	bodySoFar := b.String()
	if in.Issue > 0 && !mentionsIssue(bodySoFar, in.Issue) {
		fmt.Fprintf(&b, "Fixes #%d\n\n", in.Issue)
	}

	if m := strings.TrimSpace(in.PlannerModel); m != "" {
		fmt.Fprintf(&b, "Assisted-by: Meitheal (workload `%s`, planner `%s`).", in.Workload, m)
	} else {
		fmt.Fprintf(&b, "Assisted-by: Meitheal (workload `%s`).", in.Workload)
	}
	return b.String()
}
