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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/defilantech/meitheal/pkg/agent/oai"
)

func TestUniversalHygieneGateRejectsSecretsAndConflictMarkers(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conflictBody := "<<<<<<< HEAD\nfn a(){}\n=======\nfn b(){}\n>>>>>>> main\n"
	if err := os.WriteFile(filepath.Join(dir, "main.rs"), []byte(conflictBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.example"), []byte("FOO=bar\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	fakeRun := func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "diff" {
			return ".env\nmain.rs\n.env.example\n", nil
		}
		return "", nil
	}

	baseCalled := false
	verifier := wrapUniversalHygieneGate(func(_ context.Context, _ *ToolResult, _ []oai.Message) (bool, string, error) {
		baseCalled = true
		return true, "", nil
	}, dir, "abc123", fakeRun)

	pass, feedback, err := verifier(context.Background(), &ToolResult{Verdict: "GO"}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pass {
		t.Fatalf("expected hygiene gate to reject .env and conflict markers")
	}
	if baseCalled {
		t.Fatalf("base verifier must not run when hygiene gate fails")
	}
	if !strings.Contains(feedback, ".env") || !strings.Contains(feedback, "main.rs") {
		t.Fatalf("expected feedback to name .env and main.rs, got:\n%s", feedback)
	}
	if strings.Contains(feedback, ".env.example") {
		t.Fatalf(".env.example must be allowed, got:\n%s", feedback)
	}
}

func TestUniversalHygieneGatePassesCleanRepo(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.py"), []byte("print('hello')\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeRun := func(_ context.Context, _ string, _ []string, _ string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "diff" {
			return "app.py\n", nil
		}
		return "", nil
	}

	baseCalled := false
	verifier := wrapUniversalHygieneGate(func(_ context.Context, _ *ToolResult, _ []oai.Message) (bool, string, error) {
		baseCalled = true
		return true, "", nil
	}, dir, "abc123", fakeRun)

	pass, _, err := verifier(context.Background(), &ToolResult{Verdict: "GO"}, nil)
	if err != nil || !pass || !baseCalled {
		t.Fatalf("expected clean repo to pass and delegate to base (pass=%v baseCalled=%v err=%v)", pass, baseCalled, err)
	}
}
