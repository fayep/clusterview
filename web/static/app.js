// ClusterView UI: plain JS, no build step. State lives in the URL hash so views are linkable:
//   #view=<ClusterView>&tab=deployments&node=<node>&deployment=<namespace>/<name>
// Without tab, the Nodes tab is shown. Each tab keeps its own selection.
"use strict";

const PHASES = ["Running", "Pending", "Succeeded", "Failed", "Unknown"];
// state.deployments is null until the list has loaded for the current view and tab.
// state.detail is null or { key, item, events, eventsAt }, where key is the detailKey it was loaded for.
const state = { view: "", tab: "nodes", node: "", deployment: "", pod: null, snapshot: null, deployments: null, views: [], detail: null, podFilter: "" };

// ---------- tiny DOM helpers: text goes in via textContent; API data must never be parsed as HTML ----------

function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "style") el.style.cssText = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat()) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}
const $ = (sel) => document.querySelector(sel);

// rowAction returns the attributes of a table row that runs fn on click, Enter or Space. key
// identifies the row among its siblings across redraws (see replaceKeepingFocus).
function rowAction(key, fn) {
  return {
    tabindex: 0, "data-key": key, onclick: fn,
    onkeydown: (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); fn(); } },
  };
}
function focusRow(container, key) {
  const row = [...container.querySelectorAll("[data-key]")].find((r) => r.dataset.key === key);
  if (row) row.focus({ preventScroll: true });
  return Boolean(row);
}

// replaceKeepingFocus replaces el's children. If the focus was inside el, it moves to the new
// element with the same id (keeping a text cursor), or else to the row with the same data-key.
function replaceKeepingFocus(el, ...children) {
  const active = el.contains(document.activeElement) ? document.activeElement : null;
  const id = active?.id;
  const key = active?.closest("[data-key]")?.dataset.key;
  const cursor = active instanceof HTMLInputElement ? [active.selectionStart, active.selectionEnd] : null;
  el.replaceChildren(...children);
  if (id) {
    const next = document.getElementById(id);
    if (!next) return;
    next.focus({ preventScroll: true });
    if (cursor) next.setSelectionRange(...cursor);
  } else if (key) {
    focusRow(el, key);
  }
}

// ---------- copy to clipboard ----------

const SVG_NS = "http://www.w3.org/2000/svg";
const ICONS = {
  copy: ["M5.5 2.5h6a1 1 0 0 1 1 1v6", "M3.5 5h6a1 1 0 0 1 1 1v7a1 1 0 0 1-1 1h-6a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1z"],
  check: ["M3 8.5l3 3 7-7"],
  cross: ["M4 4l8 8", "M12 4l-8 8"],
};
function icon(name) {
  const svg = document.createElementNS(SVG_NS, "svg");
  for (const [k, v] of Object.entries({ viewBox: "0 0 16 16", width: "14", height: "14", "aria-hidden": "true" })) svg.setAttribute(k, v);
  for (const d of ICONS[name]) {
    const path = document.createElementNS(SVG_NS, "path");
    path.setAttribute("d", d);
    svg.append(path);
  }
  return svg;
}

// navigator.clipboard exists only in secure contexts (https or localhost); the UI may also be
// served over plain http (e.g. a LoadBalancer IP), where the textarea fallback is used.
async function writeClipboard(text) {
  if (navigator.clipboard && window.isSecureContext) {
    await navigator.clipboard.writeText(text);
    return;
  }
  const ta = h("textarea", { readonly: true, style: "position:fixed;top:-1000px;opacity:0" });
  ta.value = text;
  document.body.append(ta);
  ta.select();
  try {
    if (!document.execCommand("copy")) throw new Error("copy command was rejected");
  } finally {
    ta.remove();
  }
}

// copyButton copies text when clicked. Clicks and key presses don't reach enclosing elements,
// so a button inside a clickable table row doesn't also select the row.
function copyButton(text, label) {
  const name = label ? `${label} ${text}` : text;
  const btn = h("button", { type: "button", class: "copy", title: `Copy ${label || ""}`.trim(), "aria-label": `Copy ${name}` }, icon("copy"));
  let timer;
  const show = (state, title) => {
    clearTimeout(timer);
    btn.className = state ? `copy ${state}` : "copy";
    btn.title = title;
    btn.replaceChildren(icon(state === "copied" ? "check" : state === "copy-failed" ? "cross" : "copy"));
  };
  btn.addEventListener("keydown", (e) => e.stopPropagation());
  btn.addEventListener("click", async (e) => {
    e.stopPropagation();
    try {
      await writeClipboard(text);
      show("copied", "Copied");
      $("#announce").textContent = `Copied ${name}`;
    } catch (err) {
      show("copy-failed", `Copy failed: ${err.message || err}`);
    }
    timer = setTimeout(() => show("", `Copy ${label || ""}`.trim()), 1500);
  });
  return btn;
}

// copyable renders an identifier followed by its copy button, or a dash if text is empty. The
// button always copies text; display, if given, is shown instead.
function copyable(text, label, cls = "mono", display = text) {
  if (!text) return h("span", { class: "muted" }, "–");
  return h("span", { class: `copyable ${cls}` }, h("span", {}, display), copyButton(text, label));
}

// versionLabel shortens a build version for display: "0.2.0" → "v0.2.0"; git describe output
// "0.2.0-6-g21dba02" (6 commits after v0.2.0) → "v0.2.0+6", keeping a "-dirty" suffix;
// "0.0.0-dev.<sha>" (no release yet) → "dev". Anything else is shown as is.
function versionLabel(version) {
  const m = /^(\d+\.\d+\.\d+)(?:-(\d+)-g[0-9a-f]+)?(-dirty)?$/.exec(version);
  if (m) return `v${m[1]}${m[2] ? `+${m[2]}` : ""}${m[3] || ""}`;
  if (version.startsWith("0.0.0-dev")) return "dev";
  return version;
}

