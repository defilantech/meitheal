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
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/agent/oai"
	"github.com/defilantech/meitheal/pkg/agent/repo"
)

const (
	planExtraKeySlicePlan       = "slicePlan"
	planExtraKeyUnsliceable     = "unsliceableReason"
	planExtraKeyValidationError = "planValidationError"
	unsliceablePrefix           = "UNSLICEABLE:"
)

var planFenceRE = regexp.MustCompile("(?s)```(?:yaml|yml)?\\s*(.*?)```")

// rawSlicePlan accepts both snake_case (matching pkg/cli/slice_planner.go) and
// camelCase (matching CRD JSON tags) so models using either convention parse
// cleanly into SlicePlanSpec.
type rawSlicePlan struct {
	Contract          string            `yaml:"contract" json:"contract"`
	SharedIdentifiers []rawSharedID     `yaml:"shared_identifiers" json:"sharedIdentifiers"`
	SharedIDsCamel    []rawSharedID     `yaml:"sharedIdentifiers" json:"-"`
	Slices            []rawPlannedSlice `yaml:"slices" json:"slices"`
}

type rawSharedID struct {
	ID             string   `yaml:"id" json:"id"`
	DefinedBy      string   `yaml:"defined_by" json:"definedBy"`
	DefinedByCamel string   `yaml:"definedBy" json:"-"`
	RefBy          []string `yaml:"referenced_by" json:"referencedBy"`
	RefByCamel     []string `yaml:"referencedBy" json:"-"`
}

type rawPlannedSlice struct {
	Name              string   `yaml:"name" json:"name"`
	Files             []string `yaml:"files" json:"files"`
	MirrorFile        string   `yaml:"mirror_file" json:"mirrorFile"`
	MirrorFileCamel   string   `yaml:"mirrorFile" json:"-"`
	RequiredTest      string   `yaml:"required_test" json:"requiredTest"`
	RequiredTestCamel string   `yaml:"requiredTest" json:"-"`
	Task              string   `yaml:"task" json:"task"`
}

func (r rawSlicePlan) toSpec() meithealv1alpha1.SlicePlanSpec {
	rawIDs := r.SharedIdentifiers
	if len(rawIDs) == 0 {
		rawIDs = r.SharedIDsCamel
	}
	ids := make([]meithealv1alpha1.SharedIdentifier, 0, len(rawIDs))
	for _, si := range rawIDs {
		def := si.DefinedBy
		if def == "" {
			def = si.DefinedByCamel
		}
		refs := si.RefBy
		if len(refs) == 0 {
			refs = si.RefByCamel
		}
		ids = append(ids, meithealv1alpha1.SharedIdentifier{
			ID:           si.ID,
			DefinedBy:    def,
			ReferencedBy: refs,
		})
	}
	slices := make([]meithealv1alpha1.PlannedSlice, 0, len(r.Slices))
	for _, s := range r.Slices {
		mirror := s.MirrorFile
		if mirror == "" {
			mirror = s.MirrorFileCamel
		}
		reqTest := s.RequiredTest
		if reqTest == "" {
			reqTest = s.RequiredTestCamel
		}
		slices = append(slices, meithealv1alpha1.PlannedSlice{
			Name:         s.Name,
			Files:        s.Files,
			MirrorFile:   mirror,
			RequiredTest: reqTest,
			Task:         s.Task,
		})
	}
	return meithealv1alpha1.SlicePlanSpec{
		Contract:          r.Contract,
		SharedIdentifiers: ids,
		Slices:            slices,
	}
}

