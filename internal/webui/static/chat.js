"use strict";
// The chat page. What a model writes is not trusted: it becomes text in
// elements made here, never HTML. Links and images are shown as their
// address and cannot be selected, because a model that was tricked could
// hide someone's words in one.

// A small part of Markdown. blocks returns [{ src, make }]: the source of
// each block and a function that builds its element.
const isItem = /^( *)([-*+]|\d{1,9}[.)])\s+(.*)$/, isFence = /^ {0,3}(`{3,}|~{3,})\s*([^\s`]*)[^`]*$/;
const isRule = /^ {0,3}([-*_])( *\1){2,} *$/, isHead = /^ {0,3}(#{1,6})\s+(.*)$/, isQuote = /^ {0,3}> ?/;
const isBar = (l) => l !== undefined && l.includes("|") && /^\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?$/.test(l.trim());
function blocks(text, depth = 0) {
  const ls = text.replace(/\r\n?/g, "\n").replace(/\t/g, "    ").split("\n"), out = [];
  let i = 0;
  const add = (from, make) => out.push({ src: ls.slice(from, i).join("\n"), make });
  const deep = depth > 6; // text nested without end stays plain
  while (i < ls.length) {
    const from = i, l = ls[i];
    let m;
    if (!l.trim()) { i++; continue; }
    if ((m = isFence.exec(l))) {
      const body = [], end = new RegExp("^ {0,3}" + m[1][0] + "{" + m[1].length + ",} *$"), lang = m[2];
      for (i++; i < ls.length && !end.test(ls[i]); i++) body.push(ls[i]);
      i++;
      add(from, () => codeBlock(body.join("\n"), lang));
    } else if ((m = isHead.exec(l))) {
      const [, marks, words] = m;
      i++;
      add(from, () => inline(el("h" + Math.min(6, marks.length + 1)), words.replace(/\s+#+\s*$/, "")));
    } else if (isRule.test(l)) {
      i++;
      add(from, () => el("hr"));
    } else if (!deep && isQuote.test(l)) {
      const body = [];
      for (; i < ls.length && isQuote.test(ls[i]); i++) body.push(ls[i].replace(isQuote, ""));
      add(from, () => fill(el("blockquote"), body.join("\n"), depth + 1));
    } else if (!deep && (m = isItem.exec(l))) {
      const base = m[1].length, ordered = /\d/.test(m[2]), first = parseInt(m[2], 10), items = [];
      for (; i < ls.length; i++) {
        const it = isItem.exec(ls[i]), indent = ls[i].search(/\S/);
        if (it && it[1].length <= base + 1) {
          if (it[1].length < base || /\d/.test(it[2]) !== ordered) break;
          items.push([it[3]]);
        } else if (indent < 0) {
          // A blank line ends the list, unless the list goes on after it.
          const next = ls.slice(i + 1).find((x) => x.trim());
          const more = next !== undefined && isItem.exec(next);
          if (next === undefined || (next.search(/\S/) < base + 2 && !(more && more[1].length >= base && /\d/.test(more[2]) === ordered))) break;
          items.at(-1).push("");
        } else if (indent >= base + 2 || (ls[i - 1].trim() && !starts(ls, i))) {
          items.at(-1).push(ls[i].slice(Math.min(indent, base + (ordered ? 3 : 2))));
        } else break;
      }
      add(from, () => {
        const box = el(ordered ? "ol" : "ul");
        if (ordered && first !== 1) box.start = first;
        box.append(...items.map((it) => fill(el("li"), it.join("\n"), depth + 1)));
        return box;
      });
    } else if (l.includes("|") && isBar(ls[i + 1])) {
      const rows = [cells(l)];
      for (i += 2; i < ls.length && ls[i].includes("|"); i++) rows.push(cells(ls[i]));
      add(from, () => {
        const wrap = el("div", undefined, "wide"), table = el("table"), head = el("thead"), body = el("tbody");
        rows.forEach((r, n) => {
          const tr = el("tr");
          tr.append(...rows[0].map((_, k) => inline(el(n ? "td" : "th"), r[k] || "")));
          (n ? body : head).append(tr);
        });
        table.append(head, body);
        wrap.append(table);
        return wrap;
      });
    } else {
      do i++; while (i < ls.length && ls[i].trim() && (deep || !starts(ls, i)));
      const words = ls.slice(from, i).map((x) => x.trim()).join("\n");
      add(from, () => inline(el("p"), words));
    }
  }
  return out;
}
const starts = (ls, i) => isFence.test(ls[i]) || isHead.test(ls[i]) || isRule.test(ls[i]) || isQuote.test(ls[i]) || isItem.test(ls[i]) || (ls[i].includes("|") && isBar(ls[i + 1]));
const cells = (l) => l.trim().replace(/^\||\|$/g, "").split("|").map((c) => c.trim());
function fill(box, text, depth) {
  const parts = blocks(text, depth).map((b) => b.make());
  // A list item with one line needs no paragraph around it.
  if (box.tagName === "LI" && parts.length && parts[0].tagName === "P") parts.splice(0, 1, ...parts[0].childNodes);
  box.append(...parts);
  return box;
}
// draw shows Markdown in box and keeps the blocks that did not change, so
// that text can be selected while the rest is still being written.
function draw(box, text) {
  const want = blocks(text), have = box.sources || [];
  want.forEach((b, i) => {
    if (have[i] === b.src) return;
    const node = b.make();
    if (box.children[i]) box.children[i].replaceWith(node); else box.append(node);
  });
  while (box.children.length > want.length) box.lastElementChild.remove();
  box.sources = want.map((b) => b.src);
}
const inlineRE = /\\([\\`*_#+.!|~>-])|(`+)([^`]|[^`][\s\S]*?[^`])\2(?!`)|\*\*(?=\S)([\s\S]*?\S)\*\*|(?<![\w*])\*(?=[^\s*])([^*\n]*[^\s*])\*(?![\w*])|(?<![\w_])_(?=[^\s_])([^_\n]*[^\s_])_(?![\w_])|!?\[([^\]\n]*)\]\(([^()\s]*(?:\([^()\s]*\)[^()\s]*)*)\)/g;
function inline(box, text, depth = 0) {
  let from = 0;
  for (const m of text.matchAll(inlineRE)) {
    box.append(text.slice(from, m.index));
    from = m.index + m[0].length;
    const [all, esc, , code, bold, star, under, label, url] = m;
    if (esc) box.append(esc);
    else if (code !== undefined) box.append(el("code", code.replace(/^ (.*[^ ].*) $/s, "$1")));
    else if (depth > 4) box.append(all);
    else if (bold !== undefined) box.append(inline(el("strong"), bold, depth + 1));
    else if (star !== undefined || under !== undefined) box.append(inline(el("em"), star ?? under, depth + 1));
    else if (!label || label === url) box.append(el("span", url, "url"));
    else { inline(box, label, depth + 1); box.append(" (", el("span", url, "url"), ")"); }
  }
  box.append(text.slice(from));
  return box;
}
function copyButton(get, name = "Copy") {
  const b = el("button", name, "link");
  b.type = "button";
  b.onclick = async () => {
    try { await navigator.clipboard.writeText(get()); b.textContent = "Copied"; } catch { b.textContent = "Could not copy"; }
    setTimeout(() => { b.textContent = name; }, 1500);
  };
  return b;
}
function codeBlock(code, lang) {
  const box = el("div", undefined, "code"), bar = el("div"), pre = el("pre");
  bar.append(el("span", lang), copyButton(() => code));
  pre.append(el("code", code));
  pre.tabIndex = 0; // so that the keyboard can scroll a long line
  box.append(bar, pre);
  return box;
}

// Conversations. now is the one on screen; live holds those a model is
// still answering, which go on when another one is opened.
const newId = () => [...crypto.getRandomValues(new Uint8Array(16))].map((b) => b.toString(16).padStart(2, "0")).join("");
const fresh = () => ({ id: newId(), title: "", model: "", messages: [], error: "", saving: Promise.resolve(), isNew: true });
let now = fresh(), recent = [], chatModels = [], thinkers = new Set(), openAsk = 0;
const live = new Map();
// catalogNames turns a file name into a name people know. The exact name
// shows on hover, and in the menu when two files would read the same.
const catalogNames = new Map(), quant = /[-_. ]?\(?(UD-)?(I?Q\d\w*|MXFP4|BF16|F16|F32)\)?$/i;
const modelName = (id) => (catalogNames.get(id) || id.replace(quant, "").replace(/-(it|instruct)$/i, "").replace(/[-_]+/g, " ")).replace(quant, "").trim();
const toEnd = () => scrollTo(0, document.body.scrollHeight);
const atEnd = () => document.body.scrollHeight - scrollY - innerHeight < 80;

async function loadChats() {
  recent = await json("/chats");
  drawRecent();
}
function drawRecent() {
  $("recent-title").hidden = $("clear").hidden = !recent.length;
  $("recent").replaceChildren(...recent.map((c) => {
    const li = el("li"), b = el("button");
    b.append(el("span", c.title || "Untitled"));
    b.type = "button";
    b.title = c.title;
    if (c.id === now.id) b.setAttribute("aria-current", "true");
    b.onclick = () => run(() => openChat(c.id));
    li.append(b);
    return li;
  }));
}
async function openChat(id) {
  const ask = ++openAsk;
  let c = live.get(id);
  if (!c) {
    c = { ...fresh(), id, isNew: false };
    try {
      Object.assign(c, await json("/chats/" + id));
      c.messages ||= [];
    } catch (e) {
      if (e.status === 401 || e instanceof TypeError) throw e;
      c.error = "This chat cannot be opened: " + e.message;
      c.broken = true; // it can still be deleted
    }
  }
  if (ask !== openAsk) return;
  now = c;
  show("chat");
  drawChat();
  toEnd();
}
function newChat() {
  openAsk++;
  now = fresh();
  show("chat");
  drawChat();
  $("say").focus();
}
function save(c) {
  // One after the other, so that an older version never lands last.
  c.saving = c.saving.then(async () => {
    if (c.gone) return;
    const { title, model, messages } = c;
    try {
      await api("/chats/" + c.id, { method: "PUT", body: JSON.stringify({ title, model, messages }) });
      c.isNew = false;
      problem("", "save");
      await loadChats();
    } catch (e) {
      if (e.status === 401 || e instanceof TypeError) ended(); else problem("A chat could not be saved: " + e.message, "save");
    }
  });
  return c.saving;
}
async function forget(c) {
  c.gone = true;
  if (c.abort) c.abort.abort();
  await c.saving;
}
async function deleteChat() {
  const c = now;
  await forget(c);
  try {
    if (!c.isNew) await api("/chats/" + c.id, { method: "DELETE" });
  } catch (e) {
    if (e.status !== 404) { c.gone = false; throw e; }
  }
  if (now === c) newChat();
  await loadChats();
}
async function deleteChats() {
  await Promise.all([...new Set([now, ...live.values()])].map(forget));
  try {
    await api("/chats", { method: "DELETE" });
  } finally {
    newChat();
    await loadChats();
  }
}
// confirmFirst turns a button into a question with two answers, in place.
function confirmFirst(button, question, yes, work) {
  button.onclick = () => {
    const box = el("span", undefined, "sure"), go = el("button", yes), no = el("button", "Keep");
    go.type = no.type = "button";
    const close = () => { box.remove(); button.classList.remove("asking"); };
    go.onclick = () => { close(); run(work, button); };
    no.onclick = () => { close(); button.focus(); };
    box.onkeydown = (e) => { if (e.key === "Escape") no.onclick(); };
    box.append(question + " ", go, no);
    button.classList.add("asking");
    button.after(box);
    no.focus();
  };
}

async function loadChatModels() {
  try {
    const got = await json("/v1/chat/models");
    chatModels = got.map((m) => m.id);
    thinkers = new Set(got.filter((m) => m.can_think).map((m) => m.id));
    $("chat-hint").textContent = chatModels.length ? "This chat stays on this computer." : "No models yet. Choose some with: hobkeep models choose";
  } catch (e) {
    if (e.status === 401 || e instanceof TypeError) throw e;
    chatModels = [];
    $("chat-hint").textContent = e.message;
  }
  drawModels();
}
function drawModels() {
  const last = recent.find((c) => chatModels.includes(c.model));
  const want = chatModels.includes(now.model) ? now.model : last ? last.model : chatModels[0] || "";
  if (!live.has(now.id)) now.model = want;
  $("model").replaceChildren(...chatModels.map((m) => { const name = modelName(m), twin = chatModels.some((x) => x !== m && modelName(x) === name);
    const o = el("option", twin ? name + " (" + (quant.exec(m)?.[2] || m) + ")" : name);
    o.value = m;
    return o;
  }));
  $("model").title = now.model;
  $("model").value = now.model;
  $("model").disabled = $("think").disabled = !chatModels.length || live.has(now.id);
  drawThink();
  drawSend();
}
// The switch is there only for models that have one. It is off when the
// page opens, because thinking can take ten times as long as the answer.
function drawThink() {
  $("think-row").hidden = !thinkers.has(now.model);
}
function drawSend() {
  const busy = live.has(now.id);
  $("stop").hidden = !busy;
  $("send").hidden = busy;
  $("send").disabled = !chatModels.length || !$("say").value.trim();
}
function drawChat() {
  $("chat-title").textContent = now.title || "New chat";
  $("chat-title").classList.toggle("sr", !now.title);
  $("hello").hidden = now.messages.length > 0 || !!now.error;
  $("composer").hidden = !!now.broken;
  $("delete").hidden = now.isNew;
  for (const s of document.querySelectorAll(".sure button:last-child")) s.click(); // the question was about another chat
  $("messages").replaceChildren(...now.messages.map(drawMessage));
  drawError();
  drawModels();
  drawRecent();
}
function drawMessage(m) {
  const box = el("div", undefined, m.role === "user" ? "mine" : "answer");
  box.append(el("span", m.role === "user" ? "You:" : "Model:", "sr"));
  if (m.role === "user") {
    box.append(el("div", m.content));
    return box;
  }
  const think = el("details"), text = el("div", undefined, "md"), foot = el("p", undefined, "note");
  think.append(el("summary"), el("div"));
  box.append(think, text, foot);
  box.update = () => {
    const going = live.has(now.id) && now.messages.at(-1) === m;
    think.hidden = !m.thinking;
    think.firstChild.textContent = going && !m.content ? "Thinking… " + seconds(now) + " s" : m.thinking_seconds ? "Thought for " + m.thinking_seconds + " s" : "Thoughts";
    think.lastChild.textContent = m.thinking || "";
    draw(text, m.content);
    if (!going) {
      const by = el("span", m.model ? modelName(m.model) : "");
      by.title = m.model || "";
      foot.replaceChildren(...(m.content ? [by, " · ", copyButton(() => m.content)] : []));
    }
    else foot.textContent = m.content || m.thinking ? "" : now.slow ? "Loading the model. This can take a minute." : "Waiting for the model…";
  };
  box.update();
  return box;
}
const seconds = (c) => Math.round((Date.now() - c.since) / 1000);
function drawError() {
  $("chat-error").hidden = !now.error;
  $("chat-error-text").textContent = now.error.replace(/([^.!?:])$/, "$1.");
  $("again").hidden = !!now.broken || now.messages.at(-1)?.role !== "user" && !now.cut;
}

function sendMessage() {
  const text = $("say").value.trim();
  if (!text || live.has(now.id) || !chatModels.length) return;
  $("say").value = "";
  grow();
  now.title ||= text.split("\n")[0].slice(0, 80);
  now.messages.push({ role: "user", content: text });
  answer(now);
}
function again() {
  if (live.has(now.id)) return;
  if (now.messages.at(-1)?.role === "assistant") now.messages.pop(); // the part that was cut off
  answer(now);
}
// turns is what the model gets: no thoughts, and never two turns in a row
// from the same side, which some models refuse.
function turns(messages) {
  const out = [];
  for (const { role, content } of messages) {
    if (!content) continue;
    if (out.at(-1)?.role === role) out.at(-1).content += "\n\n" + content; else out.push({ role, content });
  }
  return out;
}
async function answer(c) {
  const body = JSON.stringify({ model: c.model, messages: turns(c.messages), think: thinkers.has(c.model) ? $("think").checked : undefined });
  const m = { role: "assistant", content: "", thinking: "", model: c.model };
  Object.assign(c, { abort: new AbortController(), error: "", cut: false, slow: false });
  live.set(c.id, c);
  save(c);
  c.messages.push(m);
  if (now === c) { drawChat(); toEnd(); $("chat-status").textContent = "Answering"; }
  let due = 0;
  const update = () => {
    due = 0;
    if (now !== c) return;
    const follow = atEnd();
    $("messages").lastElementChild?.update();
    if (follow) toEnd();
  };
  const slow = setTimeout(() => { c.slow = true; update(); }, 4000);
  const clock = setInterval(() => { if (m.thinking && !m.content) update(); }, 1000);
  try {
    if (new Blob([body]).size > 2 << 20) throw new Error("This chat is too long. Start a new one."); // api.MaxChatBytes
    const r = await fetch("/v1/chat", { method: "POST", body, signal: c.abort.signal, headers: { Authorization: "Bearer " + token, "Content-Type": "application/json" } });
    if (!r.ok) {
      const e = new Error((await r.json().catch(() => ({}))).error || r.statusText);
      e.status = r.status;
      throw e;
    }
    await stream(r.body, (d) => {
      if (d.content && m.thinking && !m.content) m.thinking_seconds = seconds(c);
      m.content += d.content || "";
      if (d.reasoning_content && !m.thinking) {
        c.since = Date.now();
        if (now === c) $("chat-status").textContent = "The model is thinking";
      }
      m.thinking += d.reasoning_content || "";
      due ||= setTimeout(update, 60);
    });
  } catch (e) {
    if (e.status === 401) { live.delete(c.id); return ended(); }
    if (!c.abort.signal.aborted) {
      c.error = e instanceof TypeError ? "The connection was lost before the answer was complete." : e.message;
      c.cut = !!(m.content || m.thinking);
    }
  } finally {
    clearTimeout(slow);
    clearInterval(clock);
    clearTimeout(due);
    live.delete(c.id);
  }
  if (!m.content && !m.thinking) c.messages.pop();
  if (now === c && !c.gone) {
    const stopped = document.activeElement === $("stop"), follow = atEnd();
    drawChat();
    if (follow) toEnd();
    $("chat-status").textContent = c.error ? "" : "The answer is complete";
    if (stopped) $("say").focus();
  }
  save(c);
}
// stream reads server-sent events and calls got with each piece.
async function stream(body, got) {
  const reader = body.pipeThrough(new TextDecoderStream()).getReader();
  let rest = "", done = false;
  for (;;) {
    const r = await reader.read();
    if (r.done) break;
    const ls = (rest + r.value).split("\n");
    rest = ls.pop();
    for (const l of ls) {
      if (!l.startsWith("data:")) continue;
      const data = l.slice(5).trim();
      if (data === "[DONE]") { done = true; continue; }
      let v;
      try { v = JSON.parse(data); } catch { continue; }
      if (v.error) throw new Error(v.error.message || "The model stopped with an error.");
      const c = v.choices && v.choices[0];
      if (!c) continue;
      if (c.delta) got(c.delta);
      if (c.finish_reason === "length") throw new Error("The model ran out of room before it finished. A new chat gives it more.");
      if (c.finish_reason) done = true;
    }
  }
  if (!done) throw new Error("The answer stopped before it was complete.");
}

function grow() {
  const t = $("say");
  t.style.height = "auto";
  t.style.height = Math.min(t.scrollHeight + 2, innerHeight * 0.4) + "px";
  drawSend();
}
function wireChat() {
  $("new").onclick = newChat;
  $("model").onchange = () => { now.model = $("model").title = $("model").value; drawThink(); };
  $("say").oninput = grow;
  $("say").onkeydown = (e) => {
    if (e.key !== "Enter" || e.shiftKey || e.isComposing) return;
    e.preventDefault();
    sendMessage();
  };
  $("send").onclick = () => { sendMessage(); $("say").focus(); };
  $("stop").onclick = () => now.abort.abort();
  $("again").onclick = again;
  for (const b of document.querySelectorAll("#ideas button")) {
    b.onclick = () => { $("say").value = b.dataset.say; grow(); $("say").focus(); };
  }
  confirmFirst($("delete"), "Delete this chat?", "Delete", deleteChat);
  confirmFirst($("clear"), "Delete every chat?", "Delete all", deleteChats);
  drawChat();
}
