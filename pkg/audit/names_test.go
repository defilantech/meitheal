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

package audit

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"
)

func TestConfigMapNamePreservesAttemptSuffix(t *testing.T) {
	for _, prefix := range []string{"meitheal-audit-", "meitheal-transcript-"} {
		name := ConfigMapName(prefix, strings.Repeat("x", 253), "12345678-1234-1234-1234-123456789abc", 2)
		if errors := validation.IsDNS1123Subdomain(name); len(errors) != 0 {
			t.Fatalf("invalid name %q: %v", name, errors)
		}
		if !strings.HasSuffix(name, "-12345678-1234-1234-1234-123456789abc-attempt-2") {
			t.Fatalf("lost unique suffix: %s", name)
		}
	}
}

func TestSafeLabelValue(t *testing.T) {
	short := "socair-story-1-plan"
	if got := SafeLabelValue(short); got != short {
		t.Fatalf("short value changed: got %q, want %q", got, short)
	}
	long := "socair-admission-gate-sigstore-poli-61807-story-1-code-sigstore-policy-controller-tests"
	got := SafeLabelValue(long)
	if len(got) > 63 {
		t.Fatalf("SafeLabelValue exceeded 63 bytes (%d): %q", len(got), got)
	}
	if errs := validation.IsValidLabelValue(got); len(errs) != 0 {
		t.Fatalf("invalid label value %q: %v", got, errs)
	}
	if got == SafeLabelValue(long+"-other") {
		t.Fatalf("distinct long values collided on %q", got)
	}
}
