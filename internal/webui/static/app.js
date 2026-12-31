"use strict";
// Everything shown here is set as text, never as HTML: logs, model names and
// host names come from programs hobkeep does not trust.
const $ = (id) => document.getElementById(id);
let token = "";

async function api(path, options = {}) {
  const r = await fetch(path, { ...options, headers: { Authorization: "Bearer " + token, "Content-Type": "application/json" } });
  const text = await r.text();
  if (!r.ok) {
    let msg = r.statusText;
    try { msg = JSON.parse(text).error || msg; } catch { /* not JSON */ }
    const e = new Error(msg);
    e.status = r.status;
    throw e;
  }
  return text;
}
const json = async (path, options) => JSON.parse(await api(path, options));
const lines = async (path) => (await api(path)).split("\n").filter(Boolean).map((l) => JSON.parse(l));

function el(tag, text, cls) {
  const e = document.createElement(tag);
  if (text !== undefined) e.textContent = text;
  if (cls) e.className = cls;
  return e;
}
function icon(name) {
  const s = svg("svg", { class: "icon", "aria-hidden": "true" });
  s.append(svg("use", { href: "#i-" + name }));
  return s;
}
function list(id, items, empty) {
  $(id).replaceChildren(...(items.length ? items : [el("li", empty)]));
}
// Each part of the page keeps its own problem, so that one part working
// does not hide what is wrong with another.
const problems = new Map();
function problem(msg, part = "") {
  if (msg) problems.set(part, msg); else problems.delete(part);
  $("problem").textContent = [...new Set(problems.values())].join("\n");
  $("problem").hidden = !problems.size;
}
const short = (s) => (s || "").replace(/^hobkeep-/, "");
const plural = (n, one, many) => n.toLocaleString() + " " + (n === 1 ? one : many);
const disk = (b) => (b >= 1e12 ? (b / 1e12).toFixed(1) + " TB" : b >= 1e10 ? Math.round(b / 1e9) + " GB" : b >= 1e9 ? (b / 1e9).toFixed(1) + " GB" : Math.round(b / 1e6) + " MB");
// options fills a menu of services and keeps the choice, even while the
// chosen service is missing from the list.
function options(sel, names) {
  const old = sel.value;
  const want = ["", ...new Set(old ? [...names, old] : names)].sort();
  if (want.join() === [...sel.options].map((o) => o.value).join()) return;
  sel.replaceChildren(...want.map((n) => { const o = el("option", n ? short(n) : "All"); o.value = n; return o; }));
  sel.value = old;
}