// buildPlanUserPrompt renders the read-only, repo-grounded planner prompt for
// AgenticTaskKindPlan.
func buildPlanUserPrompt(p meithealv1alpha1.AgenticTaskPayload) string {
	var b strings.Builder
	if p.Issue > 0 {
		fmt.Fprintf(&b, "You are planning issue #%d of repository %s (checked out read-only at %s).\n\n",
			p.Issue, p.Repo, defaultBaseBranch(p.BaseBranch))
	} else {
		fmt.Fprintf(&b, "You are planning a change in repository %s (checked out read-only at %s).\n\n",
			p.Repo, defaultBaseBranch(p.BaseBranch))
	}
	if p.PromptPrefix != "" {
		fmt.Fprintf(&b, "%s\n\n", p.PromptPrefix)
	}
	if p.Prompt != "" {
		fmt.Fprintf(&b, "Task / Issue context:\n%s\n\n", p.Prompt)
	}
	b.WriteString(`Explore the checked-out repository using read-only tools to verify real file
paths, signatures, and test patterns before planning. Do NOT edit files or run
git commit/push.

Rules:
1. Pre-make every design decision in the contract. Never defer choices to the coder.
2. Emit 1 slice for a focused single-coder change, or 2 to 4 disjoint-file slices
   for a larger change.
3. Every file in slices[].files must be a clean repo-relative path (no "..", no
   leading "/", no ".git").
4. For each behavior-changing slice, name a concrete mirror_file and required_test
   (demand a failing-without-fix test, never a prose justification).
5. For multi-slice plans, pin every exact cross-slice symbol in shared_identifiers
   as a complete whole token (never a trailing-underscore prefix).
6. If the issue hinges on an externally-empirical premise that cannot be verified
   from the repository, call submit_result with verdict="NO-GO" and
   summary="UNSLICEABLE: <reason>".
7. Otherwise, call submit_result with verdict="GO" and put ONLY this YAML document
   in summary:

contract: |
  <shared interfaces and pre-made decisions in plain prose>
shared_identifiers:
  - id: <exact whole-token identifier>
    defined_by: <slice name>
    referenced_by: [<slice name>]
slices:
  - name: <kebab-case>
    files:
      - <repo-relative-path>
    mirror_file: <optional repo-relative example file>
    required_test: <concrete test case name>
    task: |
      <short, concrete instructions naming exact shared_identifiers verbatim>
`)
	return b.String()
}

func defaultBaseBranch(base string) string {
	if strings.TrimSpace(base) == "" {
		return "main"
	}
	return base
}

// makePlannerYAMLVerifier validates planner GO outputs in-loop before
// accepting submit_result, so YAML syntax mistakes (such as inline text on the
// same line after a `|` block scalar or an unquoted colon `:`) bounce back to
// the planner for a quick 1-turn self-fix instead of terminating INCOMPLETE
// and parking an unsliceable Decision.
func makePlannerYAMLVerifier(log logr.Logger) TerminalVerifier {
	return func(_ context.Context, terminal *ToolResult, _ []oai.Message) (bool, string, error) {
		if terminal == nil {
			return true, "", nil
		}
		v, _ := normalizeModelVerdict(terminal.Verdict)
		if v != meithealv1alpha1.AgenticTaskVerdictGo {
			return true, "", nil
		}
		// Honor structured extra.slicePlan when supplied (mirrors finalizePlanTaskResult).
		if rawStructured, ok := terminal.Extra[planExtraKeySlicePlan]; ok && rawStructured != nil {
			if b, err := json.Marshal(rawStructured); err == nil {
				var parsed rawSlicePlan
				if uerr := json.Unmarshal(b, &parsed); uerr == nil {
					spec := parsed.toSpec()
					if errs := meithealv1alpha1.ValidateSlicePlan(&spec, field.NewPath("slicePlan")); len(errs) == 0 {
						return true, "", nil
					} else {
						msg := errs.ToAggregate().Error()
						log.Info("planner structured slicePlan gate failed; returning feedback", "err", msg)
						return false, plannerYAMLFeedback(msg), nil
					}
				}
			}
		}
		// SubmitResultTool truncates Summary to MaxSubmitSummaryLen (280 bytes)
		// and preserves the full text in RawSummary; validate RawSummary first so
		// multi-hundred-byte YAML plans are not falsely truncated before `slices:`.
		rawPlanText := terminal.RawSummary
		if rawPlanText == "" {
			rawPlanText = terminal.Summary
		}
		if _, _, err := ParsePlannerOutput(rawPlanText); err != nil {
			log.Info("planner YAML gate failed; returning feedback for self-fix", "err", err.Error())
			return false, plannerYAMLFeedback(err.Error()), nil
		}
		return true, "", nil
	}
}

