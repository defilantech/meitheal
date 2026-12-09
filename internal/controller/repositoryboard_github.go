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

package controller

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/ghapp"
)

const (
	defaultGitHubAPIBase   = "https://api.github.com"
	maxBoardResponseBytes  = 4 << 20
	appTokenRefreshMargin  = 2 * time.Minute
	boardHTTPClientTimeout = 15 * time.Second
)

var meithealIssueBranchRe = regexp.MustCompile(`(?:^|/)issue-(\d+)(?:-[A-Za-z0-9._-]+)?$`)

type cachedAppToken struct {
	resourceVersion string
	token           string
	expiresAt       time.Time
}

type boardGitHubClient struct {
	httpClient *http.Client
	now        func() time.Time

	mu     sync.Mutex
	tokens map[string]cachedAppToken
}

func newBoardGitHubClient(hc *http.Client) *boardGitHubClient {
	if hc == nil {
		hc = &http.Client{Timeout: boardHTTPClientTimeout}
	}
	return &boardGitHubClient{
		httpClient: hc,
		now:        time.Now,
		tokens:     make(map[string]cachedAppToken),
	}
}

func (c *boardGitHubClient) resolveToken(
	ctx context.Context, apiBase string, secret *corev1.Secret,
) (string, error) {
	if secret == nil {
		return "", nil
	}
	if tok := strings.TrimSpace(string(secret.Data["token"])); tok != "" {
		return tok, nil
	}
	if tok := strings.TrimSpace(string(secret.Data["GITHUB_TOKEN"])); tok != "" {
		return tok, nil
	}
	appIDRaw := strings.TrimSpace(string(secret.Data["app-id"]))
	installIDRaw := strings.TrimSpace(string(secret.Data["installation-id"]))
	pemBytes := secret.Data["private-key.pem"]
	if len(pemBytes) == 0 {
		pemBytes = secret.Data["private-key"]
	}
	if appIDRaw == "" || installIDRaw == "" || len(pemBytes) == 0 {
		return "", errors.New("github auth secret must carry 'token' or ('app-id', 'installation-id', 'private-key.pem')")
	}

	cacheKey := secret.Namespace + "/" + secret.Name + "@" + apiBase
	now := c.now()
	c.mu.Lock()
	if cached, ok := c.tokens[cacheKey]; ok &&
		cached.resourceVersion == secret.ResourceVersion &&
		now.Add(appTokenRefreshMargin).Before(cached.expiresAt) {
		c.mu.Unlock()
		return cached.token, nil
	}
	c.mu.Unlock()

	appID, err := strconv.ParseInt(appIDRaw, 10, 64)
	if err != nil {
		return "", fmt.Errorf("parse github app-id: %w", err)
	}
	installID, err := strconv.ParseInt(installIDRaw, 10, 64)
	if err != nil {
		return "", fmt.Errorf("parse github installation-id: %w", err)
	}
	key, err := parseRSAPrivateKey(pemBytes)
	if err != nil {
		return "", err
	}
	tok, exp, err := ghapp.MintInstallationToken(ctx, c.httpClient, apiBase, appID, installID, key, now)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.tokens[cacheKey] = cachedAppToken{
		resourceVersion: secret.ResourceVersion,
		token:           tok,
		expiresAt:       exp,
	}
	c.mu.Unlock()
	return tok, nil
}

func parseRSAPrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("github app private key is not valid PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	anyKey, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("github app private key must be PKCS#1 or PKCS#8 RSA")
	}
	rsaKey, ok := anyKey.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("github app private key is not RSA")
	}
	return rsaKey, nil
}

