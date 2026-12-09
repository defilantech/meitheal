# Proposal: Meitheal Command Center — In-Cluster Planner, `Decision` CRD, `opencode serve` Driver, and Multi-Repo Kanban Board

**Status:** Approved for Phase 1 implementation (2026-12-08)  
**Target repo:** `defilantech/meitheal` (`meitheal.dev/v1alpha1`, consuming `defilantech/llmkube`)  
**Scope:** Phase 1 (in-cluster Planner/Slicer, `Decision` CRD, direct `opencode serve` driver, hardening) + Phase 2 (`RepositoryBoard` CRD, multi-repo GitHub sync, `cmd/meitheal-board` Command Center)  
**Follow-on:** Phase 3 (`defilantech/llmkube` multi-node `TopologyPool` for 3× GB10 ring modes + `ModelRouter` live slot occupancy)

---

## 1. Problem & Evidence

As of `v0.1.2`, Meitheal ships a Kubernetes-native execution and verification harness (`Workload`, `AgenticTask`, `Agent`, `FleetNode`, `GateProfile`, `ModelProfile`), sliced integration and deterministic cross-slice reconciliation (`integrate`, `reconcile`, `pkg/slicer`), GitHub App token minting (`pkg/ghapp`), and CLI orchestration (`pkg/cli/intents.go`, `pkg/cli/intents_lint.go`, `pkg/cli/slice_planner.go`, `pkg/cli/run_stages.go`, `pkg/cli/run_decisions.go`, `pkg/cli/run_answers.go`).

Running the fleet across multiple Defilan repositories (`LLMKube`, `dluth`, `meitheal`, `metal-virtio`) still feels slow and manual for four structural reasons:

1. **The orchestrator brain still lives on a workstation.** `meitheal intents` / `meitheal slice` run from a local CLI checkout, `meitheal run` drives a local `queue.yaml` and parks `Decision` YAML files on local disk, and `opencode-queue` runs as a separate shell loop outside the operator.
2. **Parallel coding is bottlenecked on single-stream runs and manual conflict avoidance.** Two concurrent tasks touching the same file collide at merge (`#1738` / `#1739`), and local queue files prevent fanning work out elastically across the standalone GB10 (4–5 concurrent coders), Strix Halo, docked Macs, and future GB10 Swarm Mode.
3. **The `opencode` seam is fragmented.** Third-party wrappers (Cezar, OpenHands ACP) broke on `opencode 2.x` by opening allow-all sessions, hardcoding the `build` agent, and dropping `form.created` mid-run questions. Driving `opencode serve` directly from `meitheal-agent` closes this seam permanently.
4. **There is no single multi-repo cockpit.** Assigning a GitHub issue to a local planner (`DSv4.1` / `Qwen 3.8 FN`) vs. cloud gateway (`Neon`), approving slices, answering mid-run agent questions, and tracking `Verify → Qwen 3.8 FN Review → PR` requires switching between GitHub, `kubectl`, local YAML files, and terminal logs.

### Goal

Turn `meitheal` into a single, Kubernetes-native virtual-coder control plane where a maintainer opens one Kanban dashboard across chosen GitHub repositories, triggers **Local or Neon planning** on an issue, approves a concise slice plan, lets parallel local coders execute under `opencode serve` or the native Go loop, answers any mid-run questions inline, and reviews clean PRs opened after deterministic gates + **Qwen 3.8 Flash Next** review pass.

### Non-Goals (Phases 1–2)

- **No second database.** Kubernetes etcd (via CRDs and Informers) is the sole state store.
- **No new cloud provider protocol.** Cloud models (including Gemini 4 Neon) route through the existing OpenAI-compatible gateway using `AgentProviderCloudProxy` (`provider: cloud-proxy`), behind `--allow-cloud-providers` and per-Workload / per-Board sovereignty gates.
- **No multi-node ring switching in this proposal.** GB10 ring topology switching (`architect` / `hybrid` / `swarm`) and live slot scraping live in `defilantech/llmkube` (Phase 3); `meitheal-board` displays read-only LLMKube fleet status in Phase 2 and adds the switcher control in Phase 3.
- **No idea-to-issue authoring.** Planning starts from an existing GitHub issue (or an explicit `Workload.spec.intent`).

---

## 2. System Architecture

