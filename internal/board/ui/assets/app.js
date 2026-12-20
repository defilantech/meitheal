(() => {
  "use strict";

  const COLUMNS = [
    { key: "backlog", title: "Backlog" },
    { key: "planning", title: "Planning" },
    { key: "plan-approval", title: "Plan Approval" },
    { key: "building", title: "Building" },
    { key: "verify-review", title: "Verify & Review" },
    { key: "pr-ready", title: "PR Ready" },
  ];

  const RUNNING_INITIATIVE_PHASES = new Set([
    "Researching",
    "DraftingPRD",
    "SlicingStories",
    "Executing",
    "QAValidating",
  ]);

  function loadSavedActivityView() {
    try {
      const saved = window.localStorage.getItem("meitheal.activityViewMode");
      if (saved === "stream" || saved === "turns") return saved;
    } catch {
      // ignore storage errors
    }
    return "stream";
  }

  const state = {
    snapshot: null,
    activeBoard: "",
    eventSource: null,
    highlightedDecision: "",
    lastBoardsKey: "",
    lastFleetKey: "",
    lastInitiativesKey: "",
    lastColKeys: {},
    lastDecisionsKey: "",
    decisionDrafts: {},
    activityTask: "",
    activitySource: null,
    activityTurns: [],
    activityMeta: null,
    activityDone: null,
    activityProgressText: "",
    activityFilter: "all",
    activityView: loadSavedActivityView(),
    activityAutoScroll: true,
  };

  const els = {
    sseBadge: document.getElementById("sse-badge"),
    readonlyBadge: document.getElementById("readonly-badge"),
    boardTabs: document.getElementById("board-tabs"),
    newInitBtn: document.getElementById("new-initiative-btn"),
    inboxToggle: document.getElementById("inbox-toggle"),
    inboxCount: document.getElementById("inbox-count"),
    logoutBtn: document.getElementById("logout-btn"),
    fleetSummary: document.getElementById("fleet-summary"),
    fleetCards: document.getElementById("fleet-cards"),
    initStrip: document.getElementById("initiative-strip"),
    initSummary: document.getElementById("initiative-summary"),
    initCards: document.getElementById("initiative-cards"),
    initModal: document.getElementById("initiative-modal"),
    initForm: document.getElementById("initiative-form"),
    initBoard: document.getElementById("init-board"),
    initTitle: document.getElementById("init-title"),
    initGoal: document.getElementById("init-goal"),
    initConstraints: document.getElementById("init-constraints"),
    initRequirePRD: document.getElementById("init-require-prd"),
    initError: document.getElementById("init-error"),
    initCancelBtn: document.getElementById("init-cancel-btn"),
    kanbanBoard: document.getElementById("kanban-board"),
    drawer: document.getElementById("decision-drawer"),
    drawerClose: document.getElementById("drawer-close"),
    decisionList: document.getElementById("decision-list"),
    activityDrawer: document.getElementById("activity-drawer"),
    activityClose: document.getElementById("activity-close"),
    activityTitle: document.getElementById("activity-title"),
    activityModePill: document.getElementById("activity-mode-pill"),
    activityMeta: document.getElementById("activity-meta"),
    activityPulse: document.getElementById("activity-pulse"),
    activityViewToggle: document.getElementById("activity-view-toggle"),
    activityFilters: document.getElementById("activity-filters"),
    activityAutoScroll: document.getElementById("activity-autoscroll"),
    activityFeed: document.getElementById("activity-feed"),
    authModal: document.getElementById("auth-modal"),
    authForm: document.getElementById("auth-form"),
    authToken: document.getElementById("auth-token"),
    authError: document.getElementById("auth-error"),
    toasts: document.getElementById("toast-container"),
  };

  function el(tag, attrs, ...children) {
    const node = document.createElement(tag);
    if (attrs) {
      for (const [k, v] of Object.entries(attrs)) {
        if (k === "class") node.className = v;
        else if (k === "text") node.textContent = v;
        else if (k === "disabled") node.disabled = Boolean(v);
        else if (k === "title") node.title = v;
        else if (k === "href") node.setAttribute("href", v);
        else if (k === "target") node.setAttribute("target", v);
        else if (k === "rel") node.setAttribute("rel", v);
        else if (k === "type") node.type = v;
        else if (k === "name") node.name = v;
        else if (k === "checked") node.checked = Boolean(v);
        else if (k === "open") node.open = Boolean(v);
        else if (k === "value") node.value = v;
        else if (k === "placeholder") node.placeholder = v;
        else if (k.startsWith("on") && typeof v === "function") {
          node.addEventListener(k.slice(2), v);
        }
      }
    }
    for (const c of children) {
      if (c == null) continue;
      node.appendChild(typeof c === "string" ? document.createTextNode(c) : c);
    }
    return node;
  }

  function toast(msg, isError) {
    const node = el("div", { class: isError ? "toast toast-err" : "toast", text: msg });
    els.toasts.appendChild(node);
    setTimeout(() => node.remove(), 4500);
  }

  function setSSEStatus(label, cssClass) {
    els.sseBadge.textContent = label;
    els.sseBadge.className = "status-pill " + cssClass;
  }

  async function apiFetch(url, opts = {}) {
    const headers = Object.assign({ "Content-Type": "application/json" }, opts.headers || {});
    const resp = await fetch(url, Object.assign({ credentials: "same-origin" }, opts, { headers }));
    if (resp.status === 401) {
      showAuthModal();
      throw new Error("Authentication required");
    }
    const text = await resp.text();
    let body = {};
    if (text) {
      try { body = JSON.parse(text); } catch { body = { error: text }; }
    }
    if (!resp.ok) {
      throw new Error(body.error || "Request failed (" + resp.status + ")");
    }
    return body;
  }

  function showAuthModal() {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
    setSSEStatus("Sign-in Required", "status-connecting");
    els.authModal.classList.remove("hidden");
    els.authToken.focus();
  }

  async function loadInitialAndConnect() {
    const query = state.activeBoard ? "?board=" + encodeURIComponent(state.activeBoard) : "";
    try {
      const snap = await apiFetch("/api/board" + query, { method: "GET" });
      els.authModal.classList.add("hidden");
      els.logoutBtn.classList.remove("hidden");
      state.snapshot = snap;
      render();
      connectSSE();
    } catch (err) {
      if (err.message !== "Authentication required") {
        toast(err.message, true);
      }
    }
  }

  function connectSSE() {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
    const query = state.activeBoard ? "?board=" + encodeURIComponent(state.activeBoard) : "";
    const es = new EventSource("/api/events" + query);
    state.eventSource = es;

    es.addEventListener("open", () => setSSEStatus("Live SSE", "status-live"));
    es.addEventListener("board", (ev) => {
      try {
        state.snapshot = JSON.parse(ev.data);
        setSSEStatus("Live SSE", "status-live");
        render();
      } catch {
        // ignore malformed frame
      }
    });
    es.addEventListener("error", () => {
      setSSEStatus("Reconnecting…", "status-connecting");
    });
  }

  function boardMap() {
    const map = new Map();
    if (state.snapshot && Array.isArray(state.snapshot.boards)) {
      for (const b of state.snapshot.boards) map.set(b.name, b);
    }
    return map;
  }

  function render() {
    const snap = state.snapshot;
    if (!snap) return;

    const winX = window.scrollX;
    const winY = window.scrollY;
    const workspaceEl = document.querySelector(".workspace");
    const wsLeft = workspaceEl ? workspaceEl.scrollLeft : 0;

    els.readonlyBadge.classList.toggle("hidden", !snap.readOnly);
    if (els.newInitBtn) {
      els.newInitBtn.classList.toggle("hidden", Boolean(snap.readOnly));
    }
    const pendingCount = (snap.decisions || []).length;
    els.inboxCount.textContent = String(pendingCount);

    renderBoardTabs(snap);
    renderFleetStrip(snap);
    renderInitiatives(snap);
    renderKanban(snap);
    renderDecisions(snap);

    if (workspaceEl && workspaceEl.scrollLeft !== wsLeft) {
      workspaceEl.scrollLeft = wsLeft;
    }
    if (window.scrollX !== winX || window.scrollY !== winY) {
      window.scrollTo(winX, winY);
    }
  }

  function renderBoardTabs(snap) {
    const key = JSON.stringify((snap.boards || []).map((b) => [
      b.name, b.gateLanguage, b.openIssues, b.activeRuns,
    ])) + "|active=" + state.activeBoard;
    if (key === state.lastBoardsKey && els.boardTabs.childNodes.length > 0) {
      return;
    }
    state.lastBoardsKey = key;

    els.boardTabs.replaceChildren();
    const allBtn = el(
      "button",
      {
        type: "button",
        class: "tab-btn" + (state.activeBoard === "" ? " active" : ""),
        onclick: () => {
          state.activeBoard = "";
          loadInitialAndConnect();
        },
      },
      "All Repos",
      el("span", { class: "tab-meta", text: String((snap.boards || []).length) })
    );
    els.boardTabs.appendChild(allBtn);

    for (const b of snap.boards || []) {
      const meta = (b.gateLanguage ? b.gateLanguage + " · " : "") + b.openIssues + "i/" + b.activeRuns + "r";
      const btn = el(
        "button",
        {
          type: "button",
          class: "tab-btn" + (state.activeBoard === b.name ? " active" : ""),
          onclick: () => {
            state.activeBoard = b.name;
            loadInitialAndConnect();
          },
        },
        b.name,
        el("span", { class: "tab-meta", text: meta })
      );
      els.boardTabs.appendChild(btn);
    }
  }

  function shortTaskLabel(taskName) {
    if (!taskName) return "";
    // Trim long initiative/workload prefix so the live step (e.g. story-1-code-manifests) fits cleanly.
    const idx = taskName.indexOf("-story-");
    if (idx >= 0) return taskName.slice(idx + 1);
    const pmIdx = taskName.indexOf("-pm-");
    if (pmIdx >= 0) return taskName.slice(pmIdx + 1);
    return taskName.length > 36 ? "…" + taskName.slice(-35) : taskName;
  }

  function shortNodeLabel(nodeName) {
    if (!nodeName) return "";
    if (nodeName.length <= 16) return nodeName;
    const parts = nodeName.split("-");
    const tail = parts[parts.length - 1];
    if (tail && tail.length >= 4 && tail.length <= 8) return tail;
    return nodeName.slice(-12);
  }

  function renderFleetStrip(snap) {
    const allNodes = (snap.fleet && snap.fleet.nodes) || [];
    const nodes = allNodes.filter((n) => n.phase !== "Draining");
    const llmk = (snap.fleet && snap.fleet.llmkube) || [];
    // Omit lastHeartbeat timestamps from the key so 30s heartbeats do not
    // tear down the Fleet Strip DOM or reset its horizontal scroll position.
    const fleetKey = JSON.stringify({
      llmk: llmk.map((s) => [s.kind, s.name, s.model, s.phase, s.ready, s.roles, s.activeJobs]),
      nodes: nodes.map((n) => [n.name, n.phase, n.alwaysOn, n.online, n.activeTasks]),
    });
    if (fleetKey === state.lastFleetKey && els.fleetCards.childNodes.length > 0) {
      return;
    }
    state.lastFleetKey = fleetKey;

    const prevScrollLeft = els.fleetCards.scrollLeft;
    els.fleetCards.replaceChildren();
    const onlineNodes = nodes.filter((n) => n.online).length;
    const busyLLM = llmk.filter((s) => s.activeJobs && s.activeJobs.length > 0).length;
    els.fleetSummary.textContent =
      llmk.length + " active LLMKube service" + (llmk.length === 1 ? "" : "s") +
      (busyLLM > 0 ? " (" + busyLLM + " serving live)" : "") +
      " · " + onlineNodes + "/" + nodes.length + " FleetNodes online";

    // Render wired LLMKube inference services first so active inference lanes
    // and real-time jobs are visible immediately without scrolling.
    for (const svc of llmk) {
      const jobs = svc.activeJobs || [];
      const isBusy = jobs.length > 0;
      const dotClass = isBusy ? "live-dot live-dot-running" : (svc.ready ? "dot dot-online" : "dot dot-sleep");
      const label = svc.kind + (svc.model ? " · " + svc.model : "") + (svc.phase ? " (" + svc.phase + ")" : "");

      const topRight = isBusy
        ? el(
            "span",
            { class: "fleet-live-pill", title: label },
            el("span", { class: "spinner-ring" }),
            jobs.length + " live"
          )
        : el("span", { class: dotClass, title: label });

      const children = [
        isBusy ? el("div", { class: "running-progress-bar" }) : null,
        el(
          "div",
          { class: "fleet-card-top" },
          el("span", { class: "fleet-name", text: svc.name, title: svc.name }),
          topRight
        ),
        el("div", { class: "fleet-meta", text: label }),
      ];

      if (svc.roles && svc.roles.length > 0) {
        const roleRow = el("div", { class: "fleet-role-row" });
        for (const r of svc.roles) {
          roleRow.appendChild(el("span", { class: "fleet-role-chip", text: r }));
        }
        children.push(roleRow);
      }

      if (isBusy) {
        const jobList = el("div", { class: "fleet-job-list" });
        for (const job of jobs.slice(0, 2)) {
          jobList.appendChild(
            el(
              "div",
              {
                class: "fleet-job-row fleet-job-clickable",
                title: "Watch live activity: " + job.agentName + " (" + (job.model || job.role) + "): " + job.taskName,
                onclick: () => openActivityDrawer(job.taskName),
              },
              el("span", { class: "live-dot live-dot-running" }),
              el("span", { class: "fleet-job-agent", text: job.agentName }),
              el("span", { class: "fleet-job-task", text: shortTaskLabel(job.taskName) })
            )
          );
        }
        if (jobs.length > 2) {
          jobList.appendChild(el("div", { class: "fleet-meta", text: "+" + (jobs.length - 2) + " more" }));
        }
        children.push(jobList);
      }

      els.fleetCards.appendChild(
        el("div", { class: isBusy ? "fleet-card fleet-card-busy" : "fleet-card" }, ...children)
      );
    }

    // Sort FleetNodes so busy/online org workers appear ahead of idle/offline nodes.
    const sortedNodes = nodes.slice().sort((a, b) => {
      if ((b.activeTasks || 0) !== (a.activeTasks || 0)) return (b.activeTasks || 0) - (a.activeTasks || 0);
      if (Boolean(b.online) !== Boolean(a.online)) return b.online ? 1 : -1;
      return a.name.localeCompare(b.name);
    });

    for (const n of sortedNodes) {
      const isBusy = n.online && n.activeTasks > 0;
      const dotClass = isBusy ? "live-dot live-dot-running" : (n.online ? "dot dot-online" : (n.alwaysOn ? "dot dot-offline" : "dot dot-sleep"));
      const statusText = n.online
        ? "online · " + n.activeTasks + " active"
        : (n.alwaysOn ? "offline" : "sleeping laptop");
      els.fleetCards.appendChild(
        el(
          "div",
          { class: isBusy ? "fleet-card fleet-card-busy" : "fleet-card" },
          isBusy ? el("div", { class: "running-progress-bar" }) : null,
          el(
            "div",
            { class: "fleet-card-top" },
            el("span", { class: "fleet-name", text: n.name, title: n.name }),
            el("span", { class: dotClass, title: statusText })
          ),
          el("div", { class: "fleet-meta", text: statusText })
        )
      );
    }
    els.fleetCards.scrollLeft = prevScrollLeft;
  }

  function ensureKanbanColumns() {
    if (els.kanbanBoard.children.length === COLUMNS.length) {
      return;
    }
    els.kanbanBoard.replaceChildren();
    state.lastColKeys = {};
    for (const col of COLUMNS) {
      const countEl = el("span", { class: "column-count", text: "0" });
      const bodyEl = el("div", { class: "column-body" });
      bodyEl.dataset.col = col.key;
      const sectionEl = el(
        "section",
        { class: "column" },
        el(
          "div",
          { class: "column-header" },
          el("span", { class: "column-title", text: col.title }),
          countEl
        ),
        bodyEl
      );
      sectionEl._countEl = countEl;
      sectionEl._bodyEl = bodyEl;
      els.kanbanBoard.appendChild(sectionEl);
    }
  }

  function renderKanban(snap) {
    ensureKanbanColumns();
    const boards = boardMap();
    const cardsByCol = new Map(COLUMNS.map((c) => [c.key, []]));
    for (const card of snap.cards || []) {
      const list = cardsByCol.get(card.column);
      if (list) list.push(card);
    }

    COLUMNS.forEach((col, idx) => {
      const list = cardsByCol.get(col.key) || [];
      const colKey = JSON.stringify(list) + "|ro=" + Boolean(snap.readOnly);
      if (state.lastColKeys[col.key] === colKey) {
        return;
      }
      state.lastColKeys[col.key] = colKey;

      const sectionEl = els.kanbanBoard.children[idx];
      const body = sectionEl._bodyEl;
      const prevTop = body.scrollTop;

      sectionEl._countEl.textContent = String(list.length);
      const frag = document.createDocumentFragment();
      if (list.length === 0) {
        frag.appendChild(el("div", { class: "muted", text: "No items" }));
      } else {
        for (const card of list) {
          frag.appendChild(renderCard(card, boards.get(card.boardName), snap.readOnly));
        }
      }
      body.replaceChildren(frag);
      body.scrollTop = prevTop;
    });
  }

  function renderCard(card, boardCfg, readOnly) {
    const headerRight = card.htmlURL
      ? el("a", {
          class: "card-link",
          href: card.htmlURL,
          target: "_blank",
          rel: "noopener noreferrer",
          text: card.pullRequestNumber ? "PR #" + card.pullRequestNumber : "#" + card.issueNumber,
        })
      : el("span", { class: "muted", text: card.issueNumber ? "#" + card.issueNumber : "" });

    const nodes = [
      el("div", { class: "card-meta" }, el("span", { class: "repo-tag", text: card.repo }), headerRight),
      el("div", { class: "card-title", text: card.title }),
    ];

    if (card.labels && card.labels.length > 0) {
      const row = el("div", { class: "label-row" });
      for (const lbl of card.labels.slice(0, 4)) {
        row.appendChild(el("span", { class: "chip", text: lbl }));
      }
      nodes.push(row);
    }

    if (card.activePlan && card.activePlan.slices) {
      nodes.push(
        el("div", {
          class: "muted",
          text: "Plan: " + card.activePlan.slices.length + " slice(s)" +
            (card.plannerModel ? " · " + card.plannerModel : ""),
        })
      );
    }

    let hasRunningTask = false;
    if (card.tasks && card.tasks.length > 0) {
      const tList = el("div", { class: "task-list" });
      for (const t of card.tasks) {
        const isRunning = t.phase === "Running" || t.phase === "Scheduled";
        if (t.phase === "Running") hasRunningTask = true;
        let prog = t.phase || "Pending";
        if (t.assignedNode) prog += " @ " + shortNodeLabel(t.assignedNode);
        if (t.liveProgress && t.liveProgress.currentTurn) {
          prog += " · T" + t.liveProgress.currentTurn;
          if (t.liveProgress.lastTool) prog += " " + t.liveProgress.lastTool;
        }
        const kindNode = isRunning
          ? el("span", { class: "task-kind-live" }, el("span", { class: "live-dot live-dot-running" }), t.kind)
          : el("span", { class: "task-kind-label", text: t.kind });
        const row = el(
          "div",
          {
            class: isRunning ? "task-row task-row-running task-row-clickable" : "task-row task-row-clickable",
            title: (isRunning ? "Watch live stream: " : "View transcript: ") + t.name +
              (t.assignedNode ? " (" + t.assignedNode + ")" : ""),
            onclick: () => openActivityDrawer(t.name),
          },
          el(
            "div",
            { class: "task-row-top" },
            kindNode,
            el(
              "span",
              { class: "task-row-right" },
              el("span", { class: "muted task-row-prog", text: prog }),
              el("span", { class: "task-watch-hint", text: isRunning ? "Watch" : "Log" })
            )
          )
        );
        if (t.waitingReason) {
          row.appendChild(el("div", { class: "chip chip-lock", text: "FileLock: " + t.waitingReason }));
        }
        tList.appendChild(row);
      }
      nodes.push(tList);
    }

    const actions = el("div", { class: "card-actions" });

    if (card.column === "backlog" && card.boardName && card.issueNumber) {
      actions.appendChild(
        el("button", {
          type: "button",
          class: "btn btn-primary btn-sm",
          disabled: readOnly,
          text: "Plan (Local)",
          onclick: () => dispatchPlan(card.boardName, card.issueNumber, "local"),
        })
      );
      const canCloud = Boolean(boardCfg && boardCfg.allowCloudPlanners && boardCfg.hasEscalationPlanner);
      actions.appendChild(
        el("button", {
          type: "button",
          class: "btn btn-neon btn-sm",
          disabled: readOnly || !canCloud,
          title: canCloud
            ? "Plan using " + boardCfg.escalationPlannerAgent
            : "Enable allowCloudPlanners & escalationPlannerAgentRef on RepositoryBoard to unlock",
          text: "Plan (Neon)",
          onclick: () => dispatchPlan(card.boardName, card.issueNumber, "escalation"),
        })
      );
    }

    if (card.pendingDecisionRef) {
      actions.appendChild(
        el("button", {
          type: "button",
          class: "btn btn-attention btn-sm",
          text: "Review Decision",
          onclick: () => openDrawer(card.pendingDecisionRef),
        })
      );
    }

    if (card.pullRequestURL) {
      actions.appendChild(
        el("a", {
          class: "btn btn-primary btn-sm",
          href: card.pullRequestURL,
          target: "_blank",
          rel: "noopener noreferrer",
          text: card.draft ? "Open Draft PR" : "Open PR",
        })
      );
    }

    if (card.workloadName && !readOnly) {
      actions.appendChild(
        el("button", {
          type: "button",
          class: "btn btn-sm",
          text: "Revise",
          onclick: () => reviseWorkload(card.workloadName),
        })
      );
      if (card.column !== "pr-ready") {
        actions.appendChild(
          el("button", {
            type: "button",
            class: "btn btn-danger btn-sm",
            text: "Cancel",
            onclick: () => cancelWorkload(card.workloadName),
          })
        );
      }
    }

    if (actions.childNodes.length > 0) nodes.push(actions);
    const isCardActive = hasRunningTask || card.column === "planning" || card.column === "building";
    return el("article", { class: isCardActive ? "card card-running" : "card" }, ...nodes);
  }

  function parseDecisionQuestions(dec) {
    const ev = dec.evidence || {};
    if (ev.questionsJSON) {
      try {
        const parsed = JSON.parse(ev.questionsJSON);
        if (Array.isArray(parsed) && parsed.length > 0) {
          return parsed.map((q, idx) => ({
            id: q.id || "OQ-" + (idx + 1),
            question: q.question || "",
            rationale: q.rationale || q.recommendation || "",
            options: Array.isArray(q.options) ? q.options : [],
          })).filter((q) => q.question);
        }
      } catch {
        // fall through to plain openQuestions parsing
      }
    }
    if (ev.openQuestions) {
      const lines = ev.openQuestions.split("\n").map((s) => s.trim()).filter(Boolean);
      return lines.map((line, idx) => {
        const m = line.match(/^([A-Za-z]+-\d+):\s*(.+)$/);
        if (m) return { id: m[1], question: m[2], rationale: "", options: [] };
        return { id: "OQ-" + (idx + 1), question: line, rationale: "", options: [] };
      });
    }
    return [];
  }

  function renderDecisions(snap) {
    const list = snap.decisions || [];
    const key = JSON.stringify(
      list.map((d) => [d.name, d.summary, d.evidence || null, d.options || null])
    ) + "|ro=" + Boolean(snap.readOnly);
    // Avoid clobbering radio selections / typed answers on periodic SSE ticks
    // when the set of pending Decisions has not changed.
    if (key === state.lastDecisionsKey && els.decisionList.childNodes.length > 0) {
      return;
    }
    state.lastDecisionsKey = key;

    els.decisionList.replaceChildren();
    if (list.length === 0) {
      els.decisionList.appendChild(el("div", { class: "muted", text: "No pending Decisions. Your fleet is clear." }));
      return;
    }

    for (const dec of list) {
      els.decisionList.appendChild(renderDecisionItem(dec, snap.readOnly));
    }
  }

  function renderDecisionItem(dec, readOnly) {
    const header = el(
      "div",
      { class: "card-meta" },
      el("span", { class: "decision-kind", text: dec.kind + " · " + (dec.stage || "stage") }),
      el("span", { class: "repo-tag", text: (dec.repo || "") + (dec.issue ? " #" + dec.issue : "") })
    );

    const questions = parseDecisionQuestions(dec);
    const ev = dec.evidence || {};

    // Keep the headline crisp when individual question cards render below.
    let headline = dec.summary || "";
    if (questions.length > 0 && headline.length > 140 && headline.includes("OQ-")) {
      headline = questions.length + " product decision" + (questions.length === 1 ? "" : "s") + " needed";
    }

    const children = [
      header,
      el("div", { class: "card-title decision-headline", text: headline }),
    ];

    // Collapsible PRD & Stories context box when present on product/PRD Decisions.
    if (ev.prdSummary || ev.storiesList || ev.decisionsLocked) {
      const storyLines = (ev.storiesList || "").split("\n").map((s) => s.trim()).filter(Boolean);
      const lockedLines = (ev.decisionsLocked || "").split("\n").map((s) => s.trim()).filter(Boolean);
      const details = el(
        "details",
        { class: "prd-preview", open: questions.length === 0 },
        el("summary", {
          class: "prd-preview-summary",
          text: "PRD & Proposed Stories" + (storyLines.length ? " (" + storyLines.length + ")" : ""),
        })
      );
      const body = el("div", { class: "prd-preview-body" });
      if (ev.prdSummary) {
        body.appendChild(el("p", { class: "prd-summary-text", text: ev.prdSummary }));
      }
      if (storyLines.length > 0) {
        body.appendChild(el("div", { class: "prd-subhead", text: "Proposed Stories" }));
        const ul = el("div", { class: "prd-story-list" });
        for (const line of storyLines) {
          const m = line.match(/^([^:]+):\s*(.+)$/);
          if (m) {
            ul.appendChild(
              el(
                "div",
                { class: "prd-story-row" },
                el("span", { class: "story-id-pill", text: m[1] }),
                el("span", { text: m[2] })
              )
            );
          } else {
            ul.appendChild(el("div", { class: "prd-story-row", text: line }));
          }
        }
        body.appendChild(ul);
      }
      if (lockedLines.length > 0) {
        const lockedDetails = el(
          "details",
          { class: "prd-locked-details" },
          el("summary", { class: "prd-subhead", text: "Locked Decisions (" + lockedLines.length + ")" })
        );
        const lList = el("ul", { class: "prd-locked-list" });
        for (const l of lockedLines) {
          lList.appendChild(el("li", { text: l }));
        }
        lockedDetails.appendChild(lList);
        body.appendChild(lockedDetails);
      }
      details.appendChild(body);
      children.push(details);
    }

    let planDraft = null;
    if (dec.planSnapshot) {
      planDraft = JSON.parse(JSON.stringify(dec.planSnapshot));
      const editor = el("div", { class: "plan-editor" });
      editor.appendChild(el("label", { class: "field-label", text: "Contract (editable before Approve)" }));
      const contractInput = el("textarea", {
        class: "textarea",
        value: planDraft.contract || "",
        oninput: (e) => { planDraft.contract = e.target.value; },
      });
      editor.appendChild(contractInput);

      const slicesWrap = el("div");
      const redrawSlices = () => {
        slicesWrap.replaceChildren();
        (planDraft.slices || []).forEach((s, idx) => {
          const box = el(
            "div",
            { class: "slice-box" },
            el("div", { class: "card-meta" }, el("strong", { text: "Slice " + (idx + 1) + ": " + s.name })),
            el("label", { class: "field-label", text: "Files (comma-separated repo-relative paths)" }),
            el("input", {
              class: "input",
              value: (s.files || []).join(", "),
              oninput: (e) => {
                s.files = e.target.value.split(",").map((x) => x.trim()).filter(Boolean);
              },
            }),
            el("label", { class: "field-label", text: "Required Test" }),
            el("input", {
              class: "input",
              value: s.requiredTest || "",
              oninput: (e) => { s.requiredTest = e.target.value; },
            })
          );
          slicesWrap.appendChild(box);
        });
      };
      redrawSlices();
      editor.appendChild(slicesWrap);
      children.push(editor);
    }

    // Structured per-question OpenCode-style flow when openQuestions are present.
    if (questions.length > 0) {
      if (!state.decisionDrafts[dec.name]) {
        const initDraft = { answers: {}, custom: {}, extraNote: "" };
        for (const q of questions) {
          const rec = (q.options || []).find((o) => o.recommended) || (q.options || [])[0];
          initDraft.answers[q.id] = rec ? rec.label : "__custom__";
          initDraft.custom[q.id] = "";
        }
        state.decisionDrafts[dec.name] = initDraft;
      }
      const draft = state.decisionDrafts[dec.name];
      const qWrap = el("div", { class: "question-list" });

      for (const q of questions) {
        const qCard = el("div", { class: "question-card" });
        qCard.appendChild(
          el(
            "div",
            { class: "question-header" },
            el("span", { class: "question-id-pill", text: q.id }),
            el("span", { class: "question-text", text: q.question })
          )
        );
        if (q.rationale) {
          qCard.appendChild(
            el(
              "div",
              { class: "question-rationale" },
              el("strong", { text: "PM recommendation: " }),
              q.rationale
            )
          );
        }

        const radioName = "dec-" + dec.name + "-" + q.id;
        const optGroup = el("div", { class: "question-options" });
        let customRadio = null;

        if (q.options && q.options.length > 0) {
          for (const opt of q.options) {
            const isSelected = draft.answers[q.id] === opt.label;
            const radio = el("input", {
              type: "radio",
              name: radioName,
              value: opt.label,
              checked: isSelected,
              disabled: readOnly,
              onchange: () => {
                draft.answers[q.id] = opt.label;
                updateOptionStyles();
              },
            });
            const optLabelRow = el(
              "div",
              { class: "option-label-row" },
              el("span", { class: "option-label", text: opt.label }),
              opt.recommended ? el("span", { class: "rec-badge", text: "Recommended" }) : null
            );
            const optText = el(
              "div",
              { class: "option-content" },
              optLabelRow,
              opt.description ? el("div", { class: "option-desc", text: opt.description }) : null
            );
            const row = el("label", { class: "option-row" + (isSelected ? " selected" : "") }, radio, optText);
            row._radio = radio;
            optGroup.appendChild(row);
          }

          // Custom / Other option row
          const isCustomSelected = draft.answers[q.id] === "__custom__";
          customRadio = el("input", {
            type: "radio",
            name: radioName,
            value: "__custom__",
            checked: isCustomSelected,
            disabled: readOnly,
            onchange: () => {
              draft.answers[q.id] = "__custom__";
              updateOptionStyles();
            },
          });
          const customInput = el("input", {
            class: "input option-custom-input",
            placeholder: "Other / custom answer for " + q.id + "…",
            value: draft.custom[q.id] || "",
            disabled: readOnly,
            onfocus: () => {
              draft.answers[q.id] = "__custom__";
              customRadio.checked = true;
              updateOptionStyles();
            },
            oninput: (e) => {
              draft.custom[q.id] = e.target.value;
              draft.answers[q.id] = "__custom__";
              customRadio.checked = true;
              updateOptionStyles();
            },
          });
          const customRow = el(
            "label",
            { class: "option-row option-row-custom" + (isCustomSelected ? " selected" : "") },
            customRadio,
            el("div", { class: "option-content" }, customInput)
          );
          customRow._radio = customRadio;
          optGroup.appendChild(customRow);

          const updateOptionStyles = () => {
            for (const child of optGroup.children) {
              if (child._radio) {
                child.classList.toggle("selected", child._radio.checked);
              }
            }
          };
          qCard.appendChild(optGroup);
        } else {
          // Backwards-compatible fallback: per-question text input.
          const qInput = el("input", {
            class: "input",
            placeholder: "Your decision for " + q.id + "…",
            value: draft.custom[q.id] || "",
            disabled: readOnly,
            oninput: (e) => {
              draft.custom[q.id] = e.target.value;
            },
          });
          qCard.appendChild(qInput);
        }

        qWrap.appendChild(qCard);
      }

      children.push(qWrap);

      const extraNoteInput = el("input", {
        class: "input",
        placeholder: "Additional guidance for the engineering team (optional)…",
        value: draft.extraNote || "",
        disabled: readOnly,
        oninput: (e) => { draft.extraNote = e.target.value; },
      });
      children.push(extraNoteInput);

      const actions = el("div", { class: "card-actions decision-actions-bar" });
      actions.appendChild(
        el("button", {
          type: "button",
          class: "btn btn-primary btn-sm",
          disabled: readOnly,
          text: "Submit Decisions & Start Stories",
          onclick: () => {
            const lines = [];
            for (const q of questions) {
              const choice = draft.answers[q.id];
              if (choice && choice !== "__custom__") {
                lines.push(q.id + ": " + choice);
              } else {
                const customVal = (draft.custom[q.id] || "").trim();
                if (!customVal) {
                  toast("Please select or enter an answer for " + q.id, true);
                  return;
                }
                lines.push(q.id + ": " + customVal);
              }
            }
            if (draft.extraNote && draft.extraNote.trim()) {
              lines.push("Notes: " + draft.extraNote.trim());
            }
            delete state.decisionDrafts[dec.name];
            answerDecision(dec.name, "approve", lines.join(" | "), null);
          },
        })
      );
      actions.appendChild(
        el("button", {
          type: "button",
          class: "btn btn-sm",
          disabled: readOnly,
          text: "Revise PRD",
          onclick: () => {
            delete state.decisionDrafts[dec.name];
            answerDecision(dec.name, "revise", extraNoteInput.value, null);
          },
        })
      );
      actions.appendChild(
        el("button", {
          type: "button",
          class: "btn btn-danger btn-sm",
          disabled: readOnly,
          text: "Dismiss",
          onclick: () => {
            delete state.decisionDrafts[dec.name];
            answerDecision(dec.name, "dismiss", extraNoteInput.value, null);
          },
        })
      );
      children.push(actions);
      return el("div", { class: "decision-item" }, ...children);
    }

    const noteInput = el("input", {
      class: "input",
      placeholder: "Optional human note or guidance…",
    });
    children.push(noteInput);

    const actions = el("div", { class: "card-actions" });
    const opts = (dec.options && dec.options.length > 0) ? dec.options : [];
    for (const opt of opts) {
      if (opt === "decide") continue;
      actions.appendChild(
        el("button", {
          type: "button",
          class: opt === "approve" ? "btn btn-primary btn-sm" : "btn btn-sm",
          disabled: readOnly,
          text: opt,
          onclick: () => answerDecision(dec.name, opt, noteInput.value, opt === "approve" ? planDraft : null),
        })
      );
    }

    if (opts.length === 0 || opts.includes("decide")) {
      const freeInput = el("input", {
        class: "input",
        placeholder: opts.includes("decide") ? "Free-text decision (prefixed with decide:)…" : "Form response…",
      });
      children.push(freeInput);
      actions.appendChild(
        el("button", {
          type: "button",
          class: "btn btn-primary btn-sm",
          disabled: readOnly,
          text: "Submit Response",
          onclick: () => {
            const raw = freeInput.value.trim();
            if (!raw) {
              toast("Enter a response first", true);
              return;
            }
            const answer = opts.includes("decide") && !raw.startsWith("decide:") ? "decide: " + raw : raw;
            answerDecision(dec.name, answer, noteInput.value, null);
          },
        })
      );
    }

    children.push(actions);
    return el("div", { class: "decision-item" }, ...children);
  }

  async function dispatchPlan(board, issueNum, plannerMode) {
    try {
      const res = await apiFetch(
        "/api/boards/" + encodeURIComponent(board) + "/issues/" + issueNum + "/plan",
        { method: "POST", body: JSON.stringify({ plannerMode }) }
      );
      toast("Dispatched " + res.workload + " (" + plannerMode + ")");
    } catch (err) {
      toast(err.message, true);
    }
  }

  async function answerDecision(name, answer, note, editedPlan) {
    try {
      const payload = { answer };
      if (note && note.trim()) payload.note = note.trim();
      if (editedPlan) payload.editedPlan = editedPlan;
      await apiFetch("/api/decisions/" + encodeURIComponent(name) + "/answer", {
        method: "POST",
        body: JSON.stringify(payload),
      });
      toast("Answered decision " + name + " (" + answer + ")");
    } catch (err) {
      toast(err.message, true);
    }
  }

  async function cancelWorkload(name) {
    try {
      await apiFetch("/api/workloads/" + encodeURIComponent(name) + "/cancel", {
        method: "POST",
        body: "{}",
      });
      toast("Requested cancel on " + name);
    } catch (err) {
      toast(err.message, true);
    }
  }

  async function reviseWorkload(name) {
    const note = window.prompt("Optional revision note for " + name + ":") || "";
    try {
      const res = await apiFetch("/api/workloads/" + encodeURIComponent(name) + "/revise", {
        method: "POST",
        body: JSON.stringify({ note }),
      });
      toast("Created revision " + res.workload);
    } catch (err) {
      toast(err.message, true);
    }
  }

  function renderInitiatives(snap) {
    if (!els.initStrip || !els.initCards) return;
    const items = snap.initiatives || [];
    els.initStrip.classList.toggle("hidden", items.length === 0);
    if (items.length === 0) {
      state.lastInitiativesKey = "";
      return;
    }

    const initKey = JSON.stringify(items.map((i) => [
      i.name, i.title, i.boardName, i.phase, i.paused, i.storiesDone, i.storiesTotal, i.storiesRunning, i.activeTaskRef, i.pendingDecisions,
    ])) + "|ro=" + Boolean(snap.readOnly);
    if (initKey === state.lastInitiativesKey && els.initCards.childNodes.length > 0) {
      return;
    }
    state.lastInitiativesKey = initKey;

    const prevLeft = els.initCards.scrollLeft;
    const activeCount = items.filter((i) => !["Completed", "Failed", "Paused"].includes(i.phase)).length;
    els.initSummary.textContent = activeCount + " active · " + items.length + " total";
    els.initCards.replaceChildren();

    for (const init of items) {
      const isRunning = !init.paused && RUNNING_INITIATIVE_PHASES.has(init.phase);
      const isAwaiting = !init.paused && init.phase === "AwaitingDecisions";
      const progressText = init.storiesTotal > 0
        ? init.storiesDone + "/" + init.storiesTotal + " stories done" + (init.storiesRunning ? " (" + init.storiesRunning + " running)" : "")
        : (init.activeTaskRef ? "active: " + init.activeTaskRef : init.phase);

      let cardClass = "initiative-card";
      let pillClass = "init-phase-pill";
      if (isRunning) {
        cardClass += " initiative-card-running";
        pillClass += " init-phase-running";
      } else if (isAwaiting) {
        cardClass += " initiative-card-awaiting";
        pillClass += " init-phase-awaiting";
      } else if (init.phase === "Failed") {
        pillClass += " init-phase-failed";
      } else if (init.phase === "Completed" || init.phase === "ReadyForRelease") {
        pillClass += " init-phase-done";
      }

      const phaseBadge = el(
        "span",
        { class: pillClass },
        isRunning ? el("span", { class: "spinner-ring" }) : null,
        isAwaiting ? el("span", { class: "live-dot live-dot-amber" }) : null,
        init.phase
      );

      const actions = [];
      if (init.pendingDecisions && init.pendingDecisions.length > 0) {
        actions.push(
          el("button", {
            type: "button",
            class: "btn btn-sm btn-attention",
            text: "Review Decision",
            onclick: () => openDrawer(init.pendingDecisions[0]),
          })
        );
      }
      if (init.activeTaskRef) {
        actions.push(
          el("button", {
            type: "button",
            class: "btn btn-sm",
            text: isRunning ? "Watch Live" : "View Log",
            onclick: () => openActivityDrawer(init.activeTaskRef),
          })
        );
      }
      if (!snap.readOnly && !["Completed", "Failed"].includes(init.phase)) {
        actions.push(
          el("button", {
            type: "button",
            class: "btn btn-sm btn-ghost",
            text: init.paused ? "Resume" : "Pause",
            onclick: () => toggleInitiativePause(init.name, !init.paused),
          })
        );
      }

      els.initCards.appendChild(
        el(
          "div",
          { class: cardClass },
          isRunning ? el("div", { class: "running-progress-bar" }) : null,
          el(
            "div",
            { class: "fleet-card-top" },
            el("span", { class: "fleet-name", text: init.title, title: init.title }),
            phaseBadge
          ),
          el("div", { class: "fleet-meta", text: init.boardName + " · " + progressText }),
          actions.length > 0 ? el("div", { class: "init-actions" }, ...actions) : null
        )
      );
    }
    els.initCards.scrollLeft = prevLeft;
  }

  async function toggleInitiativePause(name, pause) {
    try {
      await apiFetch("/api/initiatives/" + encodeURIComponent(name) + "/" + (pause ? "pause" : "resume"), {
        method: "POST",
        body: "{}",
      });
      toast((pause ? "Paused " : "Resumed ") + name);
    } catch (err) {
      toast(err.message, true);
    }
  }

  function openInitiativeModal() {
    if (!els.initModal || !els.initBoard) return;
    els.initBoard.replaceChildren();
    const boards = (state.snapshot && state.snapshot.boards) || [];
    for (const b of boards) {
      const opt = el("option", { value: b.name, text: b.name + " (" + b.repo + ")" });
      if (state.activeBoard && state.activeBoard === b.name) opt.selected = true;
      els.initBoard.appendChild(opt);
    }
    els.initError.classList.add("hidden");
    els.initModal.classList.remove("hidden");
    els.initTitle.focus();
  }

  function openDrawer(decisionName) {
    closeActivityDrawer();
    state.highlightedDecision = decisionName || "";
    els.drawer.classList.remove("hidden");
  }

  function closeActivityDrawer() {
    if (state.activitySource) {
      state.activitySource.close();
      state.activitySource = null;
    }
    state.activityTask = "";
    if (els.activityDrawer) {
      els.activityDrawer.classList.add("hidden");
    }
  }

  function openActivityDrawer(taskName) {
    if (!taskName || !els.activityDrawer) return;
    els.drawer.classList.add("hidden");
    if (state.activitySource) {
      state.activitySource.close();
      state.activitySource = null;
    }
    state.activityTask = taskName;
    state.activityTurns = [];
    state.activityMeta = null;
    state.activityDone = null;
    state.activityProgressText = "";
    state.activityAutoScroll = true;
    if (els.activityAutoScroll) els.activityAutoScroll.checked = true;
    syncActivityViewButtons();

    els.activityTitle.textContent = shortTaskLabel(taskName);
    els.activityTitle.title = taskName;
    els.activityMeta.textContent = taskName;
    setActivityModePill("Connecting…", "init-phase-pill");
    els.activityPulse.classList.add("hidden");
    els.activityPulse.replaceChildren();
    els.activityFeed.replaceChildren(
      el("div", { class: "muted activity-empty", text: "Connecting to read-only agent stream…" })
    );
    els.activityDrawer.classList.remove("hidden");

    const es = new EventSource("/api/tasks/" + encodeURIComponent(taskName) + "/stream");
    state.activitySource = es;

    es.addEventListener("meta", (ev) => {
      try {
        const meta = JSON.parse(ev.data);
        state.activityMeta = meta;
        const parts = [];
        if (meta.role) parts.push(meta.role);
        if (meta.model) parts.push("model: " + meta.model);
        if (meta.assignedNode) parts.push("node: " + meta.assignedNode);
        if (meta.phase) parts.push(meta.phase);
        els.activityMeta.textContent = parts.join(" · ") || taskName;

        if (meta.mode === "live") {
          setActivityModePill("Live Stream", "init-phase-pill init-phase-running", true);
        } else if (meta.mode === "replay") {
          setActivityModePill("Transcript Replay", "init-phase-pill init-phase-done", false);
        } else {
          setActivityModePill("Live Progress", "init-phase-pill init-phase-running", true);
        }

        if (meta.message) {
          setActivityPulseText(meta.message, false);
        } else if (meta.mode === "live") {
          setActivityPulseText("Connected · awaiting next turn or decode heartbeat…", true);
        }
        renderActivityFeed();
      } catch {
        // ignore malformed meta frame
      }
    });

    es.addEventListener("progress", (ev) => {
      try {
        const p = JSON.parse(ev.data);
        const bits = [];
        if (p.turn) bits.push("Turn " + p.turn);
        if (p.tokens) bits.push(p.tokens + " tok");
        if (p.lastTool) bits.push("last tool: " + p.lastTool);
        if (p.phase) bits.push(p.phase);
        const txt = "Decoding… " + (bits.join(" · ") || "active");
        state.activityProgressText = txt;
        setActivityPulseText(txt, true);
        updateStreamLiveFooter();
      } catch {
        // ignore
      }
    });

    es.onmessage = (ev) => {
      try {
        const turnEv = JSON.parse(ev.data);
        state.activityTurns.push(turnEv);
        if (state.activityMeta && state.activityMeta.mode === "live") {
          const txt = "Completed Turn " + turnEv.turn + " · streaming live…";
          state.activityProgressText = txt;
          setActivityPulseText(txt, true);
        }
        renderActivityFeed();
      } catch {
        // ignore
      }
    };

    es.addEventListener("done", (ev) => {
      try {
        state.activityDone = JSON.parse(ev.data);
      } catch {
        state.activityDone = { phase: "Completed" };
      }
      if (state.activitySource === es) {
        es.close();
        state.activitySource = null;
      }
      const d = state.activityDone;
      const ok = d.phase === "Succeeded" &&
        d.verdict !== "NO-GO" &&
        d.verdict !== "INCOMPLETE" &&
        d.verdict !== "GATE-FAIL" &&
        d.verdict !== "GATE-ERROR" &&
        d.verdict !== "ERROR";
      setActivityModePill(
        (d.verdict || d.phase || "Done"),
        "init-phase-pill " + (ok ? "init-phase-done" : "init-phase-failed"),
        false
      );
      els.activityPulse.classList.add("hidden");
      renderActivityFeed();
    });

    es.addEventListener("error", () => {
      if (state.activityDone) return;
      setActivityModePill("Reconnecting…", "init-phase-pill init-phase-awaiting", false);
    });
  }

  function setActivityModePill(label, cls, spin) {
    if (!els.activityModePill) return;
    els.activityModePill.className = cls;
    els.activityModePill.replaceChildren();
    if (spin) els.activityModePill.appendChild(el("span", { class: "spinner-ring" }));
    els.activityModePill.appendChild(document.createTextNode(label));
  }

  function setActivityPulseText(text, pulsing) {
    if (!els.activityPulse) return;
    els.activityPulse.classList.remove("hidden");
    els.activityPulse.replaceChildren(
      pulsing ? el("span", { class: "live-dot live-dot-running" }) : null,
      el("span", { text })
    );
  }

  function summarizeToolArgs(name, rawArgs) {
    if (!rawArgs) return "";
    try {
      const obj = JSON.parse(rawArgs);
      if (obj.path) return obj.path;
      if (obj.file) return obj.file;
      if (obj.command) return obj.command.slice(0, 90);
      if (obj.cmd) return obj.cmd.slice(0, 90);
      if (obj.query) return obj.query.slice(0, 90);
      if (obj.verdict) return obj.verdict + (obj.summary ? " — " + String(obj.summary).slice(0, 70) : "");
    } catch {
      // fall through
    }
    return rawArgs.length > 90 ? rawArgs.slice(0, 90) + "…" : rawArgs;
  }

  function isErrorToolText(text) {
    if (!text) return false;
    return /\b(FAIL|ERROR|error:|exit status [1-9]|panic:|forbidden)\b/.test(text);
  }

  function turnMatchesFilter(turnEv, filter) {
    if (filter === "all") return true;
    const msgs = turnEv.messages || [];
    if (filter === "tools") {
      return msgs.some((m) => (m.tool_calls && m.tool_calls.length > 0) || m.role === "tool");
    }
    if (filter === "errors") {
      return msgs.some((m) => isErrorToolText(m.content));
    }
    return true;
  }

  function syncActivityViewButtons() {
    if (!els.activityViewToggle) return;
    for (const b of els.activityViewToggle.querySelectorAll("button[data-view]")) {
      b.classList.toggle("active", b.dataset.view === state.activityView);
    }
  }

  function updateStreamLiveFooter() {
    const footerText = document.getElementById("stream-live-footer-text");
    if (footerText && state.activityProgressText) {
      footerText.textContent = state.activityProgressText;
    }
  }

  function parseToolOutput(raw) {
    if (!raw) return { text: "", exitCode: null };
    try {
      const obj = JSON.parse(raw);
      if (obj && typeof obj === "object" && ("stdout" in obj || "stderr" in obj || "exit_code" in obj)) {
        const parts = [];
        if (obj.stdout && String(obj.stdout).trim()) parts.push(String(obj.stdout).trimEnd());
        if (obj.stderr && String(obj.stderr).trim()) parts.push(String(obj.stderr).trimEnd());
        return {
          text: parts.join("\n"),
          exitCode: typeof obj.exit_code === "number" ? obj.exit_code : null,
        };
      }
    } catch {
      // plain text tool output
    }
    return { text: raw, exitCode: null };
  }

  function toolVerbMeta(fnName) {
    const n = (fnName || "").toLowerCase();
    if (n === "bash" || n === "run_command" || n === "exec") return { label: "RUN", cls: "stream-verb-run" };
    if (n === "write_file" || n === "str_replace" || n === "edit_file" || n === "apply_patch") {
      return { label: "EDIT", cls: "stream-verb-edit" };
    }
    if (n === "grep" || n === "grep_search" || n === "search") return { label: "SEARCH", cls: "stream-verb-search" };
    if (n === "read_file" || n === "list_dir" || n === "fetch_issue") return { label: "READ", cls: "stream-verb-read" };
    if (n === "submit_result") return { label: "SUBMIT", cls: "stream-verb-submit" };
    return { label: fnName.toUpperCase().slice(0, 10) || "TOOL", cls: "stream-verb-read" };
  }

  function tailPreviewLines(text, maxLines) {
    if (!text) return { preview: "", truncated: false, totalLines: 0 };
    const lines = text.split("\n");
    if (lines.length <= maxLines && text.length <= 600) {
      return { preview: text, truncated: false, totalLines: lines.length };
    }
    const slice = lines.slice(-maxLines).join("\n");
    const clipped = slice.length > 600 ? "…" + slice.slice(-600) : slice;
    return { preview: clipped, truncated: true, totalLines: lines.length };
  }

  function renderActivityFeed() {
    if (!els.activityFeed) return;
    const feed = els.activityFeed;
    const prevTop = feed.scrollTop;
    feed.replaceChildren();

    const filtered = state.activityTurns.filter((t) => turnMatchesFilter(t, state.activityFilter));
    if (filtered.length === 0 && !state.activityDone) {
      const msg = state.activityTurns.length === 0
        ? (state.activityMeta && state.activityMeta.mode === "status-only"
            ? "Waiting for task progress or completion transcript…"
            : "Waiting for agent activity…")
        : "No events match the selected filter.";
      feed.appendChild(el("div", { class: "muted activity-empty", text: msg }));
      return;
    }

    if (state.activityView === "stream") {
      feed.appendChild(renderStreamTimeline(filtered));
    } else {
      for (const turnEv of filtered) {
        feed.appendChild(renderTurnCard(turnEv));
      }
    }

    if (state.activityDone) {
      const d = state.activityDone;
      const ok = d.phase === "Succeeded" &&
        d.verdict !== "NO-GO" &&
        d.verdict !== "INCOMPLETE" &&
        d.verdict !== "GATE-FAIL" &&
        d.verdict !== "GATE-ERROR" &&
        d.verdict !== "ERROR";
      const doneCard = el(
        "div",
        { class: "activity-done-card " + (ok ? "activity-done-ok" : "activity-done-err") },
        el(
          "div",
          { class: "card-meta" },
          el("strong", { text: "Final Outcome · " + (d.verdict || d.phase || "Done") }),
          el("span", { class: "muted", text: d.turnCount ? d.turnCount + " turns" + (d.truncated ? " (truncated)" : "") : "" })
        ),
        d.summary ? el("div", { class: "activity-done-summary", text: d.summary }) : null,
        d.transcriptRef ? el("div", { class: "muted activity-transcript-ref", text: "Transcript ConfigMap: " + d.transcriptRef }) : null
      );
      feed.appendChild(doneCard);
    } else if (state.activityView === "stream") {
      const liveFooter = el(
        "div",
        { class: "stream-live-footer" },
        el("span", { class: "spinner-ring" }),
        el("span", {
          id: "stream-live-footer-text",
          text: state.activityProgressText || "Agent working… streaming live",
        })
      );
      liveFooter.lastChild.id = "stream-live-footer-text";
      feed.appendChild(liveFooter);
    }

    if (state.activityAutoScroll) {
      feed.scrollTop = feed.scrollHeight;
    } else {
      feed.scrollTop = prevTop;
    }
  }

  function renderStreamTimeline(turns) {
    const timeline = el("div", { class: "stream-timeline" });

    for (const turnEv of turns) {
      const msgs = turnEv.messages || [];
      const toolResultsById = new Map();
      for (const m of msgs) {
        if (m.role === "tool" && m.tool_call_id) {
          toolResultsById.set(m.tool_call_id, m);
        }
      }
      const renderedToolResults = new Set();

      for (const m of msgs) {
        if (m.role === "assistant") {
          if (m.reasoning_content && m.reasoning_content.trim() && state.activityFilter === "all") {
            const fullThought = m.reasoning_content.trim();
            const isLong = fullThought.length > 260;
            const snippet = isLong ? fullThought.slice(0, 260).trimEnd() + "…" : fullThought;
            const thoughtBlock = el("div", { class: "stream-item stream-thought" });
            if (isLong) {
              thoughtBlock.appendChild(
                el(
                  "details",
                  { class: "stream-thought-details" },
                  el(
                    "summary",
                    { class: "stream-thought-summary" },
                    el("span", { class: "stream-thought-tag", text: "Thought" }),
                    el("span", { class: "stream-thought-preview", text: snippet }),
                    el("span", { class: "stream-expand-hint", text: "full (" + fullThought.length + ")" })
                  ),
                  el("pre", { class: "turn-pre turn-pre-reasoning", text: fullThought })
                )
              );
            } else {
              thoughtBlock.appendChild(
                el(
                  "div",
                  { class: "stream-thought-inline" },
                  el("span", { class: "stream-thought-tag", text: "Thought" }),
                  el("span", { text: snippet })
                )
              );
            }
            timeline.appendChild(thoughtBlock);
          }

          if (m.content && m.content.trim() && state.activityFilter === "all") {
            timeline.appendChild(
              el(
                "div",
                { class: "stream-item stream-prose" },
                el("span", { class: "stream-dot stream-dot-prose" }),
                el("div", { class: "stream-prose-text", text: m.content.trim() })
              )
            );
          }

          if (m.tool_calls && m.tool_calls.length > 0) {
            for (const tc of m.tool_calls) {
              const fnName = (tc.function && tc.function.name) || "tool";
              const fnArgs = (tc.function && tc.function.arguments) || "";
              const res = tc.id ? toolResultsById.get(tc.id) : null;
              if (res && tc.id) renderedToolResults.add(tc.id);
              const parsed = parseToolOutput(res ? res.content : "");
              const hasErr = (parsed.exitCode !== null && parsed.exitCode !== 0) ||
                (res && isErrorToolText(res.content));
              if (state.activityFilter === "errors" && !hasErr) continue;

              const verb = toolVerbMeta(fnName);
              const argSummary = summarizeToolArgs(fnName, fnArgs);

              const headerRow = el(
                "div",
                { class: "stream-step-head" },
                el("span", { class: "stream-verb " + verb.cls, text: verb.label }),
                el("span", { class: "stream-step-target", text: argSummary || fnName, title: fnArgs })
              );
              if (parsed.exitCode !== null) {
                headerRow.appendChild(
                  el("span", {
                    class: parsed.exitCode === 0 ? "stream-exit stream-exit-ok" : "stream-exit stream-exit-err",
                    text: parsed.exitCode === 0 ? "✓ 0" : "✗ " + parsed.exitCode,
                  })
                );
              } else if (hasErr) {
                headerRow.appendChild(el("span", { class: "stream-exit stream-exit-err", text: "error" }));
              }

              const step = el(
                "div",
                { class: hasErr ? "stream-item stream-step stream-step-err" : "stream-item stream-step" },
                el("span", { class: hasErr ? "stream-dot stream-dot-err" : "stream-dot stream-dot-tool" }),
                headerRow
              );

              // Show inline output preview automatically for bash / errors / submit_result
              // so you can read what happened without clicking every tool row.
              const showInlineOut = parsed.text && (
                verb.label === "RUN" || verb.label === "SUBMIT" || hasErr
              );
              if (showInlineOut) {
                const { preview, truncated, totalLines } = tailPreviewLines(parsed.text, hasErr ? 10 : 6);
                step.appendChild(el("pre", { class: "stream-terminal-preview", text: preview }));
                if (truncated) {
                  step.appendChild(
                    el(
                      "details",
                      { class: "stream-more-details" },
                      el("summary", { text: "Show full output (" + totalLines + " lines)" }),
                      el("pre", { class: "turn-pre turn-pre-out", text: parsed.text })
                    )
                  );
                }
              } else if (parsed.text || fnArgs) {
                step.appendChild(
                  el(
                    "details",
                    { class: "stream-more-details" },
                    el("summary", { text: parsed.text ? "Inspect output (" + parsed.text.length + " chars)" : "Inspect args" }),
                    fnArgs ? el("pre", { class: "turn-pre", text: fnArgs }) : null,
                    parsed.text ? el("pre", { class: "turn-pre turn-pre-out", text: parsed.text }) : null
                  )
                );
              }
              timeline.appendChild(step);
            }
          }
        } else if (m.role === "tool") {
          if (m.tool_call_id && renderedToolResults.has(m.tool_call_id)) continue;
          const parsed = parseToolOutput(m.content || "");
          const hasErr = (parsed.exitCode !== null && parsed.exitCode !== 0) || isErrorToolText(m.content);
          if (state.activityFilter === "errors" && !hasErr) continue;
          const { preview } = tailPreviewLines(parsed.text, 5);
          timeline.appendChild(
            el(
              "div",
              { class: hasErr ? "stream-item stream-step stream-step-err" : "stream-item stream-step" },
              el("span", { class: hasErr ? "stream-dot stream-dot-err" : "stream-dot stream-dot-tool" }),
              el(
                "div",
                { class: "stream-step-head" },
                el("span", { class: "stream-verb stream-verb-read", text: m.name || "RESULT" })
              ),
              preview ? el("pre", { class: "stream-terminal-preview", text: preview }) : null
            )
          );
        } else if (m.content && m.content.trim()) {
          if (state.activityFilter === "errors" && !isErrorToolText(m.content)) continue;
          timeline.appendChild(
            el("div", { class: "stream-item turn-system-note", text: "[" + m.role + "] " + m.content.trim() })
          );
        }
      }
    }

    return timeline;
  }

  function renderTurnCard(turnEv) {
    const msgs = turnEv.messages || [];
    const timeStr = turnEv.at ? new Date(turnEv.at).toLocaleTimeString() : "";
    const card = el(
      "div",
      { class: "turn-card" },
      el(
        "div",
        { class: "turn-card-header" },
        el("span", { class: "turn-badge", text: "Turn " + turnEv.turn }),
        timeStr ? el("span", { class: "muted", text: timeStr }) : null
      )
    );

    const toolResultsById = new Map();
    for (const m of msgs) {
      if (m.role === "tool" && m.tool_call_id) {
        toolResultsById.set(m.tool_call_id, m);
      }
    }
    const renderedToolResults = new Set();

    for (const m of msgs) {
      if (m.role === "assistant") {
        if (m.reasoning_content && m.reasoning_content.trim()) {
          const rLen = m.reasoning_content.trim().length;
          card.appendChild(
            el(
              "details",
              { class: "turn-reasoning" },
              el("summary", { text: "Reasoning (" + rLen + " chars)" }),
              el("pre", { class: "turn-pre turn-pre-reasoning", text: m.reasoning_content.trim() })
            )
          );
        }
        if (m.content && m.content.trim()) {
          card.appendChild(el("div", { class: "turn-assistant-text", text: m.content.trim() }));
        }
        if (m.tool_calls && m.tool_calls.length > 0) {
          for (const tc of m.tool_calls) {
            const fnName = (tc.function && tc.function.name) || "tool";
            const fnArgs = (tc.function && tc.function.arguments) || "";
            const res = tc.id ? toolResultsById.get(tc.id) : null;
            if (res && tc.id) renderedToolResults.add(tc.id);
            const hasErr = res && isErrorToolText(res.content);
            const details = el(
              "details",
              { class: hasErr ? "turn-tool turn-tool-err" : "turn-tool" },
              el(
                "summary",
                { class: "turn-tool-summary" },
                el("span", { class: "turn-tool-name", text: fnName }),
                el("span", { class: "turn-tool-arg-preview", text: summarizeToolArgs(fnName, fnArgs) })
              )
            );
            if (fnArgs) {
              details.appendChild(el("pre", { class: "turn-pre", text: fnArgs }));
            }
            if (res && res.content) {
              details.appendChild(el("div", { class: "turn-tool-out-label", text: "Output" }));
              details.appendChild(el("pre", { class: "turn-pre turn-pre-out", text: res.content }));
            }
            card.appendChild(details);
          }
        }
      } else if (m.role === "tool") {
        if (m.tool_call_id && renderedToolResults.has(m.tool_call_id)) continue;
        const hasErr = isErrorToolText(m.content);
        card.appendChild(
          el(
            "details",
            { class: hasErr ? "turn-tool turn-tool-err" : "turn-tool" },
            el(
              "summary",
              { class: "turn-tool-summary" },
              el("span", { class: "turn-tool-name", text: m.name || "tool_result" }),
              el("span", { class: "turn-tool-arg-preview", text: (m.content || "").slice(0, 80) })
            ),
            el("pre", { class: "turn-pre turn-pre-out", text: m.content || "" })
          )
        );
      } else if (m.content && m.content.trim()) {
        card.appendChild(
          el("div", { class: "turn-system-note", text: "[" + m.role + "] " + m.content.trim() })
        );
      }
    }
    return card;
  }

  els.inboxToggle.addEventListener("click", () => {
    closeActivityDrawer();
    els.drawer.classList.toggle("hidden");
  });
  els.drawerClose.addEventListener("click", () => {
    els.drawer.classList.add("hidden");
  });
  if (els.activityClose) {
    els.activityClose.addEventListener("click", closeActivityDrawer);
  }
  if (els.activityViewToggle) {
    syncActivityViewButtons();
    els.activityViewToggle.addEventListener("click", (e) => {
      const btn = e.target.closest("button[data-view]");
      if (!btn) return;
      const mode = btn.dataset.view;
      if (mode !== "stream" && mode !== "turns") return;
      state.activityView = mode;
      try {
        window.localStorage.setItem("meitheal.activityViewMode", mode);
      } catch {
        // ignore storage errors
      }
      syncActivityViewButtons();
      renderActivityFeed();
    });
  }
  if (els.activityFilters) {
    els.activityFilters.addEventListener("click", (e) => {
      const btn = e.target.closest("button[data-filter]");
      if (!btn) return;
      state.activityFilter = btn.dataset.filter || "all";
      for (const b of els.activityFilters.querySelectorAll("button[data-filter]")) {
        b.classList.toggle("active", b === btn);
      }
      renderActivityFeed();
    });
  }
  if (els.activityAutoScroll) {
    els.activityAutoScroll.addEventListener("change", () => {
      state.activityAutoScroll = els.activityAutoScroll.checked;
      if (state.activityAutoScroll && els.activityFeed) {
        els.activityFeed.scrollTop = els.activityFeed.scrollHeight;
      }
    });
  }
  if (els.activityFeed) {
    els.activityFeed.addEventListener("scroll", () => {
      const f = els.activityFeed;
      const nearBottom = f.scrollHeight - f.scrollTop - f.clientHeight < 48;
      if (!nearBottom && state.activityAutoScroll) {
        state.activityAutoScroll = false;
        if (els.activityAutoScroll) els.activityAutoScroll.checked = false;
      }
    });
  }
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      closeActivityDrawer();
      els.drawer.classList.add("hidden");
    }
  });

  if (els.newInitBtn) {
    els.newInitBtn.addEventListener("click", openInitiativeModal);
  }
  if (els.initCancelBtn) {
    els.initCancelBtn.addEventListener("click", () => {
      els.initModal.classList.add("hidden");
    });
  }
  if (els.initForm) {
    els.initForm.addEventListener("submit", async (e) => {
      e.preventDefault();
      els.initError.classList.add("hidden");
      const constraints = els.initConstraints.value
        .split("\n")
        .map((s) => s.trim())
        .filter(Boolean);
      try {
        const res = await apiFetch("/api/initiatives", {
          method: "POST",
          body: JSON.stringify({
            board: els.initBoard.value,
            title: els.initTitle.value.trim(),
            goal: els.initGoal.value.trim(),
            constraints,
            requirePRDApproval: els.initRequirePRD.checked,
          }),
        });
        els.initForm.reset();
        els.initRequirePRD.checked = true;
        els.initModal.classList.add("hidden");
        toast("Launched Initiative " + res.initiative);
      } catch (err) {
        els.initError.textContent = err.message;
        els.initError.classList.remove("hidden");
      }
    });
  }

  els.logoutBtn.addEventListener("click", async () => {
    try {
      await apiFetch("/api/auth/session", { method: "DELETE" });
    } catch {
      // ignore
    }
    showAuthModal();
  });

  els.authForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    els.authError.classList.add("hidden");
    const token = els.authToken.value.trim();
    if (!token) return;
    try {
      const resp = await fetch("/api/auth/session", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ token }),
      });
      if (!resp.ok) {
        els.authError.textContent = "Invalid token";
        els.authError.classList.remove("hidden");
        return;
      }
      els.authToken.value = "";
      els.authModal.classList.add("hidden");
      await loadInitialAndConnect();
    } catch (err) {
      els.authError.textContent = err.message;
      els.authError.classList.remove("hidden");
    }
  });

  loadInitialAndConnect();
})();
