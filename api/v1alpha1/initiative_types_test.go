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

import "testing"

func TestStoryPathsOverlap(t *testing.T) {
	tests := []struct {
		name string
		a    []string
		b    []string
		want bool
	}{
		{
			name: "disjoint packages",
			a:    []string{"internal/bundle/writer.go"},
			b:    []string{"internal/verify/verify.go"},
			want: false,
		},
		{
			name: "exact file collision",
			a:    []string{"cmd/socair/main.go"},
			b:    []string{"./cmd/socair/main.go"},
			want: true,
		},
		{
			name: "directory contains file",
			a:    []string{"internal/bundle/"},
			b:    []string{"internal/bundle/writer.go"},
			want: true,
		},
		{
			name: "similar directory prefix is not overlap",
			a:    []string{"internal/bundle"},
			b:    []string{"internal/bundle2/writer.go"},
			want: false,
		},
		{
			name: "empty path lists do not overlap",
			a:    nil,
			b:    []string{"internal/bundle/writer.go"},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StoryPathsOverlap(tc.a, tc.b); got != tc.want {
				t.Fatalf("StoryPathsOverlap(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestInitiativeEffectiveDefaults(t *testing.T) {
	spec := &InitiativeSpec{}
	if !spec.EffectiveRequirePRDApproval() {
		t.Fatal("expected RequirePRDApproval to default true")
	}
	if spec.EffectiveRequirePlanApproval() {
		t.Fatal("expected RequirePlanApproval to default false")
	}
	if got := spec.EffectiveMaxConcurrentWorkloads(nil); got != DefaultInitiativeMaxConcurrentWorkloads {
		t.Fatalf("expected default concurrency %d, got %d", DefaultInitiativeMaxConcurrentWorkloads, got)
	}
	boardCap := int32(4)
	if got := spec.EffectiveMaxConcurrentWorkloads(&boardCap); got != 4 {
		t.Fatalf("expected board fallback concurrency 4, got %d", got)
	}
	initCap := int32(1)
	spec.AutonomyPolicy.MaxConcurrentWorkloads = &initCap
	if got := spec.EffectiveMaxConcurrentWorkloads(&boardCap); got != 1 {
		t.Fatalf("expected initiative override concurrency 1, got %d", got)
	}
}