// renderVersion shows "<version> · <short commit>", each with a button copying the full value.
function renderVersion(v) {
  const el = $("#version");
  el.replaceChildren(
    copyable(v.version, "version", "mono muted", versionLabel(v.version)),
    h("span", { class: "muted", "aria-hidden": "true" }, "·"),
    copyable(v.commit, "commit", "mono muted", v.commit.slice(0, 7)),
  );
  el.title = `version ${v.version}, commit ${v.commit}, built ${v.buildDate}`;
}

// ---------- formatting ----------

// breakable returns text as nodes with line-break opportunities (<wbr>) after "/" and "." and
// between CamelCase words, so long identifiers like "KubeletHasSufficientMemory" or
// "doks.kubernetes.io/" wrap at word boundaries instead of overflowing.
function breakable(text) {
  const nodes = [];
  let start = 0;
  for (let i = 1; i < text.length; i++) {
    const prev = text[i - 1];
    if (prev === "/" || prev === "." || (/[a-z0-9]/.test(prev) && /[A-Z]/.test(text[i]))) {
      nodes.push(text.slice(start, i), document.createElement("wbr"));
      start = i;
    }
  }
  nodes.push(text.slice(start));
  return nodes;
}

function fmtCPU(milli) {
  return milli >= 1000 ? `${(milli / 1000).toFixed(milli % 1000 ? 1 : 0)} cores` : `${milli}m`;
}
function fmtBytes(b) {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  while (b >= 1024 && i < units.length - 1) { b /= 1024; i++; }
  return `${b.toFixed(b >= 10 || i === 0 ? 0 : 1)} ${units[i]}`;
}
function fmtAge(ts) {
  if (!ts || ts.startsWith("0001")) return "–";
  const s = Math.max(0, (Date.now() - new Date(ts).getTime()) / 1000);
  if (s < 60) return `${Math.floor(s)}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m`;
  if (s < 86400) return `${Math.floor(s / 3600)}h`;
  return `${Math.floor(s / 86400)}d`;
}
// age renders a relative time; the ticker below keeps every one on the page current.
function age(ts) {
  return h("span", { "data-ts": ts || "" }, fmtAge(ts));
}
setInterval(() => {
  for (const el of document.querySelectorAll("[data-ts]")) el.textContent = fmtAge(el.dataset.ts);
}, 5000);

function pct(a, b) { return b > 0 ? Math.round((a / b) * 100) : 0; }

function meter(used, total, fmt, title) {
  const p = pct(used, total);
  return h("div", { class: "meter", title },
    h("div", { class: "bar" }, h("div", { class: `fill${p >= 100 ? " full" : p >= 80 ? " hi" : ""}`, style: `width:${Math.min(p, 100)}%` })),
    h("div", { class: "txt" }, `${fmt(used)} / ${fmt(total)} (${p}%)`));
}

// conditionHealth interprets a node or deployment condition's status. Whether True is good or bad depends
// on the condition, so it is inferred from the type name (ignoring a "domain/" prefix, as in
// "doks.kubernetes.io/CiliumAgentReady"): readiness-style names are healthy when True,
// pressure, failure and problem-detector names (kubelet, node-problem-detector) are unhealthy
// when True.
// For other names the raw status is shown without a health judgement.
const POSITIVE_CONDITION = /(Ready|Available|Healthy|Progressing)$/;
const NEGATIVE_CONDITION = /(Pressure|Unavailable|Problem|Failure$|Deadlock|ReadonlyFilesystem|^Frequent.*Restart|^Corrupt)/;
function conditionHealth(c) {
  if (c.type === "Progressing" && c.reason === "DeploymentPaused") return { cls: "s-warn", text: "Paused" };
  if (c.status !== "True" && c.status !== "False") return { cls: "s-warn", text: "Unknown" };
  const isTrue = c.status === "True";
  const name = c.type.slice(c.type.lastIndexOf("/") + 1);
  if (name === "Ready") return isTrue ? { cls: "s-ok", text: "Ready" } : { cls: "s-bad", text: "Not ready" };
  if (name.endsWith("Pressure")) {
    return isTrue ? { cls: "s-bad", text: "Under pressure" } : { cls: "s-ok", text: "No pressure" };
  }
  if (name === "NetworkUnavailable") {
    return isTrue ? { cls: "s-bad", text: "Network unavailable" } : { cls: "s-ok", text: "Network available" };
  }
  if (NEGATIVE_CONDITION.test(name)) return isTrue ? { cls: "s-bad", text: "Problem" } : { cls: "s-ok", text: "OK" };
  if (POSITIVE_CONDITION.test(name)) return isTrue ? { cls: "s-ok", text: "OK" } : { cls: "s-bad", text: "Problem" };
  return { cls: "s-info", text: c.status };
}

function nodeBadge(n) {
  const cls = n.status === "Ready" ? "s-ok" : n.status === "NotReady" ? "s-bad" : "s-warn";
  return h("span", {}, h("span", { class: `badge ${cls}` }, n.status),
    n.unschedulable ? h("span", { class: "badge s-warn", style: "margin-left:4px" }, "Cordoned") : null);
}
function phaseBadge(p) {
  const cls = { Running: "s-ok", Pending: "s-warn", Succeeded: "s-info", Failed: "s-bad" }[p.phase] || "s-warn";
  return h("span", { class: `badge ${cls}` }, p.deleting ? "Terminating" : p.phase);
}
// Deployment statuses in display order, as defined by DeploymentStatus in internal/cluster.
const DEPLOYMENT_STATUSES = {
  Available: { cls: "s-ok", text: "Available" },
  Progressing: { cls: "s-warn", text: "Progressing" },
  Degraded: { cls: "s-bad", text: "Degraded" },
  Stalled: { cls: "s-bad", text: "Stalled" },
  Paused: { cls: "s-warn", text: "Paused" },
  ScaledToZero: { cls: "s-info", text: "Scaled to zero" },
};
function deploymentBadge(d) {
  const { cls, text } = DEPLOYMENT_STATUSES[d.status] || { cls: "s-warn", text: d.status };
  return h("span", {}, h("span", { class: `badge ${cls}` }, text),
    d.deleting ? h("span", { class: "badge s-warn", style: "margin-left:4px" }, "Terminating") : null);
}
const deploymentKey = (d) => `${d.namespace}/${d.name}`;

