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

package controller

import (
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

// isPlannedWorkload reports whether w executes from a validated SlicePlanSpec
// (single- or multi-slice expanded via expandApprovedPlan) rather than the
// legacy issue-batch synthesizer or an explicit Spec.Pipeline.
func isPlannedWorkload(w *meithealv1alpha1.Workload) bool {
	if w == nil || len(w.Spec.Pipeline) > 0 {
		return false
	}
	return isPlannerDriven(w) || w.Status.ActivePlan != nil || w.Spec.ApprovedPlan != nil
}

// parsePlannedReviewStep parses planned-workload reviewer step labels:
// "review-<i>" (round k=0) or "review-<i>-r<k>" (round k>=1).
//
// It deliberately rejects issue-batch names ("review-<N>-<i>") which carry two
// numeric segments before any "-r<k>" suffix, and coder-escalation names
// ("review-<N>-esc-<i>").
func parsePlannedReviewStep(step string) (idx, k int, ok bool) {
	rest, found := strings.CutPrefix(step, "review-")
	if !found || rest == "" {
		return 0, 0, false
	}
	idxStr, tail, hasIter := strings.Cut(rest, "-r")
	if idxStr == "" {
		return 0, 0, false
	}
	for _, c := range idxStr {
		if c < '0' || c > '9' {
			return 0, 0, false
		}
	}
	idx, err := strconv.Atoi(idxStr)
	if err != nil {
		return 0, 0, false
	}
	if !hasIter {
		return idx, 0, true
	}
	if tail == "" {
		return 0, 0, false
	}
	for _, c := range tail {
		if c < '0' || c > '9' {
			return 0, 0, false
		}
	}
	k, err = strconv.Atoi(tail)
	if err != nil || k < 1 {
		return 0, 0, false
	}
	return idx, k, true
}

// parsePlannedReviseStep parses "revise-r<k>" (k >= 1).
func parsePlannedReviseStep(step string) (int, bool) {
	rest, ok := strings.CutPrefix(step, "revise-r")
	if !ok || rest == "" {
		return 0, false
	}
	for _, c := range rest {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	k, err := strconv.Atoi(rest)
	if err != nil || k < 1 {
		return 0, false
	}
	return k, true
}

// parsePlannedVerifyStep parses "verify" (k=0) or "verify-r<k>" (k >= 1).
func parsePlannedVerifyStep(step string) (int, bool) {
	if step == "verify" {
		return 0, true
	}
	rest, ok := strings.CutPrefix(step, "verify-r")
	if !ok || rest == "" {
		return 0, false
	}
	for _, c := range rest {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	k, err := strconv.Atoi(rest)
	if err != nil || k < 1 {
		return 0, false
	}
	return k, true
}

// parsePlannedIterationStep classifies any step belonging to a planned
// workload's review/verify/revise rounds (0 for base round, k >= 1 for fix
// iterations). Base coder slice steps ("code-<slice>"), "integrate",
// "reconcile", and "plan*" return ok=false so they are never superseded.
func parsePlannedIterationStep(step string) (int, bool) {
	if _, k, ok := parsePlannedReviewStep(step); ok {
		return k, true
	}
	if k, ok := parsePlannedReviseStep(step); ok {
		return k, true
	}
	if k, ok := parsePlannedVerifyStep(step); ok {
		return k, true
	}
	return 0, false
}

func resolvePlannedRevisionCoder(w *meithealv1alpha1.Workload) *corev1.LocalObjectReference {
	if w.Spec.RevisionCoderAgentRef != nil && w.Spec.RevisionCoderAgentRef.Name != "" {
		return w.Spec.RevisionCoderAgentRef
	}
	if w.Spec.CoderAgentRef != nil && w.Spec.CoderAgentRef.Name != "" {
		return w.Spec.CoderAgentRef
	}
	return nil
}

// plannedReviewIterationSteps decides whether a planned/Initiative Workload
// needs a review-fix iteration (revise-r<k> -> [verify-r<k>] -> review-<i>-r<k>)
// after its current review round returns a terminal NO-GO, bounded by
// effectiveMaxReviewIterations(w).
func plannedReviewIterationSteps(
	w *meithealv1alpha1.Workload, children []meithealv1alpha1.AgenticTask,
) iterationPlan {
	var plan iterationPlan
	maxIter := effectiveMaxReviewIterations(w)
	coderRef := resolvePlannedRevisionCoder(w)
	if maxIter <= 0 || coderRef == nil || len(w.Spec.ReviewerAgentRefs) == 0 {
		return plan
	}

	existing := make(map[string]*meithealv1alpha1.AgenticTask, len(children))
	reviewsByRound := make(map[int][]*meithealv1alpha1.AgenticTask)
	maxReviseRound := 0
	maxReviewRound := 0
	for i := range children {
		c := &children[i]
		step := c.Labels[labelStep]
		if step == "" {
			continue
		}
		existing[step] = c
		if _, k, ok := parsePlannedReviewStep(step); ok {
			reviewsByRound[k] = append(reviewsByRound[k], c)
			if k > maxReviewRound {
				maxReviewRound = k
			}
		}
		if k, ok := parsePlannedReviseStep(step); ok && k > maxReviseRound {
			maxReviseRound = k
		}
	}

	curK := maxReviewRound
	if maxReviseRound > curK {
		curK = maxReviseRound
	}
	roundReviews := reviewsByRound[curK]
	if len(roundReviews) == 0 {
		return plan
	}

	// Wait until every review task in the current round is terminal.
	var noGo []*meithealv1alpha1.AgenticTask
	for _, rev := range roundReviews {
		if rev.Status.Phase != meithealv1alpha1.AgenticTaskPhaseSucceeded &&
			rev.Status.Phase != meithealv1alpha1.AgenticTaskPhaseFailed {
			return plan
		}
		if rev.Status.Phase == meithealv1alpha1.AgenticTaskPhaseSucceeded &&
			rev.Status.Verdict == meithealv1alpha1.AgenticTaskVerdictNoGo {
			noGo = append(noGo, rev)
		}
	}
	if len(noGo) == 0 {
		return plan
	}

	// Budget exhausted: let rollup fail the Workload cleanly.
	if curK >= maxIter {
		return plan
	}

	nextK := curK + 1
	targetBranch := resolvePlannedTargetBranch(noGo, children)
	if targetBranch == "" {
		return plan
	}
	plan.steps = buildPlannedRevisionSteps(w, existing, noGo, coderRef, targetBranch, nextK)
	if len(plan.steps) > 0 {
		plan.plannedIter = nextK
	}
	return plan
}

func resolvePlannedTargetBranch(noGo []*meithealv1alpha1.AgenticTask, children []meithealv1alpha1.AgenticTask) string {
	for _, rev := range noGo {
		if b := strings.TrimSpace(rev.Spec.Payload.Branch); b != "" {
			return b
		}
	}
	branch, _ := latestPushedBranchAndSHA(children)
	return branch
}

func buildPlannedRevisionSteps(
	w *meithealv1alpha1.Workload,
	existing map[string]*meithealv1alpha1.AgenticTask,
	noGo []*meithealv1alpha1.AgenticTask,
	coderRef *corev1.LocalObjectReference,
	targetBranch string,
	nextK int,
) []meithealv1alpha1.PipelineStep {
	baseBranch := strings.TrimSpace(w.Spec.BaseBranch)
	if baseBranch == "" {
		baseBranch = "main"
	}
	issueNum := singleIssue(w)
	openPR := w.Spec.OpenPullRequest == nil || *w.Spec.OpenPullRequest

	var steps []meithealv1alpha1.PipelineStep
	reviseStepName := fmt.Sprintf("revise-r%d", nextK)
	feedback := reviewFeedbackPrompt(noGo) +
		"\nKeep extra.prBody and extra.prTitle complete for the full PR on this branch, " +
		"not only the review delta.\n"

	if _, ok := existing[reviseStepName]; !ok {
		steps = append(steps, meithealv1alpha1.PipelineStep{
			Name:     reviseStepName,
			Kind:     meithealv1alpha1.AgenticTaskKindIssueFix,
			AgentRef: *coderRef,
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:             w.Spec.Repo,
				Issue:            issueNum,
				BaseBranch:       baseBranch,
				Branch:           targetBranch,
				ReviseFromBranch: targetBranch,
				BranchStrategy:   meithealv1alpha1.BranchStrategyRebase,
				AllowOverwrite:   true,
				Prompt:           feedback,
			},
		})
	}

	reviewDep := reviseStepName
	if w.Spec.VerifierAgentRef != nil && w.Spec.VerifierAgentRef.Name != "" {
		verifyStepName := fmt.Sprintf("verify-r%d", nextK)
		if _, ok := existing[verifyStepName]; !ok {
			steps = append(steps, meithealv1alpha1.PipelineStep{
				Name:     verifyStepName,
				Kind:     meithealv1alpha1.AgenticTaskKindVerify,
				AgentRef: *w.Spec.VerifierAgentRef,
				Payload: meithealv1alpha1.AgenticTaskPayload{
					Repo:       w.Spec.Repo,
					Issue:      issueNum,
					Branch:     targetBranch,
					BaseBranch: baseBranch,
				},
				DependsOn: []string{reviseStepName},
			})
		}
		reviewDep = verifyStepName
	}

	for i, rev := range w.Spec.ReviewerAgentRefs {
		revStepName := fmt.Sprintf("review-%d-r%d", i, nextK)
		if _, ok := existing[revStepName]; ok {
			continue
		}
		steps = append(steps, meithealv1alpha1.PipelineStep{
			Name:     revStepName,
			Kind:     meithealv1alpha1.AgenticTaskKindReview,
			AgentRef: rev,
			Payload: meithealv1alpha1.AgenticTaskPayload{
				Repo:            w.Spec.Repo,
				Issue:           issueNum,
				Branch:          targetBranch,
				BaseBranch:      baseBranch,
				OpenPullRequest: openPR,
			},
			DependsOn: []string{reviewDep},
		})
	}
	return steps
}

// activePlannedChildren hides superseded planned review/verify/revise rounds
// once a newer revise-r<k> round exists so earlier terminal NO-GO reviews do
// not pin the Workload to Failed after a later revision converges.
func activePlannedChildren(children []meithealv1alpha1.AgenticTask) []meithealv1alpha1.AgenticTask {
	latestIter := 0
	for i := range children {
		if k, ok := parsePlannedReviseStep(children[i].Labels[labelStep]); ok && k > latestIter {
			latestIter = k
		}
	}
	if latestIter == 0 {
		return children
	}
	active := make([]meithealv1alpha1.AgenticTask, 0, len(children))
	for i := range children {
		if k, ok := parsePlannedIterationStep(children[i].Labels[labelStep]); ok && k < latestIter {
			continue
		}
		active = append(active, children[i])
	}
	return active
}

func countPlannedReviewIterations(stepNames map[string]struct{}) int32 {
	best := 0
	for step := range stepNames {
		if k, ok := parsePlannedReviseStep(step); ok && k > best {
			best = k
		}
	}
	return int32(best)
}