func plannerYAMLFeedback(errMsg string) string {
	return fmt.Sprintf(
		"Your SlicePlan YAML failed validation:\n\n%s\n\n"+
			"Fix the YAML syntax and call submit_result(verdict=\"GO\") again:\n"+
			"- Never put text on the same line after a block scalar `|`; "+
			"put block text starting on the next indented line.\n"+
			"- Quote any single-line scalar string that contains a colon `:`.\n"+
			"- Ensure `slices` has 1 to 4 valid entries with clean repo-relative `files` paths.",
		errMsg,
	)
}

// ParsePlannerOutput extracts either a validated SlicePlanSpec or an
// UNSLICEABLE refusal reason from raw planner text. Strips optional <think>
// blocks and markdown YAML fences, accepts snake_case or camelCase keys, and
// runs ValidateSlicePlan as a hard safety gate.
func ParsePlannerOutput(raw string) (*meithealv1alpha1.SlicePlanSpec, string, error) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if _, after, closed := strings.Cut(s, "</think>"); closed {
		s = strings.TrimSpace(after)
	}
	if m := planFenceRE.FindStringSubmatch(s); m != nil {
		s = strings.TrimSpace(m[1])
	}
	if reason, ok := findUnsliceableReason(s); ok {
		return nil, reason, nil
	}
	if s == "" {
		return nil, "", fmt.Errorf("planner output is empty")
	}
	s = trimToPlanYAMLStart(s)

	var parsed rawSlicePlan
	if err := yaml.Unmarshal([]byte(s), &parsed); err != nil {
		return nil, "", fmt.Errorf("parse planner YAML: %w", err)
	}
	spec := parsed.toSpec()
	if errs := meithealv1alpha1.ValidateSlicePlan(&spec, field.NewPath("slicePlan")); len(errs) > 0 {
		return nil, "", fmt.Errorf("invalid slice plan: %s", errs.ToAggregate().Error())
	}
	return &spec, "", nil
}

func findUnsliceableReason(s string) (string, bool) {
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, unsliceablePrefix); ok {
			reason := strings.TrimSpace(rest)
			if reason == "" {
				reason = "planner marked issue unsliceable"
			}
			return reason, true
		}
	}
	return "", false
}

func trimToPlanYAMLStart(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "contract:") ||
			strings.HasPrefix(trimmed, "slices:") ||
			strings.HasPrefix(trimmed, "issue:") {
			return strings.Join(lines[i:], "\n")
		}
	}
	return s
}

// checkPreCommitResult runs pre-commit terminal guards (rebase-conflict check
// #1839 and read-only planner finalization) before the commit/push path.
// Returning non-nil short-circuits runLLMPath with that terminal Result.
func (e *NativeAgentLoopExecutor) checkPreCommitResult(
	ctx context.Context,
	log logr.Logger,
	task *meithealv1alpha1.AgenticTask,
	workspace string,
	start time.Time,
	transcriptRef corev1.ObjectReference,
	loopRes *LoopResult,
	verdict meithealv1alpha1.AgenticTaskVerdict,
	rebaseConflict *repo.RebaseConflictError,
) *Result {
	if rebaseConflict != nil && verdict == meithealv1alpha1.AgenticTaskVerdictGo {
		if unresolved, why := repo.RebaseUnresolved(ctx, workspace, rebaseConflict.BaseSHA); unresolved {
			log.Info("rebase conflict left unresolved on GO; downgrading to INCOMPLETE",
				"reason", why, "files", rebaseConflict.Files)
			return e.incompleteResult(start, transcriptRef, loopRes,
				meithealv1alpha1.FailureRebaseConflictUnresolved,
				"rebase conflict unresolved: "+why)
		}
	}
	if task.Spec.Kind == meithealv1alpha1.AgenticTaskKindPlan {
		return e.finalizePlanTaskResult(start, transcriptRef, loopRes, verdict)
	}
	return nil
}