// imageLabel shortens an image reference to its last path segment and, if it has a digest, the
// digest's first 12 characters: "ghcr.io/org/app:1.2" → "app:1.2".
function imageLabel(image) {
  return image.slice(image.lastIndexOf("/") + 1).replace(/(@[^:]+:.{12}).+$/, "$1…");
}
function reasonClass(p) {
  return p.phase === "Failed" || /BackOff|Err|OOM/.test(p.reason || "") ? "s-bad" : "s-warn";
}
function phaseBar(phases, total) {
  return [
    h("div", { class: "phasebar" }, PHASES.filter((p) => phases[p]).map((p) =>
      h("span", { class: `ph-${p}`, style: `width:${(phases[p] / total) * 100}%`, title: `${p}: ${phases[p]}` }))),
    h("div", { class: "legend" }, PHASES.map((p) => h("span", {}, h("i", { class: `ph-${p}` }), `${p} ${phases[p] || 0}`))),
  ];
}

// ---------- API ----------

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// Delays between retries when the server can't be reached (e.g. while it is being replaced).
const RETRY_DELAYS_MS = [500, 1000, 2000, 4000];

// api fetches JSON, retrying network failures and 502/503/504 with backoff. Errors carry the
// HTTP status (0 when the server was unreachable) in err.status.
async function api(path) {
  for (let attempt = 0; ; attempt++) {
    let res;
    try {
      res = await fetch(path, { headers: { Accept: "application/json" } });
    } catch {
      if (attempt < RETRY_DELAYS_MS.length) {
        await sleep(RETRY_DELAYS_MS[attempt]);
        continue;
      }
      throw Object.assign(new Error("Can't reach ClusterView. Retrying in the background…"), { status: 0 });
    }
    if ([502, 503, 504].includes(res.status) && attempt < RETRY_DELAYS_MS.length) {
      await sleep(RETRY_DELAYS_MS[attempt]);
      continue;
    }
    const body = await res.json().catch(() => ({}));
    if (!res.ok) throw Object.assign(new Error(body.error || `${res.status} ${res.statusText}`), { status: res.status });
    return body;
  }
}
const viewQS = () => (state.view ? `?view=${encodeURIComponent(state.view)}` : "");

function showError(err) {
  const el = $("#error");
  if (!err) { el.hidden = true; return; }
  el.hidden = false;
  el.className = err.status === 0 ? "banner notice" : "banner error";
  el.textContent = err.status === 0 ? err.message : `Error: ${err.message || err}`;
}

// ---------- URL state ----------

function readHash() {
  const p = new URLSearchParams(location.hash.slice(1));
  state.view = p.get("view") || "";
  state.tab = p.get("tab") === "deployments" ? "deployments" : "nodes";
  state.node = p.get("node") || "";
  const deployment = p.get("deployment") || "";
  state.deployment = /^[^/]+\/[^/]+$/.test(deployment) ? deployment : "";
}
function writeHash() {
  const p = new URLSearchParams();
  if (state.view) p.set("view", state.view);
  if (state.tab !== "nodes") p.set("tab", state.tab);
  if (state.node) p.set("node", state.node);
  if (state.deployment) p.set("deployment", state.deployment);
  const next = p.toString();
  if (location.hash.slice(1) !== next) history.replaceState(null, "", next ? `#${next}` : location.pathname);
}

// ---------- rendering ----------

function renderViews() {
  const sel = $("#view");
  sel.replaceChildren(h("option", { value: "" }, "Entire cluster"),
    ...state.views.map((v) => h("option", { value: v.name }, v.name)));
  sel.value = state.view;
  const v = state.views.find((x) => x.name === state.view);
  const desc = [];
  if (v) {
    desc.push(v.spec.namespaces?.length ? `namespaces: ${v.spec.namespaces.join(", ")}` : "all namespaces");
    if (v.spec.nodeSelector) desc.push("node selector applied");
    if (v.spec.deploymentSelector) desc.push("deployment selector applied");
    const ready = v.status.conditions?.find((c) => c.type === "Ready");
    if (ready && ready.status !== "True") desc.push(`⚠ ${ready.reason}: ${ready.message}`);
  }
  $("#view-desc").textContent = desc.join(" · ");
}

function deploymentsTile({ total, statuses }) {
  const unhealthy = statuses.Degraded + statuses.Stalled;
  // Statuses other than Available that occur.
  const others = Object.keys(DEPLOYMENT_STATUSES).filter((s) => s !== "Available" && statuses[s]);
  const describe = (names) => names.map((s) => `${statuses[s]} ${DEPLOYMENT_STATUSES[s].text.toLowerCase()}`).join(", ");
  const bad = others.filter((s) => DEPLOYMENT_STATUSES[s].cls === "s-bad");
  const rest = others.filter((s) => !bad.includes(s));
  return h("div", { class: "tile" },
    h("div", { class: "label" }, "Deployments available"),
    h("div", { class: "value" }, `${statuses.Available} / ${total}`),
    unhealthy ? h("div", { class: "sub s-bad" }, `${unhealthy} unhealthy (${describe(bad)})`) : null,
    rest.length ? h("div", { class: "sub" }, describe(rest)) : null,
    others.length ? null : h("div", { class: "sub" }, total ? "all deployments available" : "no deployments"));
}

