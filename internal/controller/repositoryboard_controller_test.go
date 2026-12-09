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
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

const boardTestNS = "default"

var _ = Describe("RepositoryBoardReconciler", func() {
	var newBoardReconciler func(hc *http.Client) *RepositoryBoardReconciler

	BeforeEach(func() {
		newBoardReconciler = func(hc *http.Client) *RepositoryBoardReconciler {
			return &RepositoryBoardReconciler{
				Client:     k8sClient,
				APIReader:  k8sClient,
				Scheme:     k8sClient.Scheme(),
				HTTPClient: hc,
			}
		}
	})

	It("syncs issues/PRs with ETag 304 reuse, filters PRs and excluded labels, and links Workloads", func() {
		var issue304Count atomic.Int32
		var pr304Count atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/defilantech/dluth/issues":
				if r.Header.Get("If-None-Match") == `"issues-v1"` {
					issue304Count.Add(1)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", `"issues-v1"`)
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number":             42,
						"title":              "Add Qwen4 KV cache guard",
						"html_url":           "https://github.com/defilantech/dluth/issues/42",
						"author_association": "OWNER",
						"user":               map[string]any{"login": "Defilan"},
						"labels":             []map[string]any{{"name": "enhancement"}},
						"updated_at":         "2026-12-09T10:00:00Z",
					},
					{
						"number":     43,
						"title":      "Ignored wontfix issue",
						"labels":     []map[string]any{{"name": "wontfix"}},
						"updated_at": "2026-12-09T10:00:00Z",
					},
					{
						"number":       44,
						"title":        "PR entry returned by /issues must be ignored",
						"pull_request": map[string]any{"url": "https://api.github.com/repos/defilantech/dluth/pulls/44"},
					},
				})
			case "/repos/defilantech/dluth/pulls":
				if r.Header.Get("If-None-Match") == `"prs-v1"` {
					pr304Count.Add(1)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", `"prs-v1"`)
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number":     44,
						"title":      "feat: Qwen4 KV cache guard",
						"draft":      true,
						"html_url":   "https://github.com/defilantech/dluth/pull/44",
						"head":       map[string]any{"ref": "meitheal/dluth-issue-42/issue-42"},
						"updated_at": "2026-12-09T10:05:00Z",
					},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(srv.Close)

		board := &meithealv1alpha1.RepositoryBoard{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "board-dluth-etag",
				Namespace: boardTestNS,
			},
			Spec: meithealv1alpha1.RepositoryBoardSpec{
				Repo:       "defilantech/dluth",
				APIBaseURL: srv.URL,
				Sync: meithealv1alpha1.RepositoryBoardSync{
					ExcludeLabels: []string{"wontfix"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, board)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, board) })

		reconciler := newBoardReconciler(srv.Client())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: board.Name, Namespace: boardTestNS}}

		// First sync: 200 OK populates status + ETags.
		res, err := reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(meithealv1alpha1.DefaultBoardPollInterval))

		var fresh meithealv1alpha1.RepositoryBoard
		Expect(k8sClient.Get(ctx, req.NamespacedName, &fresh)).To(Succeed())
		Expect(fresh.Status.OpenIssues).To(Equal(int32(1)))
		Expect(fresh.Status.Issues).To(HaveLen(1))
		Expect(fresh.Status.Issues[0].Number).To(Equal(int32(42)))
		Expect(fresh.Status.IssuesETag).To(Equal(`"issues-v1"`))
		Expect(fresh.Status.OpenPRs).To(Equal(int32(1)))
		Expect(fresh.Status.PullRequests[0].LinkedIssue).To(Equal(int32(42)))
		Expect(fresh.Status.PRsETag).To(Equal(`"prs-v1"`))
		Expect(apimeta.IsStatusConditionTrue(fresh.Status.Conditions, boardCondSynced)).To(BeTrue())

		// Second sync: server receives If-None-Match and answers 304; snapshot preserved.
		_, err = reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(issue304Count.Load()).To(Equal(int32(1)))
		Expect(pr304Count.Load()).To(Equal(int32(1)))

		Expect(k8sClient.Get(ctx, req.NamespacedName, &fresh)).To(Succeed())
		Expect(fresh.Status.OpenIssues).To(Equal(int32(1)))
		Expect(fresh.Status.OpenPRs).To(Equal(int32(1)))
	})

	It("mints and caches GitHub App installation tokens from gitHubAuthSecretRef", func() {
		privKey, err := rsa.GenerateKey(rand.Reader, 2048)
		Expect(err).NotTo(HaveOccurred())
		pemBytes := pem.EncodeToMemory(&pem.Block{
			Type:  "RSA PRIVATE KEY",
			Bytes: x509.MarshalPKCS1PrivateKey(privKey),
		})

		var mintCalls atomic.Int32
		var authSeen atomic.Int32
		const mintedValue = "minted-install-value"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/app/installations/999/access_tokens":
				mintCalls.Add(1)
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"token":      mintedValue,
					"expires_at": time.Now().Add(1 * time.Hour).UTC().Format(time.RFC3339),
				})
			case "/repos/defilantech/meitheal/issues", "/repos/defilantech/meitheal/pulls":
				if r.Header.Get("Authorization") == "Bearer "+mintedValue {
					authSeen.Add(1)
				}
				_ = json.NewEncoder(w).Encode([]any{})
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(srv.Close)

		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "ghapp-board-secret",
				Namespace: boardTestNS,
			},
			Data: map[string][]byte{
				"app-id":          []byte("12345"),
				"installation-id": []byte("999"),
				"private-key.pem": pemBytes,
			},
		}
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, secret) })

		board := &meithealv1alpha1.RepositoryBoard{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "board-ghapp-auth",
				Namespace: boardTestNS,
			},
			Spec: meithealv1alpha1.RepositoryBoardSpec{
				Repo:                "defilantech/meitheal",
				APIBaseURL:          srv.URL,
				GitHubAuthSecretRef: &corev1.LocalObjectReference{Name: secret.Name},
			},
		}
		Expect(k8sClient.Create(ctx, board)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, board) })

		reconciler := newBoardReconciler(srv.Client())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: board.Name, Namespace: boardTestNS}}

		// Two reconciles should mint only once and authenticate all 4 API calls.
		_, err = reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		_, err = reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		Expect(mintCalls.Load()).To(Equal(int32(1)))
		Expect(authSeen.Load()).To(Equal(int32(4)))
	})

	It("auto-dispatches only when AutoDispatchLabel was applied by a verified maintainer", func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/defilantech/llmkube/issues":
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number":     10,
						"title":      "Maintainer approved issue",
						"labels":     []map[string]any{{"name": "meitheal/ready"}},
						"updated_at": "2026-12-09T10:00:00Z",
					},
					{
						"number":     11,
						"title":      "Untrusted contributor issue",
						"labels":     []map[string]any{{"name": "meitheal/ready"}},
						"updated_at": "2026-12-09T10:00:00Z",
					},
				})
			case "/repos/defilantech/llmkube/pulls":
				_ = json.NewEncoder(w).Encode([]any{})
			case "/repos/defilantech/llmkube/issues/10/events":
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"event": "labeled",
						"actor": map[string]any{"login": "Defilan"},
						"label": map[string]any{"name": "meitheal/ready"},
					},
				})
			case "/repos/defilantech/llmkube/issues/11/events":
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"event": "labeled",
						"actor": map[string]any{"login": "external-user"},
						"label": map[string]any{"name": "meitheal/ready"},
					},
				})
			case "/repos/defilantech/llmkube/collaborators/Defilan/permission":
				_ = json.NewEncoder(w).Encode(map[string]any{"permission": "admin"})
			case "/repos/defilantech/llmkube/collaborators/external-user/permission":
				_ = json.NewEncoder(w).Encode(map[string]any{"permission": "read"})
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(srv.Close)

		board := &meithealv1alpha1.RepositoryBoard{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "board-llmkube-auto",
				Namespace: boardTestNS,
			},
			Spec: meithealv1alpha1.RepositoryBoardSpec{
				Repo:          "defilantech/llmkube",
				DefaultBranch: "main",
				APIBaseURL:    srv.URL,
				GateProfile: &meithealv1alpha1.GateProfile{
					Language: meithealv1alpha1.GateLanguageGo,
				},
				Defaults: meithealv1alpha1.RepositoryBoardDefaults{
					PlannerAgentRef: &corev1.LocalObjectReference{Name: "planner-local"},
					CoderAgentRef:   &corev1.LocalObjectReference{Name: "coder-local"},
					ReviewerAgentRefs: []corev1.LocalObjectReference{
						{Name: "reviewer-qwen38fn"},
					},
				},
				Sync: meithealv1alpha1.RepositoryBoardSync{
					AutoDispatchLabel: "meitheal/ready",
				},
			},
		}
		Expect(k8sClient.Create(ctx, board)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, board) })

		reconciler := newBoardReconciler(srv.Client())
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: board.Name, Namespace: boardTestNS}}

		_, err := reconciler.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		// Issue #10 (maintainer Defilan) MUST have created a Workload with fail-closed cloud planners.
		var wl10 meithealv1alpha1.Workload
		Expect(k8sClient.Get(ctx, types.NamespacedName{
			Name:      "board-llmkube-auto-issue-10",
			Namespace: boardTestNS,
		}, &wl10)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, &wl10) })

		Expect(wl10.Spec.Repo).To(Equal("defilantech/llmkube"))
		Expect(wl10.Spec.Issues).To(Equal([]int32{10}))
		Expect(wl10.Spec.BoardRef).NotTo(BeNil())
		Expect(wl10.Spec.BoardRef.Name).To(Equal(board.Name))
		Expect(wl10.Spec.AllowCloudPlanners).NotTo(BeNil())
		Expect(*wl10.Spec.AllowCloudPlanners).To(BeFalse())
		Expect(wl10.Spec.PlannerAgentRef.Name).To(Equal("planner-local"))
		Expect(wl10.Spec.CoderAgentRef.Name).To(Equal("coder-local"))
		Expect(wl10.Spec.GateProfile.Language).To(Equal(meithealv1alpha1.GateLanguageGo))

		// Issue #11 (external-user with read permission) MUST NOT have created a Workload.
		var wl11 meithealv1alpha1.Workload
		err = k8sClient.Get(ctx, types.NamespacedName{
			Name:      "board-llmkube-auto-issue-11",
			Namespace: boardTestNS,
		}, &wl11)
		Expect(err).To(HaveOccurred())

		// Board status must report UntrustedLabelActor for #11 and link #10 -> workload.
		var fresh meithealv1alpha1.RepositoryBoard
		Expect(k8sClient.Get(ctx, req.NamespacedName, &fresh)).To(Succeed())
		Expect(fresh.Status.Issues).To(HaveLen(2))
		Expect(fresh.Status.Issues[0].WorkloadName).To(Equal("board-llmkube-auto-issue-10"))
		Expect(fresh.Status.Issues[1].WorkloadName).To(BeEmpty())
		cond := apimeta.FindStatusCondition(fresh.Status.Conditions, boardCondAutoDispatch)
		Expect(cond).NotTo(BeNil())
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal("UntrustedLabelActor"))
		Expect(cond.Message).To(ContainSubstring("#11"))
	})
})