// finalizePlanTaskResult validates and packages the terminal output of an
// AgenticTaskKindPlan run without committing or pushing git state.
func (e *NativeAgentLoopExecutor) finalizePlanTaskResult(
	start time.Time,
	tref corev1.ObjectReference,
	loopRes *LoopResult,
	verdict meithealv1alpha1.AgenticTaskVerdict,
) *Result {
	baseExtra := func() map[string]any {
		extra := map[string]any{
			"transcriptRef": objRefAsMap(tref),
			"turnCount":     loopRes.Turns,
		}
		if loopRes.Terminal.Extra != nil {
			extra["modelExtra"] = loopRes.Terminal.Extra
		}
		return extra
	}

	makeRes := func(v meithealv1alpha1.AgenticTaskVerdict, summary string, extra map[string]any) *Result {
		r := NewResult(e.Kind(), v, summary, time.Since(start))
		r.Extra = extra
		return r
	}

	rawPlanText := loopRes.Terminal.RawSummary
	if rawPlanText == "" {
		rawPlanText = loopRes.Terminal.Summary
	}

	// If the model explicitly signaled UNSLICEABLE or non-GO, surface it cleanly.
	if reason, ok := findUnsliceableReason(rawPlanText); ok {
		extra := baseExtra()
		extra[planExtraKeyUnsliceable] = reason
		return makeRes(meithealv1alpha1.AgenticTaskVerdictNoGo, unsliceablePrefix+" "+reason, extra)
	}

	if verdict != meithealv1alpha1.AgenticTaskVerdictGo {
		reason := strings.TrimSpace(loopRes.Terminal.Summary)
		if reason == "" {
			reason = fmt.Sprintf("planner exited with verdict %s", verdict)
		}
		extra := baseExtra()
		extra[planExtraKeyUnsliceable] = reason
		return makeRes(verdict, reason, extra)
	}

	// Prefer structured extra.slicePlan when supplied; otherwise parse summary YAML.
	if rawStructured, ok := loopRes.Terminal.Extra[planExtraKeySlicePlan]; ok && rawStructured != nil {
		if b, err := json.Marshal(rawStructured); err == nil {
			var parsed rawSlicePlan
			if uerr := json.Unmarshal(b, &parsed); uerr == nil {
				spec := parsed.toSpec()
				extra := baseExtra()
				if errs := meithealv1alpha1.ValidateSlicePlan(&spec, field.NewPath("slicePlan")); len(errs) == 0 {
					extra[planExtraKeySlicePlan] = spec
					return makeRes(
						meithealv1alpha1.AgenticTaskVerdictGo,
						fmt.Sprintf("planned %d slice(s)", len(spec.Slices)),
						extra,
					)
				} else {
					msg := errs.ToAggregate().Error()
					extra[planExtraKeyValidationError] = msg
					return makeRes(
						meithealv1alpha1.AgenticTaskVerdictIncomplete,
						"planner emitted invalid slicePlan: "+msg,
						extra,
					)
				}
			}
		}
	}

	spec, unsliceable, err := ParsePlannerOutput(rawPlanText)
	if unsliceable != "" {
		extra := baseExtra()
		extra[planExtraKeyUnsliceable] = unsliceable
		return makeRes(meithealv1alpha1.AgenticTaskVerdictNoGo, unsliceablePrefix+" "+unsliceable, extra)
	}
	if err != nil {
		extra := baseExtra()
		extra[planExtraKeyValidationError] = err.Error()
		return makeRes(meithealv1alpha1.AgenticTaskVerdictIncomplete, err.Error(), extra)
	}

	extra := baseExtra()
	extra[planExtraKeySlicePlan] = *spec
	return makeRes(
		meithealv1alpha1.AgenticTaskVerdictGo,
		fmt.Sprintf("planned %d slice(s)", len(spec.Slices)),
		extra,
	)
}
