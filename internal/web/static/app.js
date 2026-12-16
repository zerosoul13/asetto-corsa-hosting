"use strict";

// Progressive enhancement for the admin screen. The page works without this
// file; with it, commands run without a reload, the screen follows
// transitions, and times show in local time. The server renders all markup:
// when the state changes this script swaps in a freshly rendered page.
(() => {
  const STEADY_MS = Number(document.body.dataset.steadyPoll) * 1000;
  const ACTIVE_MS = Number(document.body.dataset.activePoll) * 1000;
  const announcer = document.getElementById("announcer");
  let pending = false;
  let timer = 0;

  if (location.search) history.replaceState(null, "", location.pathname);

  const pad = (n) => String(n).padStart(2, "0");
  const clock = (d) => `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;

  function duration(ms) {
    let s = Math.max(0, Math.floor(ms / 1000));
    const d = Math.floor(s / 86400);
    const h = Math.floor((s %= 86400) / 3600);
    const m = Math.floor((s %= 3600) / 60);
    s %= 60;
    if (d) return `${d}d ${h}h`;
    if (h) return `${h}h ${pad(m)}m`;
    if (m) return `${m}m ${pad(s)}s`;
    return `${s}s`;
  }

  function localize(root) {
    for (const t of root.querySelectorAll("time[datetime]")) {
      const d = new Date(t.dateTime);
      t.textContent = clock(d);
      t.title = d.toLocaleString();
    }
    tick();
  }

  function tick() {
    for (const el of document.querySelectorAll("[data-ago]")) {
      const since = new Date(el.dataset.ago);
      const span = duration(Date.now() - since);
      el.textContent = el.dataset.agoForm === "ago" ? `${span} ago` : `for ${span}`;
      el.title = `${el.dataset.agoForm === "ago" ? "At" : "Since"} ${since.toLocaleString()}`;
    }
  }

  function say(text) {
    announcer.textContent = "";
    setTimeout(() => { announcer.textContent = text; }, 50);
  }

  function showNotice(text, tone) {
    const el = document.getElementById("notice");
    el.className = `notice notice-${tone}`;
    el.textContent = text;
    el.hidden = false;
  }

  // focusKey names the control that had focus, so it survives a page swap.
  function focusKey() {
    const el = document.activeElement;
    if (!el || !document.getElementById("main").contains(el)) return null;
    if (el.form) return `form[action="${el.form.getAttribute("action")}"] button`;
    if (el.tagName === "SUMMARY" && el.parentElement.id) return `#${el.parentElement.id} > summary`;
    return el.id ? `#${el.id}` : null;
  }

  function restoreFocus(key) {
    if (!key) return;
    const el = document.querySelector(key);
    (el && !el.disabled ? el : document.getElementById("instance-title")).focus();
  }

  async function swapPage(key) {
    const res = await fetch("/", { credentials: "same-origin", cache: "no-store" });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const doc = new DOMParser().parseFromString(await res.text(), "text/html");
    const main = document.getElementById("main");
    // Disclosures the user opened stay open across the swap.
    const open = [...main.querySelectorAll("details[open][id]")].map((d) => d.id);
    main.replaceChildren(...doc.getElementById("main").childNodes);
    for (const id of open) document.getElementById(id)?.setAttribute("open", "");
    document.title = doc.title;
    localize(main);
    restoreFocus(key);
  }

  // schedule polls after the interval the server chose for the current state.
  // Without one it falls back to the steady interval; it never goes below the
  // active one.
  function schedule(seconds) {
    clearTimeout(timer);
    timer = setTimeout(poll, Math.max(Number(seconds) * 1000 || STEADY_MS, ACTIVE_MS));
  }

  // patchLive updates the player count and session in place, so a player
  // joining does not re-render the page, close a disclosure or move focus.
  function patchLive(card, view) {
    const live = `${view.players}|${view.session}`;
    if (card.dataset.live === live) return;
    card.dataset.live = live;
    for (const [id, text] of [["players", view.players], ["session", view.session]]) {
      const el = document.getElementById(id);
      if (!el) continue;
      el.textContent = text;
      el.classList.toggle("unknown", text === "Unknown");
    }
  }

  const cardPoll = () => document.getElementById("instance").dataset.poll;

  // apply brings the screen up to date with view and reports whether the
  // state had changed.
  async function apply(view, key) {
    const card = document.getElementById("instance");
    const reach = document.getElementById("reach");
    const currentInvite = document.querySelector("[data-invite-link]");
    const currentTailnetInvite = document.querySelector("[data-tailnet-invite-link]");
    const changed = card.dataset.state !== view.state || card.dataset.since !== view.since ||
      card.dataset.apply !== (view.apply?.key || "") ||
      card.dataset.platform !== (view.platform?.text || "") ||
      reach.dataset.checked !== (view.reachability.checkedAt || "") ||
      (currentInvite?.textContent || "") !== (view.invite || "") ||
      (currentTailnetInvite?.textContent || "") !== (view.tailnetInvite || "");
    if (changed) {
      await swapPage(key);
    } else {
      const observed = document.getElementById("observed");
      observed.dateTime = view.observedAt;
      patchLive(card, view);
      const beat = document.getElementById("heartbeat");
      if (beat && view.platform?.lastHeartbeat) {
        beat.dataset.ago = view.platform.lastHeartbeat;
        beat.className = "num";
      }
      localize(observed.parentElement);
    }
    schedule(view.pollSeconds);
    return changed;
  }

  function stateMessage(view) {
    // A failure line may already end with a sentence of advice.
    return view.failure ? `Server is ${view.state}. ${view.failure.replace(/\.?$/, ".")}` : `Server is ${view.state}.`;
  }

  async function poll(manual) {
    clearTimeout(timer);
    if (pending) return;
    try {
      const res = await fetch("/api/status", { headers: { Accept: "application/json" }, credentials: "same-origin", cache: "no-store" });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const view = await res.json();
      const key = focusKey();
      const changed = await apply(view, key);
      if (manual && !changed) await swapPage(key);
      if (changed) say(stateMessage(view));
      else if (manual) say(`Refreshed. ${stateMessage(view)}`);
    } catch {
      showNotice("Lost contact with hostd. It will try again in a minute, or use Refresh.", "bad");
      schedule();
    }
  }

  function setPending(button) {
    for (const b of document.querySelectorAll("#main form button")) b.disabled = true;
    button.classList.add("is-pending");
    button.setAttribute("aria-busy", "true");
    button.querySelector("use").setAttribute("href", "#i-spinner");
    button.querySelector(".btn-label").textContent = button.dataset.pending;
  }

  document.addEventListener("submit", async (event) => {
    const form = event.target;
    if (!(form instanceof HTMLFormElement) || !/^\/(actions|reachability)\//.test(form.getAttribute("action"))) return;
    event.preventDefault();
    if (pending) return;
    pending = true;
    clearTimeout(timer);
    const key = focusKey() || `form[action="${form.getAttribute("action")}"] button`;
    const button = event.submitter || form.querySelector("button");
    setPending(button);

    let notice = { text: "Could not reach hostd.", tone: "bad" };
    let view = null;
    try {
      const res = await fetch(form.action, {
        method: "POST",
        body: new URLSearchParams(new FormData(form)),
        headers: { Accept: "application/json" },
        credentials: "same-origin",
        cache: "no-store",
      });
      if ((res.headers.get("Content-Type") || "").startsWith("application/json")) {
        ({ notice, status: view } = await res.json());
      } else if (res.status === 403) {
        notice = { text: "This page was out of date and has been reloaded. Try again.", tone: "bad" };
      } else {
        notice = { text: `Command failed (HTTP ${res.status}).`, tone: "bad" };
      }
    } catch {
      // keep the default notice
    }
    pending = false;
    try {
      if (view) await apply(view, key);
      else { await swapPage(key); schedule(cardPoll()); }
    } catch {
      schedule();
    }
    showNotice(notice.text, notice.tone);
    say(notice.text);
  });

  document.getElementById("refresh").addEventListener("click", async (event) => {
    event.preventDefault();
    const link = event.currentTarget;
    link.classList.add("is-pending");
    await poll(true);
    link.classList.remove("is-pending");
  });

  document.addEventListener("click", async (event) => {
    if (!(event.target instanceof Element)) return;
    const button = event.target.closest("[data-copy-target]");
    if (!button) return;
    const link = document.getElementById(button.dataset.copyTarget);
    const status = button.closest(".invite-link")?.querySelector("[data-copy-status]");
    if (!link || !status) return;
    try {
      await navigator.clipboard.writeText(link.textContent);
      status.textContent = "Copied";
    } catch {
      status.textContent = "Could not copy link.";
    }
  });

  localize(document);
  setInterval(tick, 1000);
  schedule(cardPoll());
})();
