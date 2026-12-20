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
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchCommitCIStatusAndJobLogRedirectStripsAuth(t *testing.T) {
	var blobSawAuth string
	blobSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		blobSawAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("line1\nline2\nERROR: lint failed on foo.go:42\n"))
	}))
	defer blobSrv.Close()

	var readyNodeID string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/defilantech/infercost/commits/sha123/check-runs":
			_, _ = w.Write([]byte(`{
				"check_runs": [
					{"id": 101, "name": "test", "status": "completed",
					 "conclusion": "success", "app": {"slug": "github-actions"}},
					{"id": 202, "name": "lint", "status": "completed",
					 "conclusion": "failure", "html_url": "https://github.com/x/y/runs/202",
					 "app": {"slug": "github-actions"},
					 "output": {"title": "golangci-lint", "summary": "1 issue"}}
				]
			}`))
		case r.URL.Path == "/repos/defilantech/infercost/commits/sha123/status":
			_, _ = w.Write([]byte(`{"statuses": []}`))
		case r.URL.Path == "/repos/defilantech/infercost/actions/jobs/202/logs":
			http.Redirect(w, r, blobSrv.URL+"/signed-log", http.StatusFound)
		case r.URL.Path == "/graphql":
			var req struct {
				Variables struct {
					ID string `json:"id"`
				} `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			readyNodeID = req.Variables.ID
			_, _ = w.Write([]byte(`{"data":{"markPullRequestReadyForReview":{"pullRequest":{"isDraft":false}}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()

	c := &Client{BaseURL: apiSrv.URL, HTTPClient: apiSrv.Client()}
	st, err := c.FetchCommitCIStatus(context.Background(), "defilantech", "infercost", "sha123", "ghs_secret")
	if err != nil {
		t.Fatalf("FetchCommitCIStatus failed: %v", err)
	}
	if st.State != CIFailed || st.TotalChecks != 2 || len(st.FailedChecks) != 1 {
		t.Fatalf("unexpected CI status: %+v", st)
	}
	if st.FailedChecks[0].JobID != 202 || st.FailedChecks[0].Name != "lint" {
		t.Fatalf("unexpected failed check: %+v", st.FailedChecks[0])
	}

	logTail, err := c.FetchActionsJobLogTail(context.Background(), "defilantech", "infercost", 202, "ghs_secret", 1024)
	if err != nil {
		t.Fatalf("FetchActionsJobLogTail failed: %v", err)
	}
	if blobSawAuth != "" {
		t.Fatalf("Authorization header leaked across cross-host redirect: %q", blobSawAuth)
	}
	if !strings.Contains(logTail, "ERROR: lint failed") {
		t.Fatalf("unexpected log tail: %q", logTail)
	}

	if err := c.MarkPRReadyForReview(context.Background(), "PR_kwDO123", "ghs_secret"); err != nil {
		t.Fatalf("MarkPRReadyForReview failed: %v", err)
	}
	if readyNodeID != "PR_kwDO123" {
		t.Fatalf("expected node id PR_kwDO123, got %q", readyNodeID)
	}
}
