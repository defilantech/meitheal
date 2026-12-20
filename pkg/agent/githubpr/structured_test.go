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
	"strings"
	"testing"
)

func TestStructuredPRBody(t *testing.T) {
	body := StructuredPRBody(StructuredPRInput{
		Contract: "Add pre-push ownsClaim fencing so sleeping laptops cannot overwrite re-dispatched branches.",
		Slices: []StructuredPRSlice{
			{
				Name:         "fence",
				Files:        []string{"pkg/agent/claim_fence.go"},
				RequiredTest: "TestVerifyClaimOwnership_FencesStalePushOnRealBareRemote",
			},
		},
		ReviewSummary: "Verified live GET ownership guard before all push and PR sites.",
		Issue:         77,
		Workload:      "wl-77",
		PlannerModel:  "dsv41-ring",
	})

	for _, want := range []string{
		"## What",
		"pre-push ownsClaim fencing",
		"## Slices & Files",
		"**fence**: `pkg/agent/claim_fence.go`",
		"`TestVerifyClaimOwnership_FencesStalePushOnRealBareRemote`",
		"## Review",
		"Fixes #77",
		"Assisted-by: Meitheal (workload `wl-77`, planner `dsv41-ring`).",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("StructuredPRBody missing %q:\n%s", want, body)
		}
	}
	// Must contain no raw unfilled HTML comments or unchecked boxes.
	if strings.Contains(body, "<!--") || strings.Contains(body, "- [ ]") {
		t.Fatalf("StructuredPRBody leaked raw template artifacts:\n%s", body)
	}
	// Must emit exactly one Fixes #77.
	if strings.Count(body, "Fixes #77") != 1 {
		t.Fatalf("expected exactly one Fixes #77, got %d:\n%s", strings.Count(body, "Fixes #77"), body)
	}

	// When contract already mentions #77, do not duplicate Fixes #77.
	withRef := StructuredPRBody(StructuredPRInput{
		Contract: "Closes part of #77 without auto-closing.",
		Issue:    77,
		Workload: "wl-77",
	})
	if strings.Contains(withRef, "Fixes #77") {
		t.Fatalf("expected no duplicate Fixes #77 when contract already mentions #77:\n%s", withRef)
	}

	// Digit boundary: mentioning #770 must NOT suppress Fixes #77.
	withSibling := StructuredPRBody(StructuredPRInput{
		Contract: "Related to #770.",
		Issue:    77,
		Workload: "wl-77",
	})
	if !strings.Contains(withSibling, "Fixes #77") {
		t.Fatalf("expected Fixes #77 despite sibling #770:\n%s", withSibling)
	}

	// Optional Why / How / Verification sections render cleanly when set.
	full := StructuredPRBody(StructuredPRInput{
		Contract:     "Add node power headroom.",
		Why:          "Operators need facility headroom visibility.",
		How:          "- Added readNodePower and Prometheus gauges.",
		Verification: "All 6 CI checks passed.",
		Issue:        109,
		Workload:     "wl-109",
	})
	for _, want := range []string{"## What", "## Why", "## How", "## Verification", "All 6 CI checks passed."} {
		if !strings.Contains(full, want) {
			t.Fatalf("expected %q in StructuredPRBody:\n%s", want, full)
		}
	}
}