function renderSummary() {
  const s = state.snapshot.summary;
  const tiles = [
    h("div", { class: "tile" },
      h("div", { class: "label" }, "Nodes ready"),
      h("div", { class: "value" }, `${s.readyNodes} / ${s.nodes}`),
      h("div", { class: `sub ${s.notReadyNodes ? "s-bad" : ""}` }, s.notReadyNodes ? `${s.notReadyNodes} not ready` : "all nodes ready")),
    h("div", { class: "tile" },
      h("div", { class: "label" }, "Pods"),
      h("div", { class: "value" }, s.pods),
      s.pods ? phaseBar(s.podPhases, s.pods) : h("div", { class: "sub" }, "no pods"),
      s.unscheduledPods ? h("div", { class: "sub s-warn" }, `${s.unscheduledPods} unscheduled`) : null),
    deploymentsTile(s.deployments),
    h("div", { class: "tile" },
      h("div", { class: "label" }, "CPU requested"),
      h("div", { class: "value" }, `${pct(s.requested.cpuMilli, s.allocatable.cpuMilli)}%`),
      h("div", { class: "sub" }, `${fmtCPU(s.requested.cpuMilli)} of ${fmtCPU(s.allocatable.cpuMilli)} allocatable (${fmtCPU(s.capacity.cpuMilli)} capacity)`)),
    h("div", { class: "tile" },
      h("div", { class: "label" }, "Memory requested"),
      h("div", { class: "value" }, `${pct(s.requested.memoryBytes, s.allocatable.memoryBytes)}%`),
      h("div", { class: "sub" }, `${fmtBytes(s.requested.memoryBytes)} of ${fmtBytes(s.allocatable.memoryBytes)} allocatable (${fmtBytes(s.capacity.memoryBytes)} capacity)`)),
  ];
  $("#summary").replaceChildren(...tiles);
}

function renderNodes() {
  const tbody = $("#nodes tbody");
  const nodes = state.snapshot.nodes;
  if (!nodes.length) {
    tbody.replaceChildren(h("tr", {}, h("td", { colspan: 8, class: "empty" }, "No nodes match this view.")));
    return;
  }
  replaceKeepingFocus(tbody, ...nodes.map((n) =>
    h("tr", { class: n.name === state.node ? "selected" : "", ...rowAction(n.name, () => select(n.name)) },
      h("td", {}, nodeBadge(n)),
      h("td", {}, copyable(n.name, "node name")),
      h("td", {}, n.roles.length ? n.roles.map((r) => h("span", { class: "chip" }, r)) : h("span", { class: "muted" }, "–")),
      h("td", {}, meter(n.requested.cpuMilli, n.allocatable.cpuMilli, fmtCPU, `capacity ${fmtCPU(n.capacity.cpuMilli)}, allocatable ${fmtCPU(n.allocatable.cpuMilli)}`)),
      h("td", {}, meter(n.requested.memoryBytes, n.allocatable.memoryBytes, fmtBytes, `capacity ${fmtBytes(n.capacity.memoryBytes)}, allocatable ${fmtBytes(n.allocatable.memoryBytes)}`)),
      h("td", { title: PHASES.map((p) => `${p}: ${n.podPhases[p] || 0}`).join("\n") },
        `${n.podCount}`, n.allocatable.pods ? h("span", { class: "muted" }, ` / ${n.allocatable.pods}`) : null),
      h("td", { class: "mono" }, n.kubeletVersion || "–"),
      h("td", {}, age(n.createdAt)))));
}

function renderDeployments() {
  const tbody = $("#deployments tbody");
  const message = (text) => tbody.replaceChildren(h("tr", {}, h("td", { colspan: 7, class: "empty" }, text)));
  if (!state.deployments) return message("Loading…");
  if (!state.deployments.length) return message(state.view ? "No deployments match this view." : "No deployments in this cluster.");
  replaceKeepingFocus(tbody, ...state.deployments.map((d) => {
    const key = deploymentKey(d);
    return h("tr", { class: key === state.deployment ? "selected" : "", ...rowAction(key, () => select(key)) },
      h("td", {}, deploymentBadge(d)),
      h("td", {}, copyable(d.namespace, "namespace")),
      h("td", {}, copyable(d.name, "deployment name")),
      h("td", {}, h("span", { class: d.availableReplicas < d.replicas ? "s-warn" : "" }, d.availableReplicas), h("span", { class: "muted" }, ` / ${d.replicas}`)),
      h("td", {}, d.updatedReplicas),
      h("td", { class: "mono" }, d.images.map((image) => h("div", { title: image }, imageLabel(image)))),
      h("td", {}, age(d.createdAt)));
  }));
}

// renderTable redraws the active tab's table if its rows or selection changed since the last call.
let renderedTableKey = "";
function renderTable() {
  if (!state.snapshot) return;
  const rows = state.tab === "deployments" ? state.deployments : state.snapshot.nodes;
  const key = JSON.stringify([state.tab, state.view, rows, selection()]);
  if (key === renderedTableKey) return;
  renderedTableKey = key;
  if (state.tab === "deployments") renderDeployments();
  else renderNodes();
}

