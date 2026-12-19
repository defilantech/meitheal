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
	"fmt"
	"path"
	"sort"
	"strings"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/agent/oai"
)

// wrapOwnedFilesGate wraps a coder TerminalVerifier so any GO verdict whose
// workspace contains edits outside spec.payload.ownedFiles fails fast with
// actionable feedback before committing or pushing.
//
// When ownedFiles is empty (unscoped tasks), base is returned unchanged.
func wrapOwnedFilesGate(
	base TerminalVerifier,
	workspace, baseSHA string,
	ownedFiles []string,
	run commandRunner,
) TerminalVerifier {
	if len(ownedFiles) == 0 {
		return base
	}
	return func(ctx context.Context, terminal *ToolResult, history []oai.Message) (bool, string, error) {
		if terminal != nil {
			if v, _ := normalizeModelVerdict(terminal.Verdict); v == meithealv1alpha1.AgenticTaskVerdictGo {
				violations := checkOwnedFilesScope(ctx, workspace, baseSHA, ownedFiles, run)
				if len(violations) > 0 {
					return false, formatOwnedFilesFeedback(violations, ownedFiles), nil
				}
			}
		}
		if base == nil {
			return true, "", nil
		}
		return base(ctx, terminal, history)
	}
}

// checkOwnedFilesScope inspects modified and untracked files in workspace
// (relative to baseSHA when set, plus working-tree changes) and returns any
// sorted paths that fall outside ownedFiles (and allowed generated companions).
func checkOwnedFilesScope(
	ctx context.Context,
	workspace, baseSHA string,
	ownedFiles []string,
	run commandRunner,
) []string {
	if len(ownedFiles) == 0 || run == nil {
		return nil
	}
	changed := map[string]struct{}{}
	addLines := func(out string) {
		for _, line := range strings.Split(out, "\n") {
			p := normalizeRelPath(line)
			if p != "" {
				changed[p] = struct{}{}
			}
		}
	}

	diffRef := "HEAD"
	if strings.TrimSpace(baseSHA) != "" {
		diffRef = strings.TrimSpace(baseSHA)
	}
	if out, err := run(ctx, workspace, nil, "git", "diff", "--name-only", diffRef); err == nil {
		addLines(out)
	}
	if out, err := run(ctx, workspace, nil, "git", "ls-files", "--others", "--exclude-standard"); err == nil {
		addLines(out)
	}

	allowGoCompanions := ownedFilesIncludeGo(ownedFiles)
	allowAPICompanions := ownedFilesIncludeAPI(ownedFiles)

	var violations []string
	for p := range changed {
		if pathAllowedByOwnedFiles(p, ownedFiles, allowGoCompanions, allowAPICompanions) {
			continue
		}
		violations = append(violations, p)
	}
	sort.Strings(violations)
	return violations
}

func normalizeRelPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "./")
	s = strings.ReplaceAll(s, "\\", "/")
	return path.Clean(s)
}

func ownedFilesIncludeGo(ownedFiles []string) bool {
	for _, raw := range ownedFiles {
		trimmed := strings.TrimSpace(raw)
		if strings.HasSuffix(trimmed, ".go") || strings.HasSuffix(trimmed, "/") ||
			strings.HasPrefix(trimmed, "api/") || strings.HasPrefix(trimmed, "pkg/") ||
			strings.HasPrefix(trimmed, "internal/") || strings.HasPrefix(trimmed, "cmd/") {
			return true
		}
	}
	return false
}

func ownedFilesIncludeAPI(ownedFiles []string) bool {
	for _, raw := range ownedFiles {
		trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "./")
		if strings.HasPrefix(trimmed, "api/") || strings.Contains(trimmed, "/api/") {
			return true
		}
	}
	return false
}

func pathAllowedByOwnedFiles(p string, ownedFiles []string, allowGoCompanions, allowAPICompanions bool) bool {
	for _, raw := range ownedFiles {
		trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "./")
		trimmed = strings.ReplaceAll(trimmed, "\\", "/")
		if trimmed == "" {
			continue
		}
		if strings.HasSuffix(trimmed, "/") {
			if strings.HasPrefix(p, trimmed) {
				return true
			}
			continue
		}
		if p == path.Clean(trimmed) {
			return true
		}
	}
	if allowGoCompanions && (p == "go.mod" || p == "go.sum") {
		return true
	}
	if allowAPICompanions {
		base := path.Base(p)
		if strings.HasPrefix(base, "zz_generated.") && strings.HasSuffix(base, ".go") {
			return true
		}
		if strings.HasPrefix(p, "config/crd/bases/") && strings.HasSuffix(p, ".yaml") {
			return true
		}
		if strings.HasPrefix(p, "charts/") && strings.Contains(p, "/templates/crds/") && strings.HasSuffix(p, ".yaml") {
			return true
		}
	}
	return false
}

func formatOwnedFilesFeedback(violations, ownedFiles []string) string {
	var b strings.Builder
	b.WriteString("The verification gate failed. Fix the issues below and resubmit.\n\n")
	b.WriteString("## owned-files: out-of-scope file modifications detected\n")
	b.WriteString("The following files are outside spec.payload.ownedFiles and MUST be reverted before submitting GO:\n")
	for _, v := range violations {
		fmt.Fprintf(&b, "- %s\n", v)
	}
	b.WriteString("\nAllowed ownedFiles:\n")
	for _, o := range ownedFiles {
		fmt.Fprintf(&b, "- %s\n", o)
	}
	b.WriteString("\nRevert the out-of-scope files (e.g. `git checkout -- <file>` or remove untracked files) ")
	b.WriteString("and do not modify build/CI/lint configuration ")
	b.WriteString("(Makefile, .custom-gcl.yml, workflows) outside your slice.\n")
	return b.String()
}

// gateFailedTargetBranch returns the remote branch used by
// maybePreserveGateFailedBranch. When a task is revising an existing branch
// (BranchStrategyRebase or ReviseFromBranch set), failed-gate WIP commits are
// routed to a separate meitheal-wip/<branch> ref so an open PR is never
// polluted by a failing WIP commit.
func gateFailedTargetBranch(task *meithealv1alpha1.AgenticTask, branch string) string {
	if task == nil {
		return branch
	}
	if task.Spec.Payload.BranchStrategy == meithealv1alpha1.BranchStrategyRebase ||
		strings.TrimSpace(task.Spec.Payload.ReviseFromBranch) != "" {
		trimmed := strings.TrimPrefix(branch, "meitheal/")
		trimmed = strings.TrimPrefix(trimmed, "meitheal-wip/")
		return "meitheal-wip/" + trimmed
	}
	return branch
}

func formatGateFailedCommitMessage(issue int32) string {
	if issue > 0 {
		return fmt.Sprintf(
			"wip(gate-failed): preserve coder attempt for issue #%d\n\n"+
				"The in-workspace verification gate did not pass after its retry "+
				"budget, so this branch is preserved (verdict INCOMPLETE, not a GO) "+
				"for a human to finish. Do not merge as-is.\n\nRefs #%d",
			issue, issue)
	}
	return "wip(gate-failed): preserve coder attempt\n\n" +
		"The in-workspace verification gate did not pass after its retry " +
		"budget, so this branch is preserved (verdict INCOMPLETE, not a GO) " +
		"for a human to finish. Do not merge as-is."
}
