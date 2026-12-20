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

package tools

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestRenderCoderJobRepoDevImageInjectionAndCachePVC(t *testing.T) {
	job, err := renderCoderJob(coderRendererInput{
		Name:                  "meitheal-coder-rust-1",
		Namespace:             "meitheal-system",
		Image:                 "rust:1.85-slim",
		RunnerImage:           "ghcr.io/defilantech/meitheal-agent:0.2.0",
		InjectBinary:          true,
		ImagePullSecrets:      []string{"regcred"},
		CachePVCName:          "dluth-repo-cache",
		CacheMountPath:        "/cache",
		CacheBase:             "/cache",
		WorkspaceEnv:          []corev1.EnvVar{{Name: "RUST_BACKTRACE", Value: "1"}},
		TurnStreamBindAddress: "0.0.0.0:8082",
		TurnStreamTokenSecret: "meitheal-turnstream-token",
		TaskName:              "dluth-story-1",
		TaskNamespace:         "meitheal-system",
		ActiveDeadlineSeconds: 3600,
		CPURequest:            "2",
		CPULimit:              "4",
		MemRequest:            "4Gi",
		MemLimit:              "8Gi",
		GitCredentialsSecret:  "meitheal-git",
	})
	if err != nil {
		t.Fatalf("renderCoderJob failed: %v", err)
	}

	podSpec := job.Spec.Template.Spec
	if len(podSpec.ImagePullSecrets) != 1 || podSpec.ImagePullSecrets[0].Name != "regcred" {
		t.Fatalf("expected imagePullSecrets=[regcred], got %+v", podSpec.ImagePullSecrets)
	}
	if len(podSpec.InitContainers) != 1 || podSpec.InitContainers[0].Name != "meitheal-inject" {
		t.Fatalf("expected meitheal-inject initContainer, got %+v", podSpec.InitContainers)
	}
	if podSpec.InitContainers[0].Image != "ghcr.io/defilantech/meitheal-agent:0.2.0" {
		t.Fatalf("unexpected runner init image: %s", podSpec.InitContainers[0].Image)
	}

	c := podSpec.Containers[0]
	if c.Image != "rust:1.85-slim" {
		t.Fatalf("expected repo dev image rust:1.85-slim, got %s", c.Image)
	}
	if len(c.Command) != 1 || c.Command[0] != "/meitheal-bin/meitheal-agent" {
		t.Fatalf("expected injected binary entrypoint, got %v", c.Command)
	}

	argsJoined := strings.Join(c.Args, " ")
	for _, want := range []string{"--turn-stream-bind-address=0.0.0.0:8082", "--opencode-bin=/meitheal-bin/opencode"} {
		if !strings.Contains(argsJoined, want) {
			t.Fatalf("coder args missing %q: %s", want, argsJoined)
		}
	}

	envMap := map[string]string{}
	for _, ev := range c.Env {
		envMap[ev.Name] = ev.Value
	}
	for k, want := range map[string]string{
		"CARGO_HOME":       "/cache/cargo",
		"GOMODCACHE":       "/cache/gomod",
		"NPM_CONFIG_CACHE": "/cache/npm",
		"UV_CACHE_DIR":     "/cache/uv",
		"RUST_BACKTRACE":   "1",
	} {
		if envMap[k] != want {
			t.Errorf("env %s = %q, want %q", k, envMap[k], want)
		}
	}

	foundCacheMount := false
	for _, vm := range c.VolumeMounts {
		if vm.Name == "repo-cache" && vm.MountPath == "/cache" {
			foundCacheMount = true
		}
	}
	if !foundCacheMount {
		t.Fatalf("expected repo-cache volume mount at /cache, got %+v", c.VolumeMounts)
	}

	foundPVC := false
	for _, v := range podSpec.Volumes {
		if v.Name == "repo-cache" &&
			v.PersistentVolumeClaim != nil &&
			v.PersistentVolumeClaim.ClaimName == "dluth-repo-cache" {
			foundPVC = true
		}
	}
	if !foundPVC {
		t.Fatalf("expected repo-cache PVC dluth-repo-cache, got %+v", podSpec.Volumes)
	}
}