const about = {
  "edge": "The only way in. Checks every request",
  "dns": "Refuses internet addresses and records them",
  "llama-swap": "Loads and runs the models",
  "models": "Loads and runs the models, outside Docker",
  "open-webui": "Another chat app, with its own chats",
  "prometheus": "Collects the numbers for the load charts",
  "grafana": "Draws the load charts",
};
let paused = false, services = [], today = null, known = true;
// The model runtime on a Mac is not a container. After hobkeep down it is
// all that is left of the list, and the stack is not up.
const outside = (s) => s.service === "hobkeep-models";
const up = () => services.some((s) => !outside(s));
const fine = (s) => s.state === "running" && s.health !== "unhealthy";
async function refresh() {
  let game;
  try {
    [services, game] = await Promise.all([json("/v1/stack/status"), json("/v1/game")]);
    known = true;
  } catch (e) {
    known = false;
    headline();
    throw e;
  }
  paused = game.paused;
  $("game-state").textContent = paused ? "On" + (game.reason ? " for " + game.reason : "") : "Off";
  $("game").setAttribute("aria-checked", String(paused));
  $("tile-game").dataset.state = paused ? "warn" : "";
  $("rows").hidden = false;
  $("services-panel").hidden = !up() && !services.some(fine);
  $("more").hidden = false;
  $("services").replaceChildren(...[...services].sort((a, b) => fine(a) - fine(b) || (a.service < b.service ? -1 : 1)).map((s) => {
    const tr = el("tr"), name = el("td", short(s.service)), state = el("td");
    if (about[short(s.service)]) name.append(el("small", about[short(s.service)]));
    state.append(el("span", s.state + (s.health ? ", " + s.health : ""), "dot " + (fine(s) ? "good" : "warn")));
    tr.append(name, state);
    return tr;
  }));
  const port = services.filter((s) => s.service === "hobkeep-edge").map((s) => /127\.0\.0\.1:(\d+)->/.exec(s.ports || "")).find(Boolean);
  const grafana = services.some((s) => s.service === "hobkeep-grafana" && s.state === "running");
  $("webui-row").hidden = !port;
  $("charts").hidden = !port || !grafana;
  $("charts-hint").hidden = $("charts-copy").hidden = grafana;
  if (port) {
    $("webui").href = "http://chat.hobkeep.localhost:" + port[1] + "/";
    $("charts").href = "http://dash.hobkeep.localhost:" + port[1] + "/";
  }
  options($("service"), services.filter((s) => !outside(s)).map((s) => s.service));
  headline();
}
// headline says in a sentence how hobkeep is doing. It claims nothing that
// has not been read: no attempts are mentioned until the log has loaded.
function headline() {
  const bad = services.filter((s) => !fine(s)).map((s) => outside(s) ? "The model runtime" : short(s.service));
  const fails = doc.results.filter((x) => x.status === "fail").length;
  let say, lead = "";
  if (!known) say = "hobkeep’s state is not known.";
  else if (!up()) { say = "hobkeep is not running."; lead = "Start it with: hobkeep up"; }
  else if (paused) { say = "Paused for game mode."; lead = "AI requests are refused until you turn it off."; }
  else if (bad.length) {
    say = bad.length === 1 ? bad[0] + " needs a look." : bad.length + " services need a look.";
    lead = "Give " + (bad.length === 1 ? "it" : "them") + " a minute to come back. If that does not help, run: hobkeep up";
  } else if (fails) { say = "The security check found " + plural(fails, "problem", "problems") + "."; lead = "The Security page says what to do."; }
  else if (!today) say = "All services are running.";
  else { lead = "All services are running."; say = "All good. " + (today.n ? plural(today.n, "attempt", "attempts") + " to get out, " + (today.n === 1 ? "refused." : "all refused.") : "Nothing tried to get out."); }
  if ($("state").textContent !== say) $("state").textContent = say; // read out only when it changes
  $("lead").textContent = lead;
  const state = !known || !up() || paused || bad.length || fails ? "warn" : "good";
  $("state-icon").hidden = false;
  $("state-icon").className = state;
  $("state-icon").replaceChildren(icon(state));
}

async function loadModels() {
  const m = await json("/v1/models");
  const known = new Map((m.catalog || []).flatMap((c) => (c.files || []).map((f) => [f.name, c])));
  for (const [file, c] of known) catalogNames.set(file.replace(/\.gguf$/, ""), c.name);
  $("row-models").textContent = m.installed.length ? m.installed.length + " installed" : "None yet";
  $("row-models-names").textContent = m.installed.map((f) => modelName(f.replace(/\.gguf$/, ""))).join(", ");
  if (!live.size) drawChat();
  list("models", m.installed.map((file) => {
    const c = known.get(file), li = el("li", c ? c.name : file);
    if (c) li.append(el("small", [(c.tasks || []).join(" and "), disk(c.files.reduce((n, f) => n + f.size, 0)), file].filter(Boolean).join(" · ")));
    return li;
  }), "None yet. Choose some with: hobkeep models choose");
}
async function loadStorage() {
  const s = await json("/v1/storage"), v = s.volume || {}, total = v.total_bytes;
  $("disk-note").hidden = !s.error;
  $("disk-note").textContent = s.error || "";
  $("disk").hidden = !total;
  const over = total && (total - v.free_bytes) / total > 0.8; // storage.WarnAbove
  $("row-disk").textContent = total ? disk(v.free_bytes) + " free" : "Not known";
  $("tile-disk").dataset.state = over ? "warn" : "";
  $("row-disk-bar").hidden = !total;
  $("row-disk-note").textContent = !total ? "" : over ? "The drive is over 80% full" : "of " + disk(total);
  if (total) $("row-disk-bar").firstElementChild.style.width = 100 * (total - v.free_bytes) / total + "%";
  if (!total) return;
  const used = total - v.free_bytes, models = Math.min(s.installed_bytes, used);
  const full = Math.floor(100 * used / total);
  const parts = [["Models", models, "seg-models"], ["Other files", used - models, "seg-other"], ["Free", v.free_bytes, "seg-free"]];
  $("disk-title").textContent = "The drive with the models is " + full + "% full";
  $("disk-bar").setAttribute("aria-label", parts.map(([n, b]) => n + " " + disk(b)).join(", "));
  $("disk-bar").replaceChildren(...parts.filter(([, b]) => b > 0).map(([, b, cls]) => {
    const d = el("div", "", cls);
    d.style.flexGrow = b / total;
    return d;
  }));
  $("disk-key").replaceChildren(...parts.map(([n, b, cls]) => {
    const li = el("li");
    li.append(el("i", "", cls), n + " " + disk(b));
    return li;
  }));
}
async function loadHardware() {
  const h = await json("/v1/hardware");
  const gib = (b) => Math.round(b / 2 ** 30) + " GB";
  const gpus = (h.gpus || []).map((g) => g.model + (g.memory_bytes ? " with " + gib(g.memory_bytes) : ""));
  $("hardware").textContent = [...gpus, h.cpu && h.cpu.model, h.memory && h.memory.total_bytes && gib(h.memory.total_bytes) + " of memory"].filter(Boolean).join(", ");
}