function eventsTable(events, limit = 10) {
  if (!events.length) return h("div", { class: "empty" }, "No recent events.");
  if (events.length > limit) {
    const box = h("div", {});
    box.append(eventsTable(events.slice(0, limit), limit),
      h("button", { type: "button", onclick: () => box.replaceChildren(eventsTable(events, Infinity)) }, `Show all ${events.length} events`));
    return box;
  }
  return h("div", { class: "table-wrap" }, h("table", { class: "table" },
    h("thead", {}, h("tr", {}, h("th", {}, "Type"), h("th", {}, "Reason"), h("th", {}, "Message"), h("th", {}, "Count"), h("th", {}, "Last seen"))),
    h("tbody", {}, events.map((e) => h("tr", {},
      h("td", {}, h("span", { class: `badge ${e.type === "Warning" ? "s-warn" : "s-info"}` }, e.type || "–")),
      h("td", {}, e.reason),
      h("td", { class: "wrap" }, e.message),
      h("td", {}, e.count),
      h("td", { title: e.lastSeen }, age(e.lastSeen)))))));
}

// podsSection lists a detail's pods with a filter box. Deployment pods share a namespace, so
// they show their node instead.
function podsSection(pods) {
  const onNode = state.tab === "nodes";
  const q = state.podFilter.toLowerCase();
  const rows = pods.filter((p) => !q || `${p.namespace}/${p.name}`.toLowerCase().includes(q)).map((p) =>
    h("tr", rowAction(`${p.namespace}/${p.name}`, () => openPod(p)),
      onNode ? h("td", {}, copyable(p.namespace, "namespace")) : null,
      h("td", {}, copyable(p.name, "pod name")),
      h("td", {}, phaseBadge(p)),
      h("td", {}, p.ready),
      h("td", { class: p.restarts > 0 ? "s-warn" : "" }, p.restarts),
      h("td", { class: reasonClass(p) }, p.reason || ""),
      onNode ? null : h("td", {}, p.nodeName ? copyable(p.nodeName, "node name") : h("span", { class: "muted" }, "unscheduled")),
      h("td", {}, age(p.createdAt))));
  const headers = [onNode && "Namespace", "Name", "Phase", "Ready", "Restarts", "Reason", !onNode && "Node", "Age"].filter(Boolean);
  return [
    h("h3", {}, `Pods (${pods.length})`),
    h("div", { class: "toolbar" },
      h("input", {
        type: "search", placeholder: "Filter pods…", value: state.podFilter, "aria-label": "Filter pods", id: "pod-filter",
        oninput: (e) => { state.podFilter = e.target.value; renderDetail(); },
      })),
    h("div", { class: "table-wrap" },
      h("table", { class: "table clickable" },
        h("thead", {}, h("tr", {}, headers.map((t) => h("th", {}, t)))),
        h("tbody", {}, rows.length ? rows : h("tr", {}, h("td", { colspan: headers.length, class: "empty" }, pods.length ? "No pods match the filter." : "No pods."))))),
  ];
}

function conditionsSection(conditions) {
  return [
    h("h3", {}, "Conditions"),
    h("div", { class: "table-wrap" }, h("table", { class: "table" },
      h("thead", {}, h("tr", {}, h("th", {}, "Type"), h("th", {}, "Status"), h("th", {}, "Health"), h("th", {}, "Reason"), h("th", {}, "Since"))),
      h("tbody", {}, conditions.length ? conditions.map((c) => {
        const health = conditionHealth(c);
        const slash = c.type.lastIndexOf("/");
        return h("tr", { title: c.message },
          h("td", { class: "wrap" },
            slash >= 0 ? h("div", { class: "muted small" }, breakable(c.type.slice(0, slash + 1))) : null,
            breakable(c.type.slice(slash + 1))),
          h("td", { class: "mono" }, c.status),
          h("td", {}, h("span", { class: `badge ${health.cls}` }, health.text)),
          h("td", { class: "wrap" }, breakable(c.reason || ""),
            health.cls === "s-bad" && c.message ? h("div", { class: "muted small" }, c.message) : null),
          h("td", {}, age(c.lastTransitionTime)));
      }) : h("tr", {}, h("td", { colspan: 5, class: "empty" }, "No conditions reported."))))),
  ];
}

function nodeFacts(d) {
  return [
    h("h3", {}, "Node"),
    h("dl", { class: "kv" },
      h("dt", {}, "Internal IP"), h("dd", {}, copyable(d.internalIP, "internal IP")),
      h("dt", {}, "Kubelet"), h("dd", { class: "mono" }, d.kubeletVersion || "–"),
      h("dt", {}, "OS image"), h("dd", {}, d.osImage || "–"),
      h("dt", {}, "Architecture"), h("dd", {}, d.architecture || "–"),
      h("dt", {}, "Roles"), h("dd", {}, d.roles.join(", ") || "–"),
      h("dt", {}, "Taints"), h("dd", { class: "mono" }, d.taints?.join(", ") || "none"),
      h("dt", {}, "Age"), h("dd", {}, age(d.createdAt))),
    h("h3", {}, "Resources"),
    h("div", { class: "table-wrap" }, h("table", { class: "table" },
      h("thead", {}, h("tr", {}, h("th", {}), h("th", {}, "Capacity"), h("th", {}, "Allocatable"), h("th", {}, "Requested"))),
      h("tbody", {},
        h("tr", {}, h("td", {}, "CPU"), h("td", {}, fmtCPU(d.capacity.cpuMilli)), h("td", {}, fmtCPU(d.allocatable.cpuMilli)),
          h("td", {}, meter(d.requested.cpuMilli, d.allocatable.cpuMilli, fmtCPU))),
        h("tr", {}, h("td", {}, "Memory"), h("td", {}, fmtBytes(d.capacity.memoryBytes)), h("td", {}, fmtBytes(d.allocatable.memoryBytes)),
          h("td", {}, meter(d.requested.memoryBytes, d.allocatable.memoryBytes, fmtBytes))),
        h("tr", {}, h("td", {}, "Pods"), h("td", {}, d.capacity.pods || "–"), h("td", {}, d.allocatable.pods || "–"),
          h("td", {}, d.allocatable.pods ? meter(d.podCount, d.allocatable.pods, String) : d.podCount))))),
  ];
}

