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
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestRepositoryBoardDefaultsAndHelpers(t *testing.T) {
	var syncCfg RepositoryBoardSync
	if got := syncCfg.EffectivePollInterval(); got != DefaultBoardPollInterval {
		t.Fatalf("expected default poll interval %v, got %v", DefaultBoardPollInterval, got)
	}
	if got := syncCfg.EffectiveMaxOpenIssues(); got != DefaultBoardMaxOpenIssues {
		t.Fatalf("expected default max open issues %d, got %d", DefaultBoardMaxOpenIssues, got)
	}

	// Below minimum poll interval must clamp to MinBoardPollInterval.
	tooFast := &RepositoryBoardSync{
		PollInterval:  &metav1.Duration{Duration: 2 * time.Second},
		MaxOpenIssues: 500,
	}
	if got := tooFast.EffectivePollInterval(); got != MinBoardPollInterval {
		t.Fatalf("expected clamped poll interval %v, got %v", MinBoardPollInterval, got)
	}
	if got := tooFast.EffectiveMaxOpenIssues(); got != MaxBoardOpenIssues {
		t.Fatalf("expected clamped max open issues %d, got %d", MaxBoardOpenIssues, got)
	}

	// AllowCloudPlanners must fail closed by default.
	var defs RepositoryBoardDefaults
	if defs.CloudPlannersAllowed() {
		t.Fatalf("expected CloudPlannersAllowed=false when unset")
	}
	yes := true
	defs.AllowCloudPlanners = &yes
	if !defs.CloudPlannersAllowed() {
		t.Fatalf("expected CloudPlannersAllowed=true when explicitly set")
	}

	var spec RepositoryBoardSpec
	if got := spec.EffectiveDefaultBranch(); got != "main" {
		t.Fatalf("expected default branch main, got %q", got)
	}
}