// Attempts to reach the internet. The chart and the list always show the
// same filtered events; a selected bar narrows only the list.
const eg = { events: [], slots: [], days: 1, picked: -1, at: -1, sort: "n", down: true };
// slotsFor splits the period into hours, or into days of the local calendar.
function slotsFor(days, now) {
  const start = new Date(now), out = [];
  if (days === 1) start.setMinutes(0, 0, 0); else start.setHours(0, 0, 0, 0);
  for (let i = days === 1 ? 23 : days - 1; i >= 0; i--) {
    const from = new Date(start);
    if (days === 1) from.setTime(start.getTime() - i * 36e5); else from.setDate(start.getDate() - i);
    out.push(from);
  }
  return out;
}
const slotName = (i) => (eg.days === 1
  ? eg.slots[i].toLocaleString([], { weekday: "short", hour: "2-digit", minute: "2-digit" })
  : eg.slots[i].toLocaleDateString([], { weekday: "short", day: "numeric", month: "short" }));
async function attempts(days) {
  const slots = slotsFor(days, new Date()), events = [];
  for (const l of await lines("/v1/egress?since=" + Math.ceil((Date.now() - slots[0]) / 1000))) {
    if (l.error) throw new Error(l.error);
    if (!l.event) continue;
    const t = new Date(l.event.time);
    const slot = slots.findLastIndex((s) => s <= t);
    if (slot >= 0) events.push({ name: l.event.dest, from: l.event.client || l.event.source, n: l.event.count || 1, time: t, slot });
  }
  return { slots, events };
}
// loadToday draws the small chart on the status page: always 24 hours.
async function loadToday() {
  const { slots, events } = await attempts(1);
  const by = slots.map(() => 0);
  for (const e of events) by[e.slot] += e.n;
  today = { n: by.reduce((a, b) => a + b, 0) };
  const max = Math.max(...by);
  $("today").hidden = !max;
  $("strip").setAttribute("aria-label", "Refused attempts per hour, " + max + " at most. Show the details");
  $("strip").replaceChildren(...by.map((n) => {
    const bar = el("span", undefined, n ? "" : "none");
    if (n) bar.style.height = Math.max(6, 100 * n / max) + "%";
    return bar;
  }));
  $("strip-from").textContent = slots[0].toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  headline();
}
let egressAsk = 0;
async function loadEgress() {
  const ask = ++egressAsk, days = Number($("egress-range").value), { slots, events } = await attempts(days);
  if (ask !== egressAsk) return; // the period changed while this loaded
  // Keep a selected bar on the same time when the hours move on.
  const was = eg.days === days && eg.picked >= 0 ? eg.slots[eg.picked].getTime() : 0;
  Object.assign(eg, { events, slots, days, picked: slots.findIndex((s) => s.getTime() === was), at: -1 });
  options($("egress-from"), events.map((e) => e.from));
  drawEgress();
}
function drawEgress() {
  const from = $("egress-from").value, find = $("egress-find").value.trim().toLowerCase();
  const events = eg.events.filter((e) => (!from || e.from === from) && e.name.toLowerCase().includes(find));
  const totals = eg.slots.map(() => ({ n: 0, by: new Map() }));
  for (const e of events) {
    const t = totals[e.slot];
    t.n += e.n;
    t.by.set(e.from, (t.by.get(e.from) || 0) + e.n);
  }
  eg.totals = totals;
  const sum = totals.reduce((n, t) => n + t.n, 0);
  $("egress-sum").textContent = plural(sum, "attempt", "attempts") + (eg.days === 1 ? ", per hour" : ", per day");
  $("egress-clear").hidden = !from && !find && eg.picked < 0;
  $("egress-numbers").replaceChildren(...totals.map((t, i) => {
    const tr = el("tr");
    tr.append(el("td", slotName(i)), el("td", t.n.toLocaleString(), "num"));
    return tr;
  }));
  drawChart();

  const seen = new Map();
  for (const e of events) {
    if (eg.picked >= 0 && e.slot !== eg.picked) continue;
    const key = JSON.stringify([e.name, e.from]), s = seen.get(key);
    if (!s) seen.set(key, { ...e }); else { s.n += e.n; if (e.time > s.time) s.time = e.time; }
  }
  const cmp = (a, b) => (a < b ? -1 : a > b ? 1 : 0);
  const rows = [...seen.values()].sort((a, b) => (eg.down ? -1 : 1) * cmp(a[eg.sort], b[eg.sort]) || b.time - a.time);
  const most = 200;
  $("egress-list-title").textContent = (rows.length > most ? "First " + most + " of " : "") + plural(rows.length, "address", "addresses") + (eg.picked >= 0 ? ", " + slotName(eg.picked) : "");
  for (const th of document.querySelectorAll("#egress-table th")) {
    if (th.dataset.sort === eg.sort) th.setAttribute("aria-sort", eg.down ? "descending" : "ascending"); else th.removeAttribute("aria-sort");
  }
  $("egress").replaceChildren(...rows.slice(0, most).map((r) => {
    const tr = el("tr");
    const when = r.time.toLocaleString([], eg.days === 1 ? { hour: "2-digit", minute: "2-digit" } : { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
    tr.append(el("td", r.name), el("td", short(r.from)), el("td", r.n.toLocaleString(), "num"), el("td", when, "when"));
    return tr;
  }));
  if (!rows.length) {
    const td = el("td", eg.events.length ? "Nothing matches these filters." : "None in this period.");
    td.colSpan = 4;
    const tr = el("tr");
    tr.append(td);
    $("egress").append(tr);
  }
}
function svg(tag, attrs, text) {
  const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const k in attrs) e.setAttribute(k, attrs[k]);
  if (text !== undefined) e.textContent = text;
  return e;
}
// niceStep is the gap between grid lines: 1, 2 or 5 times a power of ten.
function niceStep(max) {
  const p = 10 ** Math.floor(Math.log10(Math.max(max / 4, 1)));
  return p * [1, 2, 5, 10].find((m) => m * p * 4 >= max);
}
function drawChart() {
  const box = $("egress-chart"), W = box.clientWidth, H = box.clientHeight;
  if (!W || !eg.totals) return;
  const max = Math.max(...eg.totals.map((t) => t.n)), step = niceStep(max), top = Math.max(step, Math.ceil(max / step) * step);
  const ticks = [];
  for (let v = 0; v <= top; v += step) ticks.push(v);
  const left = 12 + 7.5 * top.toLocaleString().length, bottom = H - 24, y = (v) => bottom - (v / top) * (bottom - 10);
  const n = eg.totals.length, band = (W - left) / n, wide = Math.min(24, Math.max(2, band - 2));
  const root = svg("svg", { "aria-hidden": "true", class: eg.picked >= 0 ? "picked" : "" });
  for (const v of ticks) {
    root.append(svg("line", { class: "grid", x1: left, x2: W, y1: y(v), y2: y(v) }),
      svg("text", { x: left - 8, y: y(v) + 4, "text-anchor": "end" }, v.toLocaleString()));
  }
  const every = Math.ceil((eg.days === 1 ? 84 : 60) / band);
  eg.totals.forEach((t, i) => {
    const g = svg("g", { class: "slot" + (i === eg.picked ? " chosen" : "") }), x = left + i * band;
    if (t.n) {
      const h = Math.max(2, bottom - y(t.n)), r = Math.min(4, wide / 2, h), a = x + (band - wide) / 2;
      g.append(svg("path", { class: "bar", d: `M${a} ${bottom}v${r - h}q0 ${-r} ${r} ${-r}h${wide - 2 * r}q${r} 0 ${r} ${r}v${h - r}z` }));
    }
    const hit = svg("rect", { class: "hit", x, y: 0, width: band, height: bottom });
    hit.onpointerenter = () => point(i);
    hit.onclick = () => pick(i);
    g.append(hit);
    root.append(g);
    if ((n - 1 - i) % every === 0) {
      const last = i === n - 1;
      root.append(svg("text", { x: last ? W : x + band / 2, y: H - 6, "text-anchor": last ? "end" : "middle" },
        eg.days === 1 ? eg.slots[i].toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) : eg.slots[i].toLocaleDateString([], { day: "numeric", month: "short" })));
    }
  });
  box.replaceChildren(root);
  box.setAttribute("aria-label", "Bar chart of refused attempts. Most at one time: " + max);
  point(eg.at);
}
// point shows the numbers of one bar, for the pointer and the arrow keys.
function point(i) {
  eg.at = i;
  const slots = $("egress-chart").querySelectorAll(".slot");
  slots.forEach((g, j) => g.classList.toggle("on", i === j));
  $("tip").hidden = i < 0;
  if (i < 0) return;
  const t = eg.totals[i], by = [...t.by].sort((a, b) => b[1] - a[1]);
  const row = (n, text) => { const d = el("div"); d.append(el("strong", n.toLocaleString()), " " + text); return d; };
  $("tip").replaceChildren(el("div", slotName(i)), row(t.n, "refused"), ...(by.length > 1 ? by.slice(0, 6).map(([s, n]) => row(n, short(s))) : by.map(([s]) => el("div", "by " + short(s)))));
  const at = slots[i].querySelector(".hit").getBoundingClientRect(), tip = $("tip").getBoundingClientRect();
  const x = at.right + 8 + tip.width > innerWidth ? at.left - tip.width - 8 : at.right + 8;
  $("tip").style.left = Math.max(8, x) + "px";
  $("tip").style.top = Math.max(8, at.top + 8) + "px";
}
function pick(i) {
  eg.picked = eg.picked === i ? -1 : i;
  drawEgress();
}