function deploymentFacts(d) {
  const count = (n) => h("dd", { class: n < d.replicas ? "s-warn" : "" }, n);
  return [
    h("h3", {}, "Replicas"),
    h("dl", { class: "kv" },
      h("dt", {}, "Wanted"), h("dd", {}, d.replicas),
      h("dt", {}, "Updated"), count(d.updatedReplicas),
      h("dt", {}, "Ready"), count(d.readyReplicas),
      h("dt", {}, "Available"), count(d.availableReplicas)),
    h("h3", {}, "Deployment"),
    h("dl", { class: "kv" },
      h("dt", {}, "Strategy"), h("dd", {}, d.strategy || "–"),
      h("dt", {}, "Images"), h("dd", {}, d.images.length ? d.images.map((image) => h("div", {}, copyable(image, "image"))) : "–"),
      h("dt", {}, "Age"), h("dd", {}, age(d.createdAt))),
  ];
}

// renderDetail draws state.detail, which always belongs to the active tab, or hides the panel.
function renderDetail() {
  const sec = $("#detail");
  if (!state.detail) { sec.hidden = true; sec.replaceChildren(); return; }
  sec.hidden = false;
  const { item: d, events } = state.detail;
  const isNode = state.tab === "nodes";

  replaceKeepingFocus(sec,
    h("div", { class: "card-head" },
      isNode
        ? h("h2", {}, copyable(d.name, "node name"))
        : h("h2", {}, copyable(d.namespace, "namespace", "mono muted"), h("span", { class: "muted" }, " / "), copyable(d.name, "deployment name")),
      isNode ? nodeBadge(d) : deploymentBadge(d),
      h("span", { class: "spacer" }),
      h("button", { type: "button", id: "detail-close", onclick: closeDetail }, "Close")),
    h("div", { class: "grid-2" },
      h("div", {}, isNode ? nodeFacts(d) : deploymentFacts(d)),
      h("div", {}, conditionsSection(d.conditions))),
    ...podsSection(d.pods),
    h("h3", {}, isNode ? "Node events" : "Deployment events"),
    eventsTable(events));
}

// ---------- pod dialog: details, events, logs ----------

let logAbort = null;
let reloadLogs = null; // reloads the open pod dialog's logs; null when the dialog is closed

// podView describes the open pod dialog: its pod and how to refresh it. Null when closed.
let podView = null;
const POD_EVENTS_REFRESH_MS = 15000;

function openPod(p) {
  state.pod = p;
  const dlg = $("#pod-dialog");

  const containerSel = h("select", { "aria-label": "Container" }, p.containers.map((c) => h("option", { value: c.name }, c.name)));
  const tailSel = h("select", { "aria-label": "Lines" }, [100, 500, 2000].map((n) => h("option", { value: n, selected: n === 500 }, `last ${n} lines`)));
  const follow = h("input", { type: "checkbox", id: "log-follow" });
  const previous = h("input", { type: "checkbox", id: "log-prev" });
  const out = h("pre", { class: "logs", "aria-live": "polite" }, "");
  const notice = h("div", { class: "banner notice", hidden: true });
  const summaryBox = h("div", {});
  const eventsBox = h("div", {}, h("div", { class: "muted" }, "Loading…"));

  const load = () => loadLogs(p, containerSel.value, tailSel.value, follow.checked, previous.checked, out);
  reloadLogs = () => { if (follow.checked) load(); };
  [containerSel, tailSel, follow, previous].forEach((el) => el.addEventListener("change", load));

  let shown = "";
  // update shows pod's current state or, if pod is undefined, why its last known state is kept.
  const update = (pod, gone = "This pod no longer exists (it was deleted or replaced). Its last known state is shown.") => {
    notice.hidden = Boolean(pod);
    if (!pod) { notice.textContent = gone; return; }
    const key = JSON.stringify(pod);
    if (key === shown) return;
    shown = key;
    state.pod = pod;
    $("#pod-title").replaceChildren(copyable(pod.namespace, "namespace", "mono muted"), h("span", { class: "muted" }, " / "), copyable(pod.name, "pod name"), " ", phaseBadge(pod));
    summaryBox.replaceChildren(
      h("div", { class: "grid-2" },
        h("dl", { class: "kv" },
          h("dt", {}, "Node"), h("dd", {}, pod.nodeName ? copyable(pod.nodeName, "node name") : "unscheduled"),
          h("dt", {}, "Pod IP"), h("dd", {}, copyable(pod.podIP, "pod IP")),
          h("dt", {}, "Ready"), h("dd", {}, pod.ready),
          h("dt", {}, "Restarts"), h("dd", {}, pod.restarts),
          h("dt", {}, "Age"), h("dd", {}, age(pod.createdAt))),
        h("div", {})),
      h("h3", {}, "Containers"),
      h("div", { class: "table-wrap" }, h("table", { class: "table" },
        h("thead", {}, h("tr", {}, ["Name", "Image", "State", "Ready", "Restarts", "Reason"].map((t) => h("th", {}, t)))),
        h("tbody", {}, pod.containers.map((c) => h("tr", {},
          h("td", {}, copyable(c.name, "container name")), h("td", { class: "wrap" }, copyable(c.image, "image")), h("td", {}, c.state),
          h("td", {}, c.ready ? "yes" : "no"), h("td", {}, c.restarts), h("td", { class: "s-bad" }, c.reason || "")))))));
  };

  let eventsAt = 0;
  let eventsShown = "";
  const refreshEvents = (force) => {
    if (!force && Date.now() - eventsAt < POD_EVENTS_REFRESH_MS) return;
    eventsAt = Date.now();
    api(`/api/namespaces/${encodeURIComponent(p.namespace)}/pods/${encodeURIComponent(p.name)}/events`)
      .then((evs) => {
        const key = JSON.stringify(evs);
        if (key === eventsShown) return;
        eventsShown = key;
        eventsBox.replaceChildren(eventsTable(evs));
      })
      .catch((err) => { if (!eventsShown) eventsBox.replaceChildren(h("div", { class: "s-bad" }, err.message)); });
  };

  podView = { namespace: p.namespace, name: p.name, update, refreshEvents };
  update(p);

  $("#pod-body").replaceChildren(
    notice,
    summaryBox,
    h("h3", {}, "Events"),
    eventsBox,
    h("h3", {}, "Logs"),
    h("div", { class: "toolbar" },
      containerSel, tailSel,
      h("label", {}, follow, " follow"),
      h("label", {}, previous, " previous container"),
      h("button", { type: "button", onclick: load }, "Reload")),
    out);

  dlg.showModal();
  load();
  refreshEvents(true);
}

