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

package v1alpha1

import (
	"fmt"
	"path"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation/field"
)

const (
	// MaxPlannedSlices bounds how many slices one SlicePlanSpec may fan out,
	// keeping Workload task fan-out and etcd object size bounded.
	MaxPlannedSlices = 8
)

// SlicePlanSpec is the structured output of a planning step: a shared prose
// contract, pinned whole-token cross-slice identifiers, and 1..N work slices.
// A single-slice plan represents a scoped single-coder intent; two or more
// disjoint slices drive the parallel sliced pipeline (code -> integrate ->
// reconcile -> verify -> review).
type SlicePlanSpec struct {
	// Contract states pre-made design decisions and shared interfaces across
	// slices in plain prose.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Contract string `json:"contract"`

	// SharedIdentifiers pins exact whole-token symbols that cross a slice
	// boundary so the reconcile task's PinnedCheck can verify them
	// deterministically.
	// +optional
	SharedIdentifiers []SharedIdentifier `json:"sharedIdentifiers,omitempty"`

	// Slices lists 1..8 work units. Each slice names the repo-relative files
	// it owns and the concise, pre-decided instructions for its coder.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=8
	Slices []PlannedSlice `json:"slices"`
}

// PlannedSlice is one work unit within a SlicePlanSpec.
type PlannedSlice struct {
	// Name identifies this slice within the plan and becomes the suffix of
	// its emitted AgenticTask name.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]*$`
	Name string `json:"name"`

	// Files lists the repo-relative paths this slice owns. Must be clean
	// relative paths without traversal or ".git" segments so a model-emitted
	// plan cannot direct an agent outside the worktree.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinItems=1
	Files []string `json:"files"`

	// MirrorFile optionally points the coder at an existing repo-relative file
	// whose structure or tests should be mirrored.
	// +optional
	MirrorFile string `json:"mirrorFile,omitempty"`

	// RequiredTest names the concrete failing-without-fix test case this slice
	// must add when changing behavior.
	// +optional
	RequiredTest string `json:"requiredTest,omitempty"`

	// Task carries the concise, pre-decided implementation instructions.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Task string `json:"task"`
}

// ValidateSlicePlan validates a model- or human-supplied SlicePlanSpec.
// Because plans frequently originate from untrusted LLM completions, every
// file path is checked for repo-relative confinement and every pinned
// identifier is checked against declared slices.
func ValidateSlicePlan(p *SlicePlanSpec, base *field.Path) field.ErrorList {
	var errs field.ErrorList
	if p == nil {
		return errs
	}
	if strings.TrimSpace(p.Contract) == "" {
		errs = append(errs, field.Required(base.Child("contract"), "contract must not be blank"))
	}
	slicesPath := base.Child("slices")
	if len(p.Slices) == 0 {
		errs = append(errs, field.Required(slicesPath, "at least one slice is required"))
		return errs
	}
	if len(p.Slices) > MaxPlannedSlices {
		errs = append(errs, field.TooMany(slicesPath, len(p.Slices), MaxPlannedSlices))
	}

	sliceNames := make(map[string]struct{}, len(p.Slices))
	for i, s := range p.Slices {
		sp := slicesPath.Index(i)
		name := strings.TrimSpace(s.Name)
		if name == "" {
			errs = append(errs, field.Required(sp.Child("name"), "slice name must not be blank"))
		} else if _, dup := sliceNames[name]; dup {
			errs = append(errs, field.Duplicate(sp.Child("name"), name))
		} else {
			sliceNames[name] = struct{}{}
		}
		if strings.TrimSpace(s.Task) == "" {
			errs = append(errs, field.Required(sp.Child("task"), "slice task must not be blank"))
		}
		if len(s.Files) == 0 {
			errs = append(errs, field.Required(sp.Child("files"), "at least one owned file is required"))
		}
		for j, f := range s.Files {
			if msg := validateRepoRelativePath(f); msg != "" {
				errs = append(errs, field.Invalid(sp.Child("files").Index(j), f, msg))
			}
		}
		if s.MirrorFile != "" {
			if msg := validateRepoRelativePath(s.MirrorFile); msg != "" {
				errs = append(errs, field.Invalid(sp.Child("mirrorFile"), s.MirrorFile, msg))
			}
		}
	}

	idsPath := base.Child("sharedIdentifiers")
	for i, si := range p.SharedIdentifiers {
		ip := idsPath.Index(i)
		id := strings.TrimSpace(si.ID)
		if id == "" {
			errs = append(errs, field.Required(ip.Child("id"), "shared identifier id must not be blank"))
		} else if strings.HasSuffix(id, "_") {
			// A trailing underscore is a prefix-only pin that can never match
			// a whole token in pkg/slicer.PinnedCheck.
			errs = append(errs, field.Invalid(ip.Child("id"), si.ID,
				"shared identifier must be a complete token, not a trailing-underscore prefix"))
		}
		if _, ok := sliceNames[si.DefinedBy]; !ok {
			errs = append(errs, field.Invalid(ip.Child("definedBy"), si.DefinedBy,
				fmt.Sprintf("definedBy slice %q is not declared in slices", si.DefinedBy)))
		}
		for j, ref := range si.ReferencedBy {
			if _, ok := sliceNames[ref]; !ok {
				errs = append(errs, field.Invalid(ip.Child("referencedBy").Index(j), ref,
					fmt.Sprintf("referencedBy slice %q is not declared in slices", ref)))
			}
		}
	}
	return errs
}

// validateRepoRelativePath rejects empty, absolute, backslash, NUL-containing,
// parent-traversing, or ".git"-touching paths. Untrusted model output feeds
// this field before a coder runs against a repository checkout.
func validateRepoRelativePath(p string) string {
	if strings.TrimSpace(p) == "" {
		return "path must not be blank"
	}
	if strings.ContainsRune(p, 0) {
		return "path must not contain NUL bytes"
	}
	if strings.Contains(p, `\`) {
		return "path must use forward slashes"
	}
	if strings.HasPrefix(p, "/") {
		return "path must be repo-relative, not absolute"
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "path must not traverse parent directories"
		}
		if seg == ".git" {
			return "path must not target .git metadata"
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "path must resolve inside the repository root"
	}
	return ""
}