const level = { bad: 2, warn: 1, "": 0 };
let logLines = [];
// readLog makes a line easier to read. JSON becomes its message and then its
// fields. Text from elsewhere has no fixed form, so its level is a guess.
function readLog(l) {
  const at = new Date(l.time);
  const out = { service: short(l.service), at, msg: "", text: l.text, cls: "" };
  let j;
  try { j = JSON.parse(l.text); } catch { /* plain text */ }
  let kind = "";
  if (j && typeof j === "object" && !Array.isArray(j) && typeof j.msg === "string") {
    out.msg = j.msg;
    out.text = Object.entries(j).filter(([k, v]) => !["time", "level", "msg"].includes(k) && v !== "")
      .map(([k, v]) => k + "=" + (typeof v === "string" ? v : JSON.stringify(v))).join("  ");
    kind = String(j.level || "") + (j.status >= 500 ? " ERROR" : j.reason ? " WARN" : "");
  } else {
    kind = l.text.slice(0, 200);
  }
  out.cls = /\b(ERROR|CRITICAL|FATAL|PANIC|panic:|Traceback)/.test(kind) ? "bad" : /\bWARN/.test(kind) ? "warn" : "";
  out.all = (out.service + " " + out.msg + " " + out.text).toLowerCase();
  return out;
}
let logAsk = 0;
async function loadLogs() {
  const ask = ++logAsk;
  const q = new URLSearchParams({ lines: "500", service: $("service").value });
  const range = Number($("log-range").value);
  if (range) q.set("since", new Date(Date.now() - range * 1000).toISOString());
  const got = (await lines("/v1/logs?" + q)).map(readLog);
  if (ask !== logAsk) return;
  logLines = got;
  drawLogs();
}
function marked(text, find) {
  const out = [], low = text.toLowerCase();
  // A few letters change length in lower case; then mark nothing.
  if (!find || low.length !== text.length) return [text];
  let from = 0;
  for (let i; (i = low.indexOf(find, from)) >= 0; from = i + find.length) out.push(text.slice(from, i), el("mark", text.slice(i, i + find.length)));
  out.push(text.slice(from));
  return out;
}
function drawLogs() {
  const box = $("logs"), find = $("log-find").value.trim().toLowerCase(), least = level[$("log-level").value];
  const shown = logLines.filter((l) => level[l.cls] >= least && l.all.includes(find));
  const atEnd = box.scrollHeight - box.scrollTop - box.clientHeight < 40, top = box.scrollTop;
  const long = Number($("log-range").value) !== 600 && Number($("log-range").value) !== 3600;
  box.replaceChildren(...shown.map((l) => {
    const row = el("div", undefined, l.cls && "is-" + l.cls), text = el("span");
    if (l.msg) { const b = el("b"); b.append(...marked(l.msg, find)); text.append(b, l.text ? "  " : ""); }
    text.append(...marked(l.text, find));
    const when = el("span", long ? l.at.toLocaleString([], { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" }) : l.at.toLocaleTimeString());
    when.title = l.at.toLocaleString();
    const from = el("span");
    from.append(...marked(l.service, find));
    row.append(when, from, text);
    return row;
  }));
  $("log-count").textContent = !logLines.length ? "Nothing logged in this period."
    : (shown.length === logLines.length ? plural(shown.length, "line", "lines") : shown.length.toLocaleString() + " of " + plural(logLines.length, "line", "lines")) + ". At most the last 500 of each service are loaded.";
  box.scrollTop = atEnd ? box.scrollHeight : top;
}

const words = { fail: ["Problem", "bad"], warn: ["Look at this", "warn"], skip: ["Not checked", ""], pass: ["OK", "good"] };
const doc = { results: [], show: "" };
async function check() {
  $("doctor-time").textContent = "Checking…";
  try {
    const r = await json("/v1/doctor");
    Object.assign(doc, { results: r.results, show: "" });
    $("doctor-time").textContent = "Checked at " + new Date(r.time).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    drawDoctor();
  } catch (e) {
    $("doctor-time").textContent = "The check did not finish.";
    throw e;
  }
}
function drawDoctor() {
  const count = (s) => doc.results.filter((x) => x.status === s).length;
  const kinds = Object.keys(words).filter(count);
  $("doctor-filter").replaceChildren(...["", ...kinds].map((s) => {
    const b = el("button", s ? words[s][0] + " " + count(s) : "All " + doc.results.length);
    b.type = "button";
    b.setAttribute("aria-pressed", String(doc.show === s));
    b.onclick = () => {
      doc.show = s;
      drawDoctor();
      $("doctor-filter").querySelector("[aria-pressed=true]").focus();
    };
    return b;
  }));
  const look = count("fail") + count("warn");
  $("row-doctor").textContent = look ? look + " to look at" : count("skip") ? "Passed, " + count("skip") + " not checked" : "Passed";
  $("row-doctor-note").textContent = $("doctor-time").textContent;
  $("tile-doctor").dataset.state = count("fail") ? "bad" : look ? "warn" : "good";
  $("doctor").hidden = false;
  headline();
  const order = Object.keys(words);
  const rows = doc.results.filter((x) => !doc.show || x.status === doc.show).sort((a, b) => order.indexOf(a.status) - order.indexOf(b.status));
  list("doctor", rows.map((x) => {
    const [word, cls] = words[x.status] || [x.status, ""];
    const li = el("li"), what = el("div", x.title);
    if (x.detail) what.append(el("small", x.detail));
    if (x.fix && x.status !== "pass") what.append(el("small", "To fix it: " + x.fix));
    li.append(el("strong", word, cls), what);
    return li;
  }), "No results.");
}

function ended() {
  token = "";
  sessionStorage.removeItem("token");
  show("status");
  for (const c of live.values()) c.abort.abort();
  $("side").hidden = $("today").hidden = $("rows").hidden = $("tip").hidden = $("services-panel").hidden = $("more").hidden = $("state-icon").hidden = true;
  $("services").replaceChildren();
  problems.clear();
  $("state").textContent = "Not connected";
  $("lead").textContent = "";
  problem("This page is no longer connected. Run hobkeep ui again and open the new link.");
}
async function run(work, button) {
  if (button) button.disabled = true;
  try {
    await work();
    problem("", work.name);
  } catch (e) {
    if (!token) return;
    if (e.status === 401 || e instanceof TypeError) ended(); else problem(e.message, work.name);
  } finally {
    if (button) button.disabled = false;
  }
}
let ticks = 0;
async function tick() {
  if (!document.hidden) {
    await run(refresh);
    if (token && !chatModels.length && !$("view-chat").hidden) await run(loadChatModels);
    if (token && $("log-follow").checked) await run(loadLogs);
    // Every minute, but not under someone's pointer.
    if (token && ++ticks % 12 === 0) {
      await run(loadToday);
      if (token && eg.at < 0) await run(loadEgress);
    }
  }
  if (token) setTimeout(tick, 5000);
}

async function toggleGame() {
  await api(paused ? "/v1/game/resume" : "/v1/game/pause", { method: "POST", body: "{}" });
  await refresh();
}
function show(view, focus) {
  for (const v of document.querySelectorAll(".view")) v.hidden = v.id !== "view-" + view;
  for (const b of document.querySelectorAll("#side button")) {
    if (b.dataset.view === view) b.setAttribute("aria-current", "page"); else b.removeAttribute("aria-current");
  }
  sessionStorage.setItem("view", view);
  document.body.dataset.view = view;
  point(-1);
  scrollTo(0, 0);
  if (view === "logs") $("logs").scrollTop = $("logs").scrollHeight;
  if (view === "chat" && token) run(loadChatModels);
  if (focus) (view === "chat" ? $("say") : $("view-" + view).querySelector("h1")).focus();
}
function wire() {
  $("game").onclick = () => run(toggleGame, $("game"));
  $("check").onclick = () => run(check, $("check"));
  for (const b of document.querySelectorAll("button[data-view]")) b.onclick = () => show(b.dataset.view, true);

  $("egress-range").onchange = () => run(loadEgress);
  $("egress-from").onchange = $("egress-find").oninput = drawEgress;
  $("egress-clear").onclick = () => {
    $("egress-from").value = $("egress-find").value = "";
    eg.picked = -1;
    drawEgress();
    $("egress-find").focus();
  };
  for (const th of document.querySelectorAll("#egress-table th")) {
    th.firstElementChild.onclick = () => {
      const s = th.dataset.sort;
      eg.down = eg.sort === s ? !eg.down : s === "n" || s === "time";
      eg.sort = s;
      drawEgress();
    };
  }
  const chart = $("egress-chart");
  chart.onpointerleave = chart.onblur = () => point(-1);
  chart.onkeydown = (e) => {
    const last = eg.slots.length - 1;
    const to = { ArrowLeft: eg.at < 0 ? last : Math.max(0, eg.at - 1), ArrowRight: Math.min(last, eg.at + 1), Home: 0, End: last }[e.key];
    if (to !== undefined) point(to);
    else if ((e.key === "Enter" || e.key === " ") && eg.at >= 0) pick(eg.at);
    else if (e.key === "Escape") point(-1);
    else return;
    e.preventDefault();
  };
  addEventListener("scroll", () => point(-1), { passive: true });
  new ResizeObserver(drawChart).observe(chart);

  $("reload").onclick = () => run(loadLogs, $("reload"));
  $("service").onchange = $("log-range").onchange = () => run(loadLogs);
  $("log-follow").onchange = () => { if ($("log-follow").checked) run(loadLogs); };
  $("log-level").onchange = $("log-find").oninput = drawLogs;
}

async function start() {
  const [code, first] = location.hash.slice(1).split("/");
  if (code) {
    history.replaceState(null, "", "/"); // the code does not stay in the address bar
    const r = await fetch("/session", { method: "POST", body: code });
    if (r.ok) sessionStorage.setItem("token", (await r.json()).token);
    if (first) sessionStorage.setItem("view", first);
  }
  token = sessionStorage.getItem("token") || "";
  if (!token) return ended();
  $("side").hidden = false;
  wire();
  wireChat();
  $("charts-copy").append(copyButton(() => "hobkeep up --dashboards", "Copy the command"));
  const view = sessionStorage.getItem("view");
  show($("view-" + view) ? view : "status");
  await tick();
  for (const f of [loadChats, loadToday, loadModels, loadStorage, loadHardware, loadEgress, loadLogs]) if (token) run(f);
}
// A new link opened in this tab changes only the part after the #.
addEventListener("hashchange", () => location.reload());
start().catch(ended);
