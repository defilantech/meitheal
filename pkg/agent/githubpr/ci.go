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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// CIConclusion summarizes all GitHub Actions check-runs and legacy commit
// statuses observed on a commit SHA.
type CIConclusion string

const (
	CINoChecks CIConclusion = "no-checks"
	CIPending  CIConclusion = "pending"
	CIPassed   CIConclusion = "passed"
	CIFailed   CIConclusion = "failed"
)

const (
	defaultJobLogMaxBytes = 12 * 1024
	maxCheckRunPages      = 10
)

// FailedCICheck describes one failing check-run or commit status context.
type FailedCICheck struct {
	Name       string
	JobID      int64
	Conclusion string
	DetailsURL string
	Summary    string
}

// CommitCIStatus is the aggregated CI picture for a single commit SHA.
type CommitCIStatus struct {
	State        CIConclusion
	TotalChecks  int
	PendingCount int
	FailedChecks []FailedCICheck
}

var linkNextRe = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// FetchCommitCIStatus queries both GitHub Check Runs (paginated) and legacy
// combined Commit Statuses for sha and aggregates them into a single verdict.
func (c *Client) FetchCommitCIStatus(
	ctx context.Context, owner, repo, sha, token string,
) (CommitCIStatus, error) {
	if owner == "" || repo == "" || sha == "" {
		return CommitCIStatus{}, fmt.Errorf("githubpr: owner, repo, and sha are required")
	}

	var out CommitCIStatus

	// 1. Check Runs (GitHub Actions and GitHub Apps).
	nextURL := fmt.Sprintf("%s/repos/%s/%s/commits/%s/check-runs?per_page=100",
		c.base(), owner, repo, url.PathEscape(sha))
	for page := 0; nextURL != "" && page < maxCheckRunPages; page++ {
		var resp struct {
			CheckRuns []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				DetailsURL string `json:"details_url"`
				HTMLURL    string `json:"html_url"`
				App        struct {
					Slug string `json:"slug"`
				} `json:"app"`
				Output struct {
					Title   string `json:"title"`
					Summary string `json:"summary"`
					Text    string `json:"text"`
				} `json:"output"`
			} `json:"check_runs"`
		}
		linkHeader, err := c.getJSONWithLink(ctx, nextURL, token, &resp)
		if err != nil {
			return CommitCIStatus{}, fmt.Errorf("githubpr: list check-runs: %w", err)
		}
		for _, cr := range resp.CheckRuns {
			out.TotalChecks++
			if cr.Status != "completed" {
				out.PendingCount++
				continue
			}
			switch strings.ToLower(strings.TrimSpace(cr.Conclusion)) {
			case "success", "neutral", "skipped":
				// green
			default:
				detailsURL := cr.DetailsURL
				if detailsURL == "" {
					detailsURL = cr.HTMLURL
				}
				var jobID int64
				if cr.App.Slug == "" || cr.App.Slug == "github-actions" {
					jobID = cr.ID
				}
				out.FailedChecks = append(out.FailedChecks, FailedCICheck{
					Name:       cr.Name,
					JobID:      jobID,
					Conclusion: cr.Conclusion,
					DetailsURL: detailsURL,
					Summary:    joinCheckOutput(cr.Output.Title, cr.Output.Summary, cr.Output.Text),
				})
			}
		}
		nextURL = parseNextLink(linkHeader)
	}

	// 2. Legacy Commit Statuses (CircleCI, Vercel, Codecov, etc.).
	statusURL := fmt.Sprintf("%s/repos/%s/%s/commits/%s/status",
		c.base(), owner, repo, url.PathEscape(sha))
	var combined struct {
		Statuses []struct {
			Context     string `json:"context"`
			State       string `json:"state"`
			Description string `json:"description"`
			TargetURL   string `json:"target_url"`
		} `json:"statuses"`
	}
	if err := c.getJSON(ctx, statusURL, token, &combined); err == nil {
		for _, st := range combined.Statuses {
			out.TotalChecks++
			switch strings.ToLower(strings.TrimSpace(st.State)) {
			case "success":
				// green
			case "pending":
				out.PendingCount++
			default:
				out.FailedChecks = append(out.FailedChecks, FailedCICheck{
					Name:       st.Context,
					Conclusion: st.State,
					DetailsURL: st.TargetURL,
					Summary:    st.Description,
				})
			}
		}
	}

	switch {
	case out.TotalChecks == 0:
		out.State = CINoChecks
	case out.PendingCount > 0:
		out.State = CIPending
	case len(out.FailedChecks) > 0:
		out.State = CIFailed
	default:
		out.State = CIPassed
	}
	return out, nil
}

