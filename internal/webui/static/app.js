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
function list(id, items, empty) {
  $(id).replaceChildren(...(items.length ? items : [el("li", empty)]));
}
function problem(msg) {
  $("problem").textContent = msg;
  $("problem").hidden = !msg;
}
const short = (s) => s.replace(/^hobkeep-/, "");

let paused = false;
async function refresh() {
  const [services, game] = await Promise.all([json("/v1/stack/status"), json("/v1/game")]);
  paused = game.paused;
  const up = services.filter((s) => s.state === "running").length;
  $("state").textContent = !services.length ? "Not running. Start it with: hobkeep up"
    : paused ? "Game mode is on" + (game.reason ? " for " + game.reason : "") + ". AI requests are refused."
    : up === services.length ? "Running" : up + " of " + services.length + " services are running";
  $("game").hidden = !services.length;
  $("game").textContent = paused ? "Turn game mode off" : "Turn game mode on";
  $("services").replaceChildren(...services.map((s) => {
    const tr = el("tr");
    tr.append(el("td", short(s.service)), el("td", s.state, s.state === "running" ? "good" : "warn"), el("td", s.health || ""));
    return tr;
  }));
  const port = services.filter((s) => s.service === "hobkeep-edge").map((s) => /127\.0\.0\.1:(\d+)->/.exec(s.ports || "")).find(Boolean);
  $("chat").hidden = !port;
  if (port) $("chat").href = "http://chat.hobkeep.localhost:" + port[1] + "/";
  const names = ["", ...services.map((s) => s.service)];
  const sel = $("service");
  if (names.join() !== [...sel.options].map((o) => o.value).join()) {
    const old = sel.value;
    sel.replaceChildren(...names.map((n) => { const o = el("option", n ? short(n) : "all"); o.value = n; return o; }));
    sel.value = names.includes(old) ? old : "";
  }
}

async function loadModels() {
  const m = await json("/v1/models");
  list("models", m.installed.map((n) => el("li", n)), "None yet. Choose some with: hobkeep models choose");
}
async function loadHardware() {
  const h = await json("/v1/hardware");
  const gib = (b) => Math.round(b / 2 ** 30) + " GB";
  const gpus = (h.gpus || []).map((g) => g.model + (g.memory_bytes ? " with " + gib(g.memory_bytes) : ""));
  $("hardware").textContent = [...gpus, h.cpu && h.cpu.model, h.memory && h.memory.total_bytes && gib(h.memory.total_bytes) + " of memory"].filter(Boolean).join(", ");
}
async function loadEgress() {
  const seen = new Map();
  for (const l of await lines("/v1/egress?since=86400")) {
    if (l.error) throw new Error(l.error);
    if (!l.event) continue;
    const s = seen.get(l.event.dest) || { n: 0 };
    seen.set(l.event.dest, { n: s.n + (l.event.count || 1), from: l.event.client || l.event.source, time: l.event.time });
  }
  list("egress", [...seen].slice(0, 100).map(([name, s]) => {
    const li = el("li", name);
    li.append(el("small", s.n + (s.n === 1 ? " time" : " times") + ", last by " + short(s.from) + " at " + new Date(s.time).toLocaleString()));
    return li;
  }), "None.");
}
async function loadLogs() {
  const q = new URLSearchParams({ lines: "200", service: $("service").value });
  const got = await lines("/v1/logs?" + q);
  $("logs").textContent = got.map((l) => new Date(l.time).toLocaleTimeString() + "  " + short(l.service) + "  " + l.text).join("\n") || "Nothing logged.";
  $("logs").scrollTop = $("logs").scrollHeight;
}
async function check() {
  const words = { pass: ["OK", "good"], warn: ["Look at this", "warn"], fail: ["Problem", "bad"], skip: ["Not checked", ""] };
  const r = await json("/v1/doctor");
  list("doctor", r.results.map((x) => {
    const [word, cls] = words[x.status] || [x.status, ""];
    const li = el("li");
    li.append(el("strong", word, cls), " " + x.title);
    if (x.detail) li.append(el("small", x.detail));
    if (x.fix && x.status !== "pass") li.append(el("small", "To fix it: " + x.fix));
    return li;
  }), "No results.");
}

function ended() {
  token = "";
  sessionStorage.removeItem("token");
  $("main").hidden = $("chat").hidden = $("game").hidden = true;
  $("state").textContent = "Not connected";
  problem("This page is no longer connected. Run hobkeep ui again and open the new link.");
}
async function run(work, button) {
  if (button) button.disabled = true;
  try {
    await work();
    problem("");
  } catch (e) {
    if (!token) return;
    if (e.status === 401 || e instanceof TypeError) ended(); else problem(e.message);
  } finally {
    if (button) button.disabled = false;
  }
}
async function tick() {
  if (!document.hidden) await run(refresh);
  if (token) setTimeout(tick, 5000);
}

async function start() {
  const code = location.hash.slice(1);
  if (code) {
    history.replaceState(null, "", "/"); // the code does not stay in the address bar
    const r = await fetch("/session", { method: "POST", body: code });
    if (r.ok) sessionStorage.setItem("token", (await r.json()).token);
  }
  token = sessionStorage.getItem("token") || "";
  if (!token) return ended();
  $("main").hidden = false;
  $("game").onclick = () => run(async () => {
    await api(paused ? "/v1/game/resume" : "/v1/game/pause", { method: "POST", body: "{}" });
    await refresh();
  }, $("game"));
  $("check").onclick = () => run(check, $("check"));
  $("reload").onclick = () => run(loadLogs, $("reload"));
  await tick();
  for (const f of [loadModels, loadHardware, loadEgress]) if (token) run(f);
}
// A new link opened in this tab changes only the part after the #.
addEventListener("hashchange", () => location.reload());
start().catch(ended);