func (c *boardGitHubClient) doJSON(
	ctx context.Context, targetURL, token, etag string, out any,
) (notModified bool, newETag string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return false, "", fmt.Errorf("github request build: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, "", fmt.Errorf("github request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotModified {
		return true, etag, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, "", fmt.Errorf("github API returned HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBoardResponseBytes)).Decode(out); err != nil {
		return false, "", fmt.Errorf("github API decode: %w", err)
	}
	return false, resp.Header.Get("ETag"), nil
}

type ghIssueItem struct {
	Number            int32          `json:"number"`
	Title             string         `json:"title"`
	HTMLURL           string         `json:"html_url"`
	AuthorAssociation string         `json:"author_association"`
	UpdatedAt         time.Time      `json:"updated_at"`
	User              *ghUser        `json:"user"`
	Labels            []ghLabel      `json:"labels"`
	PullRequest       map[string]any `json:"pull_request"`
}

type ghUser struct {
	Login string `json:"login"`
}

type ghLabel struct {
	Name string `json:"name"`
}

type ghPullItem struct {
	Number    int32     `json:"number"`
	Title     string    `json:"title"`
	Draft     bool      `json:"draft"`
	HTMLURL   string    `json:"html_url"`
	UpdatedAt time.Time `json:"updated_at"`
	Head      struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

type ghIssueEvent struct {
	Event string   `json:"event"`
	Actor *ghUser  `json:"actor"`
	Label *ghLabel `json:"label"`
}

type ghCollaboratorPermission struct {
	Permission string `json:"permission"`
}

func (c *boardGitHubClient) listOpenIssues(
	ctx context.Context, apiBase, repoSlug, token, etag string, syncCfg meithealv1alpha1.RepositoryBoardSync,
) (issues []meithealv1alpha1.SyncedIssue, newETag string, notModified bool, err error) {
	endpoint := fmt.Sprintf("%s/repos/%s/issues?state=open&per_page=100&sort=updated&direction=desc",
		strings.TrimRight(apiBase, "/"), repoSlug)
	var raw []ghIssueItem
	notModified, newETag, err = c.doJSON(ctx, endpoint, token, etag, &raw)
	if err != nil || notModified {
		return nil, newETag, notModified, err
	}

	limit := int(syncCfg.EffectiveMaxOpenIssues())
	out := make([]meithealv1alpha1.SyncedIssue, 0, len(raw))
	for _, item := range raw {
		if item.PullRequest != nil {
			continue
		}
		labels := make([]string, 0, len(item.Labels))
		for _, l := range item.Labels {
			if l.Name != "" {
				labels = append(labels, l.Name)
			}
		}
		if !matchesLabelFilters(labels, syncCfg.IncludeLabels, syncCfg.ExcludeLabels) {
			continue
		}
		author := ""
		if item.User != nil {
			author = item.User.Login
		}
		var updated *metav1.Time
		if !item.UpdatedAt.IsZero() {
			t := metav1.NewTime(item.UpdatedAt)
			updated = &t
		}
		out = append(out, meithealv1alpha1.SyncedIssue{
			Number:            item.Number,
			Title:             item.Title,
			HTMLURL:           item.HTMLURL,
			Author:            author,
			AuthorAssociation: item.AuthorAssociation,
			Labels:            labels,
			UpdatedAt:         updated,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, newETag, false, nil
}

func (c *boardGitHubClient) listOpenPRs(
	ctx context.Context, apiBase, repoSlug, token, etag string,
) (prs []meithealv1alpha1.SyncedPullRequest, newETag string, notModified bool, err error) {
	endpoint := fmt.Sprintf("%s/repos/%s/pulls?state=open&per_page=100&sort=updated&direction=desc",
		strings.TrimRight(apiBase, "/"), repoSlug)
	var raw []ghPullItem
	notModified, newETag, err = c.doJSON(ctx, endpoint, token, etag, &raw)
	if err != nil || notModified {
		return nil, newETag, notModified, err
	}

	out := make([]meithealv1alpha1.SyncedPullRequest, 0, len(raw))
	for _, item := range raw {
		var updated *metav1.Time
		if !item.UpdatedAt.IsZero() {
			t := metav1.NewTime(item.UpdatedAt)
			updated = &t
		}
		out = append(out, meithealv1alpha1.SyncedPullRequest{
			Number:      item.Number,
			Title:       item.Title,
			Draft:       item.Draft,
			HTMLURL:     item.HTMLURL,
			HeadBranch:  item.Head.Ref,
			LinkedIssue: extractIssueFromBranch(item.Head.Ref),
			UpdatedAt:   updated,
		})
	}
	return out, newETag, false, nil
}

// verifyLabelMaintainer checks the GitHub issue timeline for the most recent
// "labeled" event adding targetLabel and verifies the actor has write,
// maintain, or admin permission on the repository. Fails closed on any error.
func (c *boardGitHubClient) verifyLabelMaintainer(
	ctx context.Context, apiBase, repoSlug, token string, issueNum int32, targetLabel string,
) (bool, string, error) {
	eventsURL := fmt.Sprintf("%s/repos/%s/issues/%d/events?per_page=100",
		strings.TrimRight(apiBase, "/"), repoSlug, issueNum)
	var events []ghIssueEvent
	if _, _, err := c.doJSON(ctx, eventsURL, token, "", &events); err != nil {
		return false, "", err
	}
	actor := ""
	for _, ev := range events {
		if ev.Event == "labeled" && ev.Label != nil &&
			strings.EqualFold(ev.Label.Name, targetLabel) &&
			ev.Actor != nil && ev.Actor.Login != "" {
			actor = ev.Actor.Login
		}
	}
	if actor == "" {
		return false, "", nil
	}
	permURL := fmt.Sprintf("%s/repos/%s/collaborators/%s/permission",
		strings.TrimRight(apiBase, "/"), repoSlug, url.PathEscape(actor))
	var perm ghCollaboratorPermission
	if _, _, err := c.doJSON(ctx, permURL, token, "", &perm); err != nil {
		return false, actor, err
	}
	switch perm.Permission {
	case "admin", "maintain", "write":
		return true, actor, nil
	default:
		return false, actor, nil
	}
}

func matchesLabelFilters(issueLabels, include, exclude []string) bool {
	if len(include) > 0 {
		matched := false
		for _, want := range include {
			if hasLabelFold(issueLabels, want) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	for _, ban := range exclude {
		if hasLabelFold(issueLabels, ban) {
			return false
		}
	}
	return true
}

func hasLabelFold(labels []string, target string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, target) {
			return true
		}
	}
	return false
}

func extractIssueFromBranch(branch string) int32 {
	m := meithealIssueBranchRe.FindStringSubmatch(branch)
	if len(m) != 2 {
		return 0
	}
	n, err := strconv.ParseInt(m[1], 10, 32)
	if err != nil || n <= 0 {
		return 0
	}
	return int32(n)
}