// FetchActionsJobLogTail downloads the log for a GitHub Actions job and
// returns its trailing maxBytes bytes. Cross-host redirects (GitHub redirects
// to a signed Azure/blob URL) strip the Authorization header so credentials
// never leak and blob storage accepts the signed request cleanly.
func (c *Client) FetchActionsJobLogTail(
	ctx context.Context, owner, repo string, jobID int64, token string, maxBytes int,
) (string, error) {
	if owner == "" || repo == "" || jobID <= 0 {
		return "", fmt.Errorf("githubpr: owner, repo, and positive jobID are required")
	}
	if maxBytes <= 0 {
		maxBytes = defaultJobLogMaxBytes
	}

	target := fmt.Sprintf("%s/repos/%s/%s/actions/jobs/%d/logs", c.base(), owner, repo, jobID)
	origURL, err := url.Parse(target)
	if err != nil {
		return "", fmt.Errorf("githubpr: parse log url: %w", err)
	}

	baseClient := c.client()
	hc := &http.Client{
		Transport: baseClient.Transport,
		Timeout:   baseClient.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if !strings.EqualFold(req.URL.Host, origURL.Host) {
				req.Header.Del("Authorization")
			}
			return nil
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", fmt.Errorf("githubpr: build job log request: %w", err)
	}
	c.headers(req, token)

	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("githubpr: fetch job logs: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return "", &HTTPError{StatusCode: resp.StatusCode, Body: string(raw)}
	}
	// Cap total read at 4 MiB and return the trailing maxBytes.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", fmt.Errorf("githubpr: read job log: %w", err)
	}
	if len(raw) > maxBytes {
		raw = raw[len(raw)-maxBytes:]
	}
	return strings.TrimSpace(string(raw)), nil
}

// MarkPRReadyForReview converts a Draft pull request into Ready for Review via
// GitHub's GraphQL markPullRequestReadyForReview mutation.
func (c *Client) MarkPRReadyForReview(ctx context.Context, nodeID, token string) error {
	if strings.TrimSpace(nodeID) == "" {
		return fmt.Errorf("githubpr: pull request node_id is required")
	}
	endpoint := strings.TrimRight(c.base(), "/") + "/graphql"
	const readyMutation = `mutation($id: ID!) { ` +
		`markPullRequestReadyForReview(input: {pullRequestId: $id}) { pullRequest { isDraft } } }`
	payload := map[string]any{
		"query": readyMutation,
		"variables": map[string]any{
			"id": nodeID,
		},
	}
	blob, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("githubpr: marshal graphql: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(blob))
	if err != nil {
		return fmt.Errorf("githubpr: build graphql request: %w", err)
	}
	c.headers(req, token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("githubpr: graphql http: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("githubpr: read graphql response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return &HTTPError{StatusCode: resp.StatusCode, Body: string(raw)}
	}
	var out struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("githubpr: decode graphql response: %w", err)
	}
	if len(out.Errors) > 0 {
		return fmt.Errorf("githubpr: markPullRequestReadyForReview: %s", out.Errors[0].Message)
	}
	return nil
}

func (c *Client) getJSONWithLink(ctx context.Context, target, token string, out any) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}
	c.headers(req, token)
	resp, err := c.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("http: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", fmt.Errorf("read body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", &HTTPError{StatusCode: resp.StatusCode, Body: string(raw)}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return "", err
	}
	return resp.Header.Get("Link"), nil
}

func parseNextLink(header string) string {
	m := linkNextRe.FindStringSubmatch(header)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

func joinCheckOutput(title, summary, text string) string {
	var parts []string
	for _, s := range []string{title, summary, text} {
		s = strings.TrimSpace(s)
		if s != "" {
			parts = append(parts, s)
		}
	}
	joined := strings.Join(parts, "\n")
	if len(joined) > 2048 {
		joined = joined[:2048]
	}
	return joined
}
