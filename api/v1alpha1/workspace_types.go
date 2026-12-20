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
	corev1 "k8s.io/api/core/v1"
)

// DefaultWorkspaceCacheMountPath is the mount path used for a repo's
// persistent dependency cache PVC when WorkspaceSpec.CacheMountPath is empty.
const DefaultWorkspaceCacheMountPath = "/cache"

// WorkspaceSpec declares a repository-owned execution environment for coder
// and verification Jobs so Meitheal stays language-agnostic and never needs
// bespoke language toolchains baked into its core agent image.
type WorkspaceSpec struct {
	// Image is the repository-owned dev/build container image (for example
	// "golang:1.27", "rust:1.85", "node:22", or a repo devcontainer image).
	// When set on a Job-mode coder task, Meitheal injects its runner binary
	// via an initContainer and executes inside this image instead of the
	// Agent's static execution image.
	// +optional
	Image string `json:"image,omitempty"`

	// ImagePullSecrets names image pull secrets in the task namespace used
	// to pull private repository dev images.
	// +optional
	ImagePullSecrets []string `json:"imagePullSecrets,omitempty"`

	// CachePVCName names an existing PersistentVolumeClaim in the task
	// namespace mounted for persistent multi-language dependency caches
	// (Go modules/build cache, Cargo, npm, uv/pip, envtest assets).
	// +optional
	CachePVCName string `json:"cachePVCName,omitempty"`

	// CacheMountPath is the directory where CachePVCName is mounted inside
	// the workspace container. Defaults to "/cache".
	// +optional
	CacheMountPath string `json:"cacheMountPath,omitempty"`

	// SetupCommand is an optional one-shot shell command executed inside the
	// cloned repository before the coding loop starts (for example
	// "mise install" or "make setup-envtest").
	// +optional
	SetupCommand string `json:"setupCommand,omitempty"`

	// Env appends non-secret environment variables to the workspace container.
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`
}

// EffectiveCacheMountPath returns CacheMountPath or DefaultWorkspaceCacheMountPath.
func (w *WorkspaceSpec) EffectiveCacheMountPath() string {
	if w != nil && w.CacheMountPath != "" {
		return w.CacheMountPath
	}
	return DefaultWorkspaceCacheMountPath
}
