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

  const state = {
    snapshot: null,
    activeBoard: "",
    eventSource: null,
    highlightedDecision: "",
  };

  const els = {
    sseBadge: document.getElementById("sse-badge"),
    readonlyBadge: document.getElementById("readonly-badge"),
    boardTabs: document.getElementById("board-tabs"),
    inboxToggle: document.getElementById("inbox-toggle"),
    inboxCount: document.getElementById("inbox-count"),
    logoutBtn: document.getElementById("logout-btn"),
    fleetSummary: document.getElementById("fleet-summary"),
    fleetCards: document.getElementById("fleet-cards"),
    kanbanBoard: document.getElementById("kanban-board"),
    drawer: document.getElementById("decision-drawer"),
    drawerClose: document.getElementById("drawer-close"),
    decisionList: document.getElementById("decision-list"),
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

    els.readonlyBadge.classList.toggle("hidden", !snap.readOnly);
    const pendingCount = (snap.decisions || []).length;
    els.inboxCount.textContent = String(pendingCount);

    renderBoardTabs(snap);
    renderFleetStrip(snap);
    renderKanban(snap);
    renderDecisions(snap);
  }

  function renderBoardTabs(snap) {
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

  function renderFleetStrip(snap) {
    els.fleetCards.replaceChildren();
    const nodes = (snap.fleet && snap.fleet.nodes) || [];
    const llmk = (snap.fleet && snap.fleet.llmkube) || [];
    const onlineNodes = nodes.filter((n) => n.online).length;
    els.fleetSummary.textContent =
      onlineNodes + "/" + nodes.length + " FleetNodes online · " + llmk.length + " LLMKube services";

    for (const n of nodes) {
      const dotClass = n.online ? "dot-online" : (n.alwaysOn ? "dot-offline" : "dot-sleep");
      const statusText = n.online
        ? "online · " + n.activeTasks + " active"
        : (n.alwaysOn ? "offline" : "sleeping laptop");
      els.fleetCards.appendChild(
        el(
          "div",
          { class: "fleet-card" },
          el(
            "div",
            { class: "fleet-card-top" },
            el("span", { class: "fleet-name", text: n.name }),
            el("span", { class: "dot " + dotClass, title: statusText })
          ),
          el("div", { class: "fleet-meta", text: statusText })
        )
      );
    }

    for (const svc of llmk) {
      const dotClass = svc.ready ? "dot-online" : "dot-sleep";
      const label = svc.kind + (svc.model ? " · " + svc.model : "") + (svc.phase ? " (" + svc.phase + ")" : "");
      els.fleetCards.appendChild(
        el(
          "div",
          { class: "fleet-card" },
          el(
            "div",
            { class: "fleet-card-top" },
            el("span", { class: "fleet-name", text: svc.name }),
            el("span", { class: "dot " + dotClass, title: label })
          ),
          el("div", { class: "fleet-meta", text: label })
        )
      );
    }
  }

  function renderKanban(snap) {
    els.kanbanBoard.replaceChildren();
    const boards = boardMap();
    const cardsByCol = new Map(COLUMNS.map((c) => [c.key, []]));
    for (const card of snap.cards || []) {
      const list = cardsByCol.get(card.column);
      if (list) list.push(card);
    }

    for (const col of COLUMNS) {
      const list = cardsByCol.get(col.key) || [];
      const body = el("div", { class: "column-body" });
      if (list.length === 0) {
        body.appendChild(el("div", { class: "muted", text: "No items" }));
      } else {
        for (const card of list) {
          body.appendChild(renderCard(card, boards.get(card.boardName), snap.readOnly));
        }
      }
      els.kanbanBoard.appendChild(
        el(
          "section",
          { class: "column" },
          el(
            "div",
            { class: "column-header" },
            el("span", { class: "column-title", text: col.title }),
            el("span", { class: "column-count", text: String(list.length) })
          ),
          body
        )
      );
    }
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

    if (card.tasks && card.tasks.length > 0) {
      const tList = el("div", { class: "task-list" });
      for (const t of card.tasks) {
        let prog = t.phase || "Pending";
        if (t.assignedNode) prog += " @ " + t.assignedNode;
        if (t.liveProgress && t.liveProgress.currentTurn) {
          prog += " · T" + t.liveProgress.currentTurn;
          if (t.liveProgress.lastTool) prog += " " + t.liveProgress.lastTool;
        }
        const row = el(
          "div",
          { class: "task-row" },
          el(
            "div",
            { class: "task-row-top" },
            el("span", { text: t.kind }),
            el("span", { class: "muted", text: prog })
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
    return el("article", { class: "card" }, ...nodes);
  }

  function renderDecisions(snap) {
    els.decisionList.replaceChildren();
    const list = snap.decisions || [];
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

    const children = [
      header,
      el("div", { class: "card-title", text: dec.summary }),
    ];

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

  function openDrawer(decisionName) {
    state.highlightedDecision = decisionName || "";
    els.drawer.classList.remove("hidden");
  }

  els.inboxToggle.addEventListener("click", () => {
    els.drawer.classList.toggle("hidden");
  });
  els.drawerClose.addEventListener("click", () => {
    els.drawer.classList.add("hidden");
  });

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
