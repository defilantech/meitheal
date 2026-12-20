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
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/agent/oai"
)

// wrapUniversalHygieneGate enforces language-agnostic git hygiene invariants
// before any coder GO is accepted:
//   - No accidental secret / credential / .env / kubeconfig files in the diff.
//   - No unresolved git merge conflict markers (<<<<<<< / ======= / >>>>>>>).
func wrapUniversalHygieneGate(
	base TerminalVerifier,
	workspace, baseSHA string,
	run commandRunner,
) TerminalVerifier {
	return func(ctx context.Context, terminal *ToolResult, history []oai.Message) (bool, string, error) {
		if terminal != nil {
			if v, _ := normalizeModelVerdict(terminal.Verdict); v == meithealv1alpha1.AgenticTaskVerdictGo {
				if violations := checkUniversalGitHygiene(ctx, workspace, baseSHA, run); len(violations) > 0 {
					return false, formatUniversalHygieneFeedback(violations), nil
				}
			}
		}
		if base == nil {
			return true, "", nil
		}
		return base(ctx, terminal, history)
	}
}

func checkUniversalGitHygiene(ctx context.Context, workspace, baseSHA string, run commandRunner) []string {
	if workspace == "" || run == nil {
		return nil
	}
	// If the workspace is actively mid-rebase, let the executor's dedicated
	// rebase-state check emit typed FailureRebaseConflictUnresolved instead of
	// intercepting it as a generic merge-conflict marker violation.
	inRebase := isWorkspaceMidRebase(workspace)
	changed := collectWorkspaceChangedPaths(ctx, workspace, baseSHA, run)
	if len(changed) == 0 {
		return nil
	}

	var violations []string
	for _, rel := range changed {
		if isForbiddenSecretPath(rel) {
			violations = append(violations, fmt.Sprintf("forbidden secret/credential file in diff: %s", rel))
			continue
		}
		if inRebase {
			continue
		}
		full := filepath.Join(workspace, filepath.FromSlash(rel))
		info, err := os.Stat(full)
		if err != nil || info.IsDir() || info.Size() > 2*1024*1024 {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		if hasMergeConflictMarkers(string(data)) {
			violations = append(violations, fmt.Sprintf("unresolved merge conflict markers in %s", rel))
		}
	}
	sort.Strings(violations)
	return violations
}

func isWorkspaceMidRebase(workspace string) bool {
	for _, marker := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(workspace, ".git", marker)); err == nil {
			return true
		}
	}
	return false
}

func collectWorkspaceChangedPaths(ctx context.Context, workspace, baseSHA string, run commandRunner) []string {
	seen := map[string]struct{}{}
	addLines := func(out string) {
		for _, line := range strings.Split(out, "\n") {
			p := normalizeRelPath(line)
			if p != "" {
				seen[p] = struct{}{}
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
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func isForbiddenSecretPath(rel string) bool {
	base := strings.ToLower(path.Base(rel))
	if base == ".env" {
		return true
	}
	if strings.HasPrefix(base, ".env.") &&
		base != ".env.example" &&
		base != ".env.sample" &&
		base != ".env.template" &&
		base != ".env.dist" {
		return true
	}
	if strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".kubeconfig") {
		return true
	}
	switch base {
	case "kubeconfig", "id_rsa", "id_ed25519", "id_ecdsa", ".npmrc", ".netrc":
		return true
	}
	return false
}

func hasMergeConflictMarkers(content string) bool {
	var sawOpen, sawSep bool
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(trimmed, "<<<<<<< "):
			sawOpen = true
		case sawOpen && trimmed == "=======":
			sawSep = true
		case sawOpen && sawSep && strings.HasPrefix(trimmed, ">>>>>>> "):
			return true
		}
	}
	return false
}

func formatUniversalHygieneFeedback(violations []string) string {
	var b strings.Builder
	b.WriteString("The verification gate failed. Fix the issues below and resubmit.\n\n")
	b.WriteString("## git-hygiene: universal repository invariants failed\n")
	for _, v := range violations {
		fmt.Fprintf(&b, "- %s\n", v)
	}
	b.WriteString("\nRemove any secret/credential files and resolve all merge conflict markers before submitting GO.\n")
	return b.String()
}
