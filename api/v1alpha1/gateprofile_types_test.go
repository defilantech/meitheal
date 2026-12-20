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
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestGateProfileResolve(t *testing.T) {
	legacyTrue := true
	tests := []struct {
		name    string
		profile *GateProfile
		want    ResolvedGate
	}{
		{
			name:    "nil profile resolves to language-agnostic generic preset",
			profile: nil,
			want:    ResolvedGate{},
		},
		{
			name:    "empty language resolves to language-agnostic generic preset",
			profile: &GateProfile{},
			want:    ResolvedGate{},
		},
		{
			name: "empty language with legacyForemanChecks resolves to go preset",
			profile: &GateProfile{
				LegacyForemanChecks: &legacyTrue,
			},
			want: ResolvedGate{
				Image:               "golang:1.26",
				SourceExtensions:    []string{".go"},
				LegacyForemanChecks: true,
				Format:              "gofmt -l .",
				Lint:                "golangci-lint run ./...",
				Build:               "go build ./...",
				Test:                "go test ./...",
				CodegenCheck:        "make manifests && make chart-crds",
			},
		},
		{
			name: "checkCommand and companionPaths pass through cleanly",
			profile: &GateProfile{
				CheckCommand:   "./scripts/check.sh",
				CompanionPaths: []string{"Cargo.lock", "charts/"},
			},
			want: ResolvedGate{
				CheckCommand:   "./scripts/check.sh",
				CompanionPaths: []string{"Cargo.lock", "charts/"},
			},
		},
		{
			name: "go preset test command",
			profile: &GateProfile{
				Language: GateLanguageGo,
			},
			want: ResolvedGate{
				Image:            "golang:1.26",
				SourceExtensions: []string{".go"},
				Format:           "gofmt -l .",
				Lint:             "golangci-lint run ./...",
				Build:            "go build ./...",
				Test:             "go test ./...",
				CodegenCheck:     "make manifests && make chart-crds",
			},
		},
		{
			name: "python preset test command",
			profile: &GateProfile{
				Language: GateLanguagePython,
			},
			want: ResolvedGate{
				Image:            "python:3.13",
				SourceExtensions: []string{".py"},
				Format:           "ruff format --check .",
				Lint:             "ruff check .",
				Build:            "python -m compileall .",
				Test:             "pytest -q",
				CodegenCheck:     "",
			},
		},
		{
			name: "rust preset test command",
			profile: &GateProfile{
				Language: GateLanguageRust,
			},
			want: ResolvedGate{
				Image:            "rust:1",
				SourceExtensions: []string{".rs"},
				Format:           "cargo fmt --check",
				Lint:             "cargo clippy",
				Build:            "cargo build",
				Test:             "cargo test",
				CodegenCheck:     "",
			},
		},
		{
			name: "node preset test command",
			profile: &GateProfile{
				Language: GateLanguageNode,
			},
			want: ResolvedGate{
				Image:            "node:22",
				SourceExtensions: []string{".js", ".ts"},
				Format:           "prettier --check .",
				Lint:             "eslint .",
				Build:            "",
				Test:             "npm test",
				CodegenCheck:     "",
			},
		},
		{
			name: "generic preset is empty",
			profile: &GateProfile{
				Language: GateLanguageGeneric,
			},
			want: ResolvedGate{
				Image:            "",
				SourceExtensions: nil,
				Format:           "",
				Lint:             "",
				Build:            "",
				Test:             "",
				CodegenCheck:     "",
			},
		},
		{
			name: "explicit commands override preset",
			profile: &GateProfile{
				Language: GateLanguageGo,
				Commands: GateCommands{
					Test: "custom test",
				},
			},
			want: ResolvedGate{
				Image:            "golang:1.26",
				SourceExtensions: []string{".go"},
				Format:           "gofmt -l .",
				Lint:             "golangci-lint run ./...",
				Build:            "go build ./...",
				Test:             "custom test",
				CodegenCheck:     "make manifests && make chart-crds",
			},
		},
		{
			name: "explicit image overrides preset",
			profile: &GateProfile{
				Language: GateLanguageGo,
				Image:    "golang:1.25",
			},
			want: ResolvedGate{
				Image:            "golang:1.25",
				SourceExtensions: []string{".go"},
				Format:           "gofmt -l .",
				Lint:             "golangci-lint run ./...",
				Build:            "go build ./...",
				Test:             "go test ./...",
				CodegenCheck:     "make manifests && make chart-crds",
			},
		},
		{
			name: "explicit source extensions override preset",
			profile: &GateProfile{
				Language:         GateLanguageGo,
				SourceExtensions: []string{".go", ".proto"},
			},
			want: ResolvedGate{
				Image:            "golang:1.26",
				SourceExtensions: []string{".go", ".proto"},
				Format:           "gofmt -l .",
				Lint:             "golangci-lint run ./...",
				Build:            "go build ./...",
				Test:             "go test ./...",
				CodegenCheck:     "make manifests && make chart-crds",
			},
		},
		{
			name: "all explicit overrides on generic preset",
			profile: &GateProfile{
				Language:         GateLanguageGeneric,
				Image:            "myimage:latest",
				SourceExtensions: []string{".rs"},
				Commands: GateCommands{
					Format:       "cargo fmt --check",
					Lint:         "cargo clippy",
					Build:        "cargo build",
					Test:         "cargo test",
					CodegenCheck: "",
				},
			},
			want: ResolvedGate{
				Image:            "myimage:latest",
				SourceExtensions: []string{".rs"},
				Format:           "cargo fmt --check",
				Lint:             "cargo clippy",
				Build:            "cargo build",
				Test:             "cargo test",
				CodegenCheck:     "",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.profile.Resolve()
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Resolve() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestResolveGateProfile_PlacementPassThrough(t *testing.T) {
	placement := &GatePlacement{
		NodeSelector: map[string]string{"kubernetes.io/hostname": "gpu-node-1"},
		Tolerations: []corev1.Toleration{
			{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule},
		},
		Resources: &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
		},
		PriorityClassName: "batch",
	}
	p := &GateProfile{Language: GateLanguageRust, Placement: placement}
	got := p.Resolve()
	if !reflect.DeepEqual(got.Placement, placement) {
		t.Errorf("Placement = %+v, want %+v", got.Placement, placement)
	}
	if got.Image != "rust:1" {
		t.Errorf("preset image lost: %q", got.Image)
	}
	if (&GateProfile{Language: GateLanguageRust}).Resolve().Placement != nil {
		t.Error("nil placement must resolve to nil")
	}
	if (*GateProfile)(nil).Resolve().Placement != nil {
		t.Error("nil profile must resolve to nil placement")
	}
}

func TestWorkspaceSpecEffectiveCacheMountPath(t *testing.T) {
	if got := (*WorkspaceSpec)(nil).EffectiveCacheMountPath(); got != DefaultWorkspaceCacheMountPath {
		t.Fatalf("nil workspace mount path = %q, want %q", got, DefaultWorkspaceCacheMountPath)
	}
	if got := (&WorkspaceSpec{}).EffectiveCacheMountPath(); got != DefaultWorkspaceCacheMountPath {
		t.Fatalf("empty workspace mount path = %q, want %q", got, DefaultWorkspaceCacheMountPath)
	}
	if got := (&WorkspaceSpec{CacheMountPath: "/var/cache/repo"}).EffectiveCacheMountPath(); got != "/var/cache/repo" {
		t.Fatalf("custom mount path = %q, want /var/cache/repo", got)
	}
}
