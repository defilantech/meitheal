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
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBashToolAllowsCDToWorkspaceRootAndSubdir(t *testing.T) {
	ws := t.TempDir()
	sub := filepath.Join(ws, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	bt := &BashTool{Workspace: ws}

	run := func(cmd string) (int, string, string) {
		t.Helper()
		raw, _ := json.Marshal(bashArgs{Command: cmd})
		res, err := bt.Execute(context.Background(), raw)
		if err != nil {
			t.Fatalf("Execute(%q) err: %v", cmd, err)
		}
		m, ok := res.Output.(map[string]any)
		if !ok {
			t.Fatalf("unexpected output type %T", res.Output)
		}
		exitCode, _ := m["exit_code"].(int)
		stdout, _ := m["stdout"].(string)
		stderr, _ := m["stderr"].(string)
		return exitCode, stdout, stderr
	}

	if code, _, stderr := run(`cd "$WORKSPACE_ROOT" && pwd`); code != 0 {
		t.Fatalf("cd $WORKSPACE_ROOT should succeed, got exit=%d stderr=%q", code, stderr)
	}
	if code, _, stderr := run(`cd "$WORKSPACE_ROOT/pkg" && pwd`); code != 0 {
		t.Fatalf("cd $WORKSPACE_ROOT/pkg should succeed, got exit=%d stderr=%q", code, stderr)
	}
	if code, _, stderr := run(`cd /etc`); code == 0 || !strings.Contains(stderr, "outside workspace") {
		t.Fatalf("cd /etc must be blocked, got exit=%d stderr=%q", code, stderr)
	}
	code, _, stderr := run(`cd "$WORKSPACE_ROOT/../../etc"`)
	if code == 0 || !strings.Contains(stderr, "outside workspace") {
		t.Fatalf("cd $WORKSPACE_ROOT/../../etc must be blocked, got exit=%d stderr=%q", code, stderr)
	}
}