// updateOpenPod brings the open pod dialog up to date with the latest detail, which must be of
// the node or deployment the dialog was opened from (navigating elsewhere closes the dialog).
function updateOpenPod() {
  if (!podView) return;
  const pod = state.detail.item.pods.find((x) => x.namespace === podView.namespace && x.name === podView.name);
  podView.update(pod);
  podView.refreshEvents(false);
}

async function loadLogs(p, container, tail, follow, previous, out) {
  if (logAbort) logAbort.abort();
  logAbort = new AbortController();
  out.textContent = "Loading…";
  const qs = new URLSearchParams({ container, tailLines: tail, follow, previous });
  try {
    const res = await fetch(`/api/namespaces/${encodeURIComponent(p.namespace)}/pods/${encodeURIComponent(p.name)}/logs?${qs}`, { signal: logAbort.signal });
    if (!res.ok) {
      const body = await res.json().catch(() => ({}));
      throw new Error(body.error || res.statusText);
    }
    out.textContent = "";
    // Stream the body so `follow` shows lines as they arrive.
    const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      const atBottom = out.scrollTop + out.clientHeight >= out.scrollHeight - 8;
      out.append(value);
      if (atBottom) out.scrollTop = out.scrollHeight;
    }
    if (!out.textContent) out.textContent = "(no log output)";
  } catch (err) {
    if (err.name === "AbortError") return;
    if (follow && out.textContent) {
      out.append(`\n— connection lost; following resumes when ClusterView is reachable again —\n`);
    } else {
      out.textContent = `Could not load logs: ${err.message}`;
    }
  }
}

$("#pod-close").addEventListener("click", () => $("#pod-dialog").close());
$("#pod-dialog").addEventListener("close", () => {
  if (logAbort) logAbort.abort();
  reloadLogs = null;
  // The browser restores focus to the row that opened the dialog, unless it was redrawn since:
  // then the focus is nowhere or still in the closed dialog.
  const active = document.activeElement;
  if (podView && (!active || active === document.body || $("#pod-dialog").contains(active))) {
    focusRow($("#detail"), `${podView.namespace}/${podView.name}`);
  }
  podView = null;
  state.pod = null;
});

// ---------- data loading ----------

// selection is the active tab's selected node name or deployment "<namespace>/<name>", or "".
const selection = () => (state.tab === "deployments" ? state.deployment : state.node);
const detailKey = () => `${state.tab}/${selection()}`;

function setSelection(key) {
  if (state.tab === "deployments") state.deployment = key;
  else state.node = key;
  state.podFilter = "";
  writeHash();
}

// refresh loads what the active tab shows and redraws what changed. Responses are dropped if the
// view or tab changed meanwhile, or if a refresh started later has already been shown.
let refreshSeq = 0;
let shownRefresh = 0;
async function refresh() {
  const { view, tab } = state;
  const seq = ++refreshSeq;
  const stale = () => seq < shownRefresh || view !== state.view || tab !== state.tab;
  try {
    const [views, snapshot, deployments] = await Promise.all([
      api("/api/views"),
      api(`/api/cluster${viewQS()}`),
      tab === "deployments" ? api(`/api/deployments${viewQS()}`) : null,
    ]);
    if (stale()) return;
    shownRefresh = seq;
    state.views = views;
    state.snapshot = snapshot;
    state.deployments = deployments;
    renderViews();
    renderSummary();
    renderTable();
    if (selection()) await loadDetail(false);
    else showError(null);
  } catch (err) {
    if (!stale()) showError(err);
  }
}

const detailPath = () => (state.tab === "deployments"
  ? `/api/namespaces/${state.deployment.split("/").map(encodeURIComponent).join("/deployments/")}`
  : `/api/nodes/${encodeURIComponent(state.node)}`);