```mermaid
flowchart LR
    GH["GitHub Repos\n(LLMKube, dluth, meitheal, ...)"] -->|ETag poll / webhook| RS["RepositoryBoard\nController"]
    RS -->|Backlog projection| UI["meitheal-board\n(Go + Embedded SPA + SSE)"]
    UI -->|Create / patch CRDs\nAnswer Decisions| K8S[("Kubernetes API\nmeitheal.dev/v1alpha1")]
    LLMK[("LLMKube CRDs\ninference.llmkube.dev")] -.->|Read-only Informers\nFleet Strip| UI

    K8S --> WC["WorkloadReconciler"]
    WC -->|1. Plan| PLAN["AgenticTask: plan\n(Local DSv4.1 or Neon Gateway)"]
    PLAN -->|SlicePlan YAML| DEC["Decision CRD\n(plan-approval / unsliceable)"]
    DEC -->|Approved| WC

    WC -->|2. Fan-out disjoint slices\nauto-serialize overlaps| CODE["AgenticTask: issue-fix\n(opencode serve / native)"]
    CODE -->|form.created| DEC
    CODE -->|3. Multi-slice only| INT["integrate → reconcile\n(PinnedCheck)"]
    INT --> VER["AgenticTask: verify\n(Go / Rust / Metal Gate)"]
    CODE -->|Single-slice| VER
    VER -->|GATE-PASS| REV["AgenticTask: review\n(Qwen 3.8 FN on Strix)"]
    REV -->|NO-GO r<=max| CODE
    REV -->|GO| PR["Open clean PR\n(ownsClaim fenced)"]
```

### Key Architectural Principles