// loadDetail loads the active tab's selection and shows the outcome, including in the error
// banner. The item and its events load together; events are cached per item so a live refresh
// (which re-fetches only the item) never blanks them. Responses are dropped if the view, tab or
// selection changed meanwhile, or if a load started later has already been shown.
let detailSeq = 0;
let shownDetail = 0;
let renderedDetailKey = "";
const DETAIL_EVENTS_REFRESH_MS = 15000;
async function loadDetail(withEvents) {
  if (!selection()) { clearDetail(); return; }
  const { view } = state;
  const key = detailKey();
  const seq = ++detailSeq;
  const stale = () => seq < shownDetail || view !== state.view || key !== detailKey();
  try {
    const cached = state.detail?.key === key ? state.detail : null;
    const reuse = !withEvents && cached && Date.now() - cached.eventsAt < DETAIL_EVENTS_REFRESH_MS;
    const [item, events] = await Promise.all([
      api(`${detailPath()}${viewQS()}`),
      reuse ? cached.events : api(`${detailPath()}/events`).catch(() => cached?.events || []),
    ]);
    if (stale()) return;
    shownDetail = seq;
    state.detail = { key, item, events, eventsAt: reuse ? cached.eventsAt : Date.now() };
    // Redraw only when something changed, so periodic refreshes keep selections, focus and
    // copy-button feedback intact.
    const rendered = JSON.stringify([key, item, events]);
    if (rendered !== renderedDetailKey) {
      renderedDetailKey = rendered;
      renderDetail();
    }
    updateOpenPod();
    showError(null);
  } catch (err) {
    if (stale()) return;
    showError(err);
    if (err.status !== 404) {
      // Keep the selection: the server may be restarting. Don't keep showing another item.
      if (state.detail?.key !== key) clearDetail();
      return;
    }
    // The item was deleted or is outside the selected view.
    const kind = state.tab === "deployments" ? "deployment" : "node";
    setSelection("");
    clearDetail();
    renderTable();
    podView?.update(undefined, `This pod is no longer updated: its ${kind} was deleted or left the selected view. Its last known state is shown.`);
  }
}

function clearDetail() {
  state.detail = null;
  renderedDetailKey = "";
  renderDetail();
}

// select shows the detail of a row of the active tab's table, or closes it if already selected.
function select(key) {
  setSelection(selection() === key ? "" : key);
  renderTable();
  const selected = detailKey();
  loadDetail(true).then(() => {
    if (selection() && state.detail?.key === selected) $("#detail").scrollIntoView({ behavior: "smooth", block: "start" });
  });
}

function closeDetail() {
  const key = selection();
  select(key);
  focusRow($(`#${state.tab}`), key);
}

$("#view").addEventListener("change", (e) => {
  state.view = e.target.value;
  writeHash();
  refresh();
});

// ---------- tabs ----------

const TABS = ["nodes", "deployments"];

function renderTabs() {
  for (const t of TABS) {
    const active = t === state.tab;
    const btn = $(`#tab-${t}`);
    btn.setAttribute("aria-selected", String(active));
    btn.tabIndex = active ? 0 : -1;
    $(`#panel-${t}`).hidden = !active;
  }
}

// showTab draws the active tab after state.tab or the selections changed, dropping what was
// loaded for the previous ones, and loads its data.
function showTab() {
  state.deployments = null;
  state.podFilter = "";
  clearDetail();
  renderTabs();
  renderTable();
  refresh();
}

function switchTab(tab) {
  if (tab === state.tab) return;
  state.tab = tab;
  writeHash();
  showTab();
}

for (const t of TABS) {
  $(`#tab-${t}`).addEventListener("click", () => switchTab(t));
  $(`#tab-${t}`).addEventListener("keydown", (e) => {
    const i = TABS.indexOf(t);
    const next = {
      ArrowLeft: TABS[(i + TABS.length - 1) % TABS.length], ArrowRight: TABS[(i + 1) % TABS.length],
      Home: TABS[0], End: TABS[TABS.length - 1],
    }[e.key];
    if (!next) return;
    e.preventDefault();
    switchTab(next);
    $(`#tab-${next}`).focus();
  });
}

// ---------- live updates (SSE) with polling fallback ----------

// Identity of the server build this page was loaded from; set by checkBuild.
let loadedBuild = null;
const buildId = (v) => `${v.version} ${v.commit} ${v.buildDate}`;

// checkBuild shows the server version and reloads the page when the server now runs a different
// build than the one that served this page, so the UI code matches the API.
async function checkBuild() {
  const v = await api("/api/version");
  if (loadedBuild !== null && buildId(v) !== loadedBuild) {
    showNotice(`ClusterView was updated to ${versionLabel(v.version)}. Reloading…`);
    setTimeout(() => location.reload(), 1500);
    return;
  }
  loadedBuild = buildId(v);
  renderVersion(v);
}

function showNotice(msg) {
  const el = $("#error");
  el.hidden = false;
  el.className = "banner notice";
  el.textContent = msg;
}

let connectedBefore = false;
function connectLive() {
  const live = $("#live");
  const text = $("#live-text");
  let pending = null;
  const es = new EventSource("/api/stream");
  es.addEventListener("hello", () => {
    live.className = "live on";
    text.textContent = "live";
    // A hello after the first one means the stream reconnected, possibly to a new server.
    if (connectedBefore) {
      checkBuild().catch(() => {});
      refresh();
      if (reloadLogs) reloadLogs();
    }
    connectedBefore = true;
  });
  es.addEventListener("change", () => {
    // Debounced: a burst of change events results in one refresh.
    clearTimeout(pending);
    pending = setTimeout(refresh, 150);
  });
  es.onerror = () => {
    live.className = "live off";
    text.textContent = "reconnecting…";
    // EventSource retries by itself unless the response was an error page (e.g. from a proxy
    // while the server is down); then it closes for good and is recreated here.
    if (es.readyState === EventSource.CLOSED) setTimeout(connectLive, 3000);
  };
}
// Refreshes every 15s even while the live stream is connected: change notifications only cover
// Nodes, Pods, Deployments and ClusterViews, so events would otherwise go stale on a quiet cluster.
setInterval(refresh, 15000);

window.addEventListener("hashchange", () => {
  const before = `${state.view} ${detailKey()}`;
  readHash();
  if (before === `${state.view} ${detailKey()}`) return;
  $("#pod-dialog").close(); // its pod may not be part of what is shown now
  showTab();
});

checkBuild().catch(() => {});

readHash();
showTab();
connectLive();