1. **Zero split-brain state:** `meitheal-board` holds no persistent database. Every Kanban column, decision badge, and live progress bar is a direct projection of Kubernetes objects (`RepositoryBoard`, `Workload`, `AgenticTask`, `Decision`, `FleetNode`, plus read-only LLMKube `InferenceService`, `ModelRouter`, and `MetalNode`).
2. **Independent grading invariant (carried from Proposal #1651):** The planner that decomposes an issue never grades the resulting diff. Deterministic gates (`verify` + `PinnedCheck`) and an independent reviewer model (`Qwen 3.8 Flash Next` on Strix Halo, with optional escalation tier) adjudicate every branch.
3. **Human-owned decisions:** Agents may *park* a `Decision`, never *answer* one. Enforced structurally by Kubernetes RBAC and validating webhook immutability.

---

## 3. Phase 1 — In-Cluster Planner, `Decision` CRD, and `opencode serve` Driver

### 3.1 CRD Additions & Modifications (`api/v1alpha1/`)

#### A. New CRD: `Decision` (`api/v1alpha1/decision_types.go`)

Promotes `pkg/cli/run_decisions.go`'s local YAML struct into a namespaced Kubernetes CRD so CLI (`meitheal decisions`), operator, `meitheal-agent`, and `meitheal-board` share one durable queue. Includes every existing `Park*` kind from `pkg/cli/run_stages.go` (`escalate`, `adjudicate`, `needs-decision`, `needs-split`) alongside the new Command Center kinds (`plan-approval`, `unsliceable`, `opencode-form`).

```go
// +kubebuilder:validation:Enum=plan-approval;unsliceable;opencode-form;needs-decision;needs-split;adjudicate;escalate
type DecisionKind string

const (
	DecisionKindPlanApproval  DecisionKind = "plan-approval"
	DecisionKindUnsliceable   DecisionKind = "unsliceable"
	DecisionKindOpenCodeForm  DecisionKind = "opencode-form"
	DecisionKindNeedsDecision DecisionKind = "needs-decision"
	DecisionKindNeedsSplit    DecisionKind = "needs-split"
	DecisionKindAdjudicate    DecisionKind = "adjudicate"
	DecisionKindEscalate      DecisionKind = "escalate"
)

// +kubebuilder:validation:Enum=Pending;Answered;Applied;Expired;Dismissed
type DecisionPhase string

type DecisionSpec struct {
	// WorkloadRef optionally names the owning Workload (ownerReference set for GC
	// when a Workload owns the decision).
	// +optional
	WorkloadRef *corev1.LocalObjectReference `json:"workloadRef,omitempty"`

	// TaskRef optionally names the specific AgenticTask (e.g. an active opencode-form).
	// +optional
	TaskRef *corev1.LocalObjectReference `json:"taskRef,omitempty"`

	// Repo and Issue identify the GitHub context for UI grouping.
	// +optional
	Repo string `json:"repo,omitempty"`
	// +kubebuilder:validation:Minimum=0
	// +optional
	Issue int32 `json:"issue,omitempty"`

	// Stage mirrors run_stages (plan, watch, verify, review).
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Stage string `json:"stage"`

	// Kind discriminates the decision workflow and allowed options.
	// +kubebuilder:validation:Required
	Kind DecisionKind `json:"kind"`

	// Summary is a short human-readable prompt shown on the Kanban card.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Summary string `json:"summary"`

	// Evidence holds structured key-value context (diff links, gate logs,
	// form schema JSON for opencode-form, or UNSLICEABLE premise details).
	// +optional
	Evidence map[string]string `json:"evidence,omitempty"`

	// Options lists discrete choices offered to the human
	// (e.g. ["approve", "replan-neon", "abort"] or form option IDs).
	// Empty means any non-blank answer is accepted.
	// +optional
	Options []string `json:"options,omitempty"`

	// PlanSnapshot carries the proposed SlicePlan for kind=plan-approval,
	// allowing the UI to render and optionally return an edited SlicePlan.
	// +optional
	PlanSnapshot *SlicePlanSpec `json:"planSnapshot,omitempty"`

	// Resolution is populated ONLY by a human (via meitheal-board or `meitheal decisions answer`).
	// Forbidden at CREATE time and immutable once set (enforced by validating webhook).
	// +optional
	Resolution *DecisionResolution `json:"resolution,omitempty"`
}

type DecisionResolution struct {
	// Answer is the chosen option or free-text form answer.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Answer string `json:"answer"`

	// EditedPlan optionally overrides PlanSnapshot when Answer == "approve".
	// +optional
	EditedPlan *SlicePlanSpec `json:"editedPlan,omitempty"`

	// Note carries optional human guidance appended to a re-plan or revision pass.
	// +optional
	Note string `json:"note,omitempty"`

	// AnsweredBy records the authenticated user or CLI identity.
	// +optional
	AnsweredBy string `json:"answeredBy,omitempty"`

	// AnsweredAt records when the resolution was submitted.
	// +optional
	AnsweredAt *metav1.Time `json:"answeredAt,omitempty"`
}

type DecisionStatus struct {
	// Phase tracks Pending -> Answered -> Applied (or Expired/Dismissed).
	// +optional
	Phase DecisionPhase `json:"phase,omitempty"`
	// AppliedAt records when the controller/agent consumed the answer.
	// +optional
	AppliedAt *metav1.Time `json:"appliedAt,omitempty"`
	// Conditions track delivery/consumption errors (e.g. opencode session gone).
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}
```

**Security boundary on `Decision`:** `meitheal-agent` and `meitheal-coder` RBAC grant `create, get, list, watch` on `decisions` and `get, update, patch` on `decisions/status` only—**never `update` or `patch` on `decisions` (`spec`)**. The validating webhook rejects any `Decision` created with a pre-populated `spec.resolution`, validates `spec.resolution.answer` against `spec.options` (including `decide: <text>` when `decide` is offered, matching `pkg/cli/run_decisions.go`), validates any `SlicePlanSpec` file paths, and rejects mutations to `spec.resolution` once set.

---

#### B. `Workload` Extensions (`api/v1alpha1/workload_types.go`)

Existing `WorkloadPhase` (`Planning`, `Planned`, `Dispatched`, `Completed`, `Failed`) fits the lifecycle cleanly without breaking existing enum consumers. Additions to `WorkloadSpec` and `WorkloadStatus`:

- `PlannerAgentRef *corev1.LocalObjectReference` — selects the `Agent` (`role=planner`) that reads the repository and emits a `SlicePlanSpec`.
- `AllowCloudPlanners *bool` — gates non-local planners (e.g. Neon via `cloud-proxy`). Defaults **closed (`false`)** unless explicitly opted in per `Workload` or `RepositoryBoard`, and remains subordinate to the operator's `--allow-cloud-providers` kill switch.
- `RequirePlanApproval *bool` — pauses the Workload in `Phase=Planned` with a `Decision(kind=plan-approval)` before fanning out coder tasks. Defaults `true`.
- `BoardRef *corev1.LocalObjectReference` — links the Workload back to the `RepositoryBoard` that created it.
- `ApprovedPlan *SlicePlanSpec` — locks in the validated (or human-edited) slice plan on transition `Planned → Dispatched`.
- `WorkloadStatus`: adds `ActivePlan *SlicePlanSpec`, `PullRequestURL string`, and `PendingDecisions int32`.

---

#### C. `AgenticTask` Extensions (`api/v1alpha1/agentictask_types.go`)

1. **Add `AgenticTaskKindPlan = "plan"`** to `AgenticTaskKind`.
2. **Add `LiveProgress *TaskLiveProgress` to `AgenticTaskStatus`** (`currentTurn`, `outputTokens`, `lastTool`, `lastEventAt`, `waitingDecisionRef`) so live generation vs. wedged loops is visible on the Kanban card.
3. **Add `OwnedFiles []string` to `AgenticTaskPayload`** so active `issue-fix` tasks declare their exact file lock set for cross-workload overlap checks.

---

#### D. `Agent` Extensions (`api/v1alpha1/agent_types.go`)

Add `Runtime ExecutorRuntime` (`native` | `opencode-serve`, default `native`) and `OpenCode *OpenCodeSpec` (`agentProfile`, `binaryPath`, `expectedVersion`, `permissionPolicy`: `deny-unlisted` | `ask`, `modelAlias`).

##### Example: Neon Planner Agent (Using Existing Gateway)

```yaml
apiVersion: meitheal.dev/v1alpha1
kind: Agent
metadata:
  name: planner-neon
  namespace: meitheal-system
spec:
  role: planner
  provider: cloud-proxy
  providerConfig:
    baseURL: "http://model-router.default.svc:8080/v1"
    model: "gemini-4-neon"
    apiKeySecretRef:
      name: gateway-api-key
      key: api-key
  runtime: opencode-serve
  openCode:
    agentProfile: plan
    expectedVersion: "2.3.2"
    permissionPolicy: deny-unlisted
  tools: ["read_file", "grep", "glob", "git_log", "submit_result"]
  maxTurns: 30
  maxOutputTokens: 16384
  requestTimeoutSeconds: 900
```

---

### 3.2 Planner Workflow, Validation & File-Overlap Serialization

1. **Repo-Grounded Planning:** Upgrades `pkg/cli/slice_planner.go` and `pkg/cli/intents.go` into an in-cluster read-only `plan` task that reads actual repository files, runs the intent linter checks (`pkg/cli/intents_lint.go`), classifies premises, pre-makes design decisions, demands concrete failing test cases (`requiredTest`), and emits `SlicePlanSpec` (1 slice for focused issues; 2–4 disjoint slices for multi-part issues).
2. **Adversarial Validation of Model Output:** `WorkloadReconciler` validates all `slices[].files` (clean repo-relative paths, no `..`, no leading `/`, no `.git/`), caps slice count (`<= 8`), rejects invalid prefix pins, and parks `Decision(kind=unsliceable)` when the planner refuses on an externally-empirical premise.
3. **Cross-Slice & Cross-Workload Overlap Serialization:** If two active Workloads on the same repo claim overlapping file paths, the newer Workload's coder task automatically chains behind the active Workload via `DependsOn` (surfacing `WaitingFileLock` condition) rather than colliding at merge.
4. **1-Slice vs. Multi-Slice Expansion:** 1 slice emits `code → verify → review`; 2+ slices emit parallel `code-<slice>` → `integrate` → `reconcile` (`PinnedCheck`) → `verify` → `review` (`Qwen 3.8 FN`, with `MaxReviewIterations` loop and optional escalation).

---

### 3.3 Direct `opencode serve` Driver & Execution Hardening

- **Loopback per-task server (`pkg/agent/opencode_driver.go`):** Spawns pinned `opencode serve --port 0 --cwd <worktree>` on `127.0.0.1` with a generated `opencode.json` pointing exclusively at the resolved LLMKube/gateway URL. Calls `POST /api/session/{id}/agent`, `POST /api/session/{id}/model`, enforces `deny-unlisted` permissions, streams SSE turn/token heartbeats into `AgenticTask.Status.LiveProgress`, and relays `form.created` events into `Decision(kind=opencode-form)` → `POST /api/session/{id}/form`.
- **Pre-push `ownsClaim` fencing:** Live `GET` of `(assignedNode, attempt, claimedAt)` immediately before `git push` and PR creation prevents a waking MacBook from overwriting a re-dispatched attempt. On `always-on=false` FleetNodes, expiries before `Running` do not burn `claimExpiryLimit`.
- **Deterministic `PRBody` renderer:** Builds the PR description from `SlicePlan.Contract`, changed files, verify-gate scorecard, `PinnedCheck`, `Qwen 3.8 FN` verdict, single `Fixes #<N>`, and `Assisted-by:` disclosure.

---

## 4. Phase 2 — `RepositoryBoard` CRD & `meitheal-board` Command Center

### 4.1 New CRD: `RepositoryBoard` (`api/v1alpha1/repositoryboard_types.go`)

Enrolls GitHub repositories (`defilantech/LLMKube`, `defilantech/dluth`, `defilantech/meitheal`, `defilantech/metal-virtio`) with per-repo `GateProfile` (Go, Rust + `tools/mutants.sh cpu`, etc.), `GitHubAuthSecretRef` (reusing `pkg/ghapp`), default Planner/Coder/Escalation/Verifier/Reviewer refs, `AllowCloudPlanners`, and ETag-cached sync settings (including maintainer-verified `AutoDispatchLabel`).

### 4.2 `cmd/meitheal-board` — Single-Binary Command Center

- Embedded React/Vite SPA served from one Go binary via `go:embed`.
- Watches `meitheal.dev/v1alpha1` (`RepositoryBoard`, `Workload`, `AgenticTask`, `Decision`, `Agent`, `FleetNode`) and read-only `inference.llmkube.dev/v1alpha1` (`InferenceService`, `ModelRouter`, `MetalNode`) via K8s Informers; pushes coalesced deltas over SSE (`GET /api/events`).
- **Kanban Columns:** `Backlog` → `Planning` → `Plan Approval` → `Building` → `Verify & Review` → `PR Ready`.
- **Top Fleet Strip:** Live hardware cards for the 3× GB10 Ring, Standalone GB10, Strix Halo (`Qwen 3.8 FN`), M5 Max (docked/offline), Studio M4 Max, Ryzen 2× 5060 Ti, and Neon gateway toggle.
- **Attention Needed Inbox:** Unified drawer for every `Pending` `Decision` CR (`plan-approval` with inline `SlicePlan` editor, `opencode-form`, `unsliceable`, `needs-decision`, `needs-split`, `adjudicate`, `escalate`).

---

## 5. Security, Sovereignty & RBAC Invariants

1. **ClusterIP is not a network boundary:** `meitheal-board` requires bearer-token auth (`MEITHEAL_BOARD_TOKEN`) or trusted reverse-proxy identity headers behind a scoped `NetworkPolicy`; `--auth=none` refuses to bind off `127.0.0.1`. All `POST` endpoints enforce `Origin`/`Sec-Fetch-Site` CSRF checks.
2. **Adversarial untrusted inputs:** GitHub issue text is untrusted (`AutoDispatchLabel` checks maintainer/collaborator actor permissions). Model-emitted `SlicePlanSpec` paths are strictly validated before dispatch.
3. **RBAC Matrix** (kept in sync across `+kubebuilder:rbac` markers and `charts/meitheal/templates/`):
   - `operator-rbac.yaml`: full CRUD on `decisions` + `decisions/status` + `decisions/finalizers` (and `repositoryboards` in Phase 2).
   - `agent-rbac.yaml` & `coder-rbac.yaml`: `create, get, list, watch` on `decisions` and `get, update, patch` on `decisions/status` ONLY—never `update`/`patch` on `decisions` `spec`.
   - `board-rbac.yaml` (Phase 2): namespace-scoped `get, list, watch, create, patch` on `workloads` and `decisions`; read-only on `repositoryboards`, `agentictasks`, `agents`, `fleetnodes`, and optional `inference.llmkube.dev`; zero Secret access.

---

## 6. Testing & Falsification Plan

Every PR ships with tests that fail when the production guard is removed:
- `Decision` webhook tests: reject `spec.resolution` on `CREATE`, reject mutation after `spec.resolution` is set, reject answer not in `spec.options` (with `decide: <text>` support), reject invalid `SlicePlanSpec` paths.
- Planner & overlap envtest suites: path-traversal rejection, `UNSLICEABLE` parking, cross-workload file-overlap `DependsOn` chaining.
- `opencode serve` wire-contract test against recorded `opencode 2.3.x` HTTP/SSE frames (no consumer-built wire doubles).
- `ownsClaim` pre-push fencing test against a real bare git remote + live M5 Max lid-close experiment.
- `meitheal-board` auth, CSRF, and `--auth=none` bind-address tests.
- Full repo gate: `make manifests generate chart-crds && make test-chart && make fmt vet lint-all test`.

---

## 7. Implementation Breakdown (PR Sequence)

1. **`feat(api): add Decision CRD and validating webhook`** (CRD types, webhook, chart RBAC + CRD templates, `meitheal decisions --cluster` support).
2. **`feat(planner): add AgenticTaskKindPlan and Workload planning/approval lifecycle`** (in-cluster planner, `SlicePlanSpec`, `AllowCloudPlanners`, `plan-approval` / `unsliceable` decisions).
3. **`feat(scheduler): cross-workload file-overlap serialization`**.
4. **`feat(agent): direct opencode serve executor driver with form.created relay`**.
5. **`fix(agent): pre-push ownsClaim fencing and deterministic PRBody rendering`**.
6. **`feat(api): add RepositoryBoard CRD and ETag GitHub issue/PR sync controller`**.
7. **`feat(board): add cmd/meitheal-board API server, K8s Informers, and SSE stream`**.
8. **`feat(board): embedded Kanban SPA and Fleet Strip`**.
