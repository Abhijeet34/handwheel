// The console. Everything the host relays may have been written by a web page, so it
// reaches the document only through textContent, value or an attribute, never as markup.
"use strict";

const $ = (id) => document.getElementById(id);
const KEEP = 500; // log lines kept a session
const MOD = { Alt: 1, Control: 2, Meta: 4, Shift: 8 };
const BUTTONS = ["left", "middle", "right"];

const opened = Date.now(); // older lines are history, and are not announced
const logs = new Map(); // session id -> [line]
const blocked = new Map(); // session id -> host -> why and when it was refused; outlives the lines cut from the log
let sessions = [];
let picked = decodeURIComponent(location.hash.slice(1));
let online = false;
let closed = false; // this host is gone for good; the next one has another address
let tail = true; // show the newest log line once it is drawn
let moved = true; // another session was picked since the last drawing
let heard = false; // a state has arrived at least once

const current = () => sessions.find((s) => s.id === picked);
const mine = () => online && current()?.holder === "human";
const activeTab = (s) => s.tabs.find((t) => t.active) || s.tabs[0];

function el(tag, cls, text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined) n.textContent = text;
  return n;
}
function setText(node, text) {
  if (node.textContent !== text) node.textContent = text;
}
function say(text) {
  $("live").textContent = text;
}
function hostOf(url) {
  try { return new URL(url).host || url; } catch { return url; }
}
// The console is often a tab behind others, so its icon says who drives: the wheel alone
// on green is an agent's, a hand above it on yellow is wanted, a hand on it on orange is yours.
// The hand has three fingers here, as four run together at 16 px.
const HAND = '<path d="M-42-20v-14a24 24 0 0 1 24-24h36a24 24 0 0 1 24 24v14z"/><rect x="-42" y="-30" width="22" height="62" rx="11"/><rect x="-11" y="-30" width="22" height="68" rx="11"/><rect x="20" y="-30" width="22" height="58" rx="11"/>';
const ICON = {
  agent: ["#bfd8c6", '<circle cx="64" cy="64" r="36" fill="none" stroke="#12251c" stroke-width="17"/>'],
  ask: ["#ffc800", `<circle cx="47" cy="81" r="28" fill="none" stroke="#12251c" stroke-width="15"/><g fill="#12251c" transform="translate(87 41) rotate(45) scale(.4)">${HAND}</g>`],
  you: ["#ff6a3d", `<circle cx="51" cy="77" r="33" fill="none" stroke="#12251c" stroke-width="14" pathLength="360" stroke-dasharray="265 95" stroke-dashoffset="-1"/><g fill="#12251c" transform="translate(74.3 53.7) rotate(45) scale(.52)">${HAND}</g>`],
};
function drawIcon(which) {
  const svg = which ? `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128"><rect width="128" height="128" rx="26" fill="${ICON[which][0]}"/>${ICON[which][1]}</svg>` : "";
  const href = svg ? "data:image/svg+xml," + encodeURIComponent(svg) : "data:,";
  if ($("icon").getAttribute("href") !== href) $("icon").setAttribute("href", href);
}
const clock = (ms) => new Date(ms).toLocaleTimeString("en-GB");

/* ---------- asking the host ---------- */

// One request at a time: two posts on two connections can arrive out of order, and a
// mouse up before its down is a stuck drag.
const queue = [];
let sending = false;

function send(body, quiet) {
  const last = queue[queue.length - 1];
  const merges = last && !last.sent && last.body.session === body.session && last.body.do === body.do;
  if (merges && body.do === "mouse" && body.phase === "move" && last.body.phase === "move") {
    last.body = body;
    return last.done;
  }
  if (merges && body.do === "wheel" && last.body.mods === body.mods) {
    body.dx += last.body.dx;
    body.dy += last.body.dy;
    last.body = body;
    return last.done;
  }
  const item = { body, quiet };
  item.done = new Promise((resolve) => { item.resolve = resolve; });
  queue.push(item);
  if (!sending) drain();
  return item.done;
}

// What the host made of one request. post gives only its error in words, or nothing.
async function ask(body) {
  try {
    const res = await fetch("ui/do", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Handwheel": "1" },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(20000),
    });
    const answer = await res.json();
    return answer.ok ? answer : { error: answer.error || "The host refused, and gave no reason." };
  } catch {
    return { error: "The host did not answer. It may not have done that." };
  }
}
const post = async (body) => (await ask(body)).error || "";

async function drain() {
  sending = true;
  while (queue.length) {
    const item = queue[0];
    item.sent = true;
    if (!item.quiet) setText($("error"), ""); // before it goes: what comes back may have news of its own
    const error = await post(item.body);
    queue.shift();
    if (error && item.body.session === picked) setText($("error"), error);
    item.resolve(!error);
  }
  sending = false;
}

/* ---------- drawing ---------- */

// How long something has been idle, or nothing for under a minute.
const idle = (ms) => (Date.now() - ms < 60000 ? "Idle" : `Idle ${since(ms)}`);
// How long ago, in the words a glance takes in.
function since(ms) {
  const m = Math.floor((Date.now() - ms) / 60000);
  return m < 1 ? "just now" : m < 60 ? `${m} min` : `${Math.floor(m / 60)} h ${m % 60} min`;
}
// Who needs a hand first: the longest wait, then a hand on it, then work, then rest.
function need(s) {
  if (s.ask && s.holder !== "human") return [0, s.asked || 0];
  if (s.holder === "human") return [1, 0];
  if (refused(s).length) return [2, 0];
  return [s.busy ? 3 : 4, 0];
}
const byNeed = (a, b) => need(a)[0] - need(b)[0] || need(a)[1] - need(b)[1] || (a.name || a.id).localeCompare(b.name || b.id);
// A feed's tally: amber wants a person, red has one, green an agent at work, off at rest.
function tally(s) {
  if (!online) return "off";
  if (s.holder === "human") return "red";
  if ((s.ask && s.holder !== "human") || refused(s).length) return "amber";
  return s.busy ? "green" : "off";
}

const hostCount = (n) => n === 1 ? "a host" : `${n} hosts`;

function holderWord(s) {
  if (!online) return "Not known";
  if (s.holder === "human") return "You are driving";
  if (s.ask) return s.askBy ? `Asks you, ${left(s.askBy)}` : `Asks you, ${since(s.asked || Date.now())}`;
  const n = refused(s).length;
  if (n) return `Was refused ${hostCount(n)}`;
  return s.busy ? "Agent drives" : s.last ? idle(s.last) : "Idle";
}

// Rows are updated in place, keyed by id, so a state that arrives while someone is
// tabbing through them does not throw the focus away.
function keyed(parent, items, make, update) {
  const old = new Map([...parent.children].map((n) => [n.dataset.key, n]));
  items.forEach((item, i) => {
    const key = String(item.id);
    let node = old.get(key);
    if (node) old.delete(key);
    else {
      node = make(item);
      node.dataset.key = key;
    }
    update(node, item);
    if (parent.children[i] !== node) parent.insertBefore(node, parent.children[i] || null);
  });
  for (const node of old.values()) node.remove();
}

let soon = 0;
function drawRail() {
  keyed($("sessions"), sessions, () => {
    const li = el("li");
    const a = el("a", "feed");
    const pic = el("span", "thumb");
    const img = el("img");
    img.alt = "";
    img.hidden = true;
    img.addEventListener("load", () => { img.hidden = false; });
    pic.append(img);
    const words = el("span");
    words.append(el("span", "feed-name"), el("span", "feed-state"), el("code", "feed-cmd"));
    pic.append(el("span", "slot"));
    a.append(pic, words);
    li.append(a);
    clearTimeout(soon); // a new tile is not left blank until the next round
    soon = setTimeout(thumbs, 300);
    return li;
  }, (li, s) => {
    const a = li.firstChild;
    a.dataset.tally = tally(s);
    const n = sessions.indexOf(s) + 1;
    setText(a.querySelector(".slot"), n < 10 ? String(n) : "");
    if (n < 10) a.setAttribute("aria-keyshortcuts", String(n));
    a.href = "#" + encodeURIComponent(s.id);
    if (s.id === picked) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
    setText(a.querySelector(".feed-name"), s.name || s.id);
    a.title = s.name || s.id;
    setText(a.querySelector(".feed-state"), holderWord(s));
    const verb = (logs.get(s.id) || []).findLast((l) => l.kind === "verb");
    setText(a.querySelector(".feed-cmd"), verb ? verb.text : "");
  });
  const asks = sessions.filter((s) => (s.ask && s.holder !== "human") || refused(s).length);
  if (moved && sessions.length) {
    moved = false;
    $("sessions").querySelector("[aria-current]")?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }
  setText($("waiting"), asks.length ? `${asks.length} ${asks.length === 1 ? "needs" : "need"} you` : "");
  $("waiting").hidden = !asks.length;
  if (asks.length) $("waiting").href = "#" + encodeURIComponent((asks.find((s) => s.id !== picked) || asks[0]).id);
  // The one in view already says so on its monitor, so only a wheel held elsewhere is named here.
  const you = online ? sessions.filter((s) => s.holder === "human" && s.id !== picked) : [];
  setText($("driving"), you.length === 1 ? `You drive ${you[0].name || you[0].id}` : you.length ? `You drive ${you.length} sessions` : "");
  $("driving").hidden = !you.length;
}


function draw() {
  const s = closed ? undefined : current();
  document.body.toggleAttribute("data-live", Boolean(s));
  document.body.toggleAttribute("data-offline", heard && !online);
  // With the host gone nobody here knows who is driving, so nothing claims to.
  document.body.dataset.holder = s && online ? s.holder : "";
  $("offline").hidden = online || !heard || closed;
  for (const id of ["band", "page", "log"]) $(id).hidden = !s;
  $("empty").hidden = Boolean(s) || (heard && !online && !closed);
  if (heard) {
    setText($("empty-title"), closed ? "This console has closed" : "No sessions open");
    setText($("empty-why"), closed ? "Its host stopped. The next one gets a new address, so this page cannot return to it. To open the new console:" : "An agent opens one when it needs a browser. To open one yourself:");
    setText($("empty-cmd"), closed ? "handwheel console" : "handwheel open https://example.com");
  }
  $("empty-how").hidden = !heard;
  drawRail();
  if (!s) {
    document.title = closed ? "Closed: Handwheel" : "Handwheel";
    drawIcon("");
    return;
  }

  const human = s.holder === "human";
  const name = s.name || s.id;
  const sentence = !online ? "Connection lost" : human ? "You are driving" : s.ask ? "Agent is waiting for you" : "Agent is driving";
  // What the agent wants is the headline while it waits; whose words they are, the line above.
  const asking = online && !human && s.ask;
  const waiting = sessions.filter((x) => x.ask && x.holder !== "human").length;
  document.title = `${waiting ? `(${waiting}) ` : ""}${sentence}: ${name}`;
  drawIcon(!online ? "" : sessions.some((x) => x.holder === "human") ? "you" : waiting ? "ask" : "agent");
  const barred = refused(s);
  document.body.dataset.tally = !online ? "" : human ? "red" : asking || barred.length ? "amber" : s.busy ? "green" : "";
  document.body.toggleAttribute("data-asking", Boolean(asking));
  document.body.toggleAttribute("data-quiet", online && !human && !asking && !barred.length);
  setText($("about"), !online ? `${human ? "You were" : "The agent was"} driving ${name}` : !$("comment-form").hidden ? "Comment for the agent" : human ? `You are driving ${name}`
    : asking ? `${name} asks you` : barred.length ? `${name} was refused ${hostCount(barred.length)}`
    : s.busy ? `${name}: agent drives` : `${name}: ${(s.last ? idle(s.last) : "Idle").toLowerCase()}`);
  if (asking) $("holder").replaceChildren(el("q", "", s.ask));
  else setText($("holder"), "");
  const first = !human && online ? barred[barred.length - 1] : null;
  $("allow-box").hidden = !first;
  if (first) {
    setText($("allow-host"), first.id);
    setText($("allow-why"), first.why);
    $("allow-here").dataset.host = first.id;
    $("allow-here").dataset.why = first.reason;
    setText($("allow-here"), `Allow ${first.id}`);
  }
  drawLeft(s);
  setText($("reach"), `${s.mode === "headed" ? "In a window of its own" : "Private to this console"}. Network: ${s.open ? `any public host${s.allow.length ? `, and ${s.allow.join(", ")}` : ""}` : s.allow.length ? `only ${s.allow.join(", ")}` : "none until you allow a host"}`);
  const allowing = !human && online && !asking && barred.length > 0;
  document.body.toggleAttribute("data-allowing", allowing);
  setText($("take-word"), human ? "Hand it back" : allowing ? "Allow it" : "Take the wheel");
  setText($("take-key"), human ? "Shift Esc, H" : allowing ? "A" : "H");
  $("take").setAttribute("aria-label", human ? "Hand it back" : allowing ? `Allow ${barred[barred.length - 1].id}` : "Take the wheel");
  $("take").setAttribute("aria-keyshortcuts", allowing ? "a" : "h");
  $("take-small").hidden = !allowing;
  $("blocked").hidden = barred.length < 2;
  $("note-box").hidden = !human || !online;
  if (!human) $("note").value = "";
  // What the agent did last, so whoever takes over knows where it stopped.
  const verb = (logs.get(s.id) || []).findLast((l) => l.kind === "verb");
  $("last").hidden = !verb || !online || asking || human;
  setText($("last-cmd"), verb ? verb.text : "");
  $("take").disabled = !online || !$("confirm").hidden;
  $("end").disabled = $("end-yes").disabled = !online;
  $("ask").hidden = !s.ask || !human; // while it waits, the ask is the headline
  setText($("ask-text"), s.ask || "");

  drawDialog(s);

  const tab = activeTab(s);
  $("tabs").hidden = s.tabs.length < 2;
  keyed($("tabs"), s.tabs, (t) => {
    const b = el("button", "tab");
    b.type = "button";
    b.addEventListener("click", () => send({ session: picked, do: "tab", tab: t.id }));
    return b;
  }, (b, t) => {
    const name = t.title || hostOf(t.url) || "New tab";
    setText(b, t.crashed ? `Crashed: ${name}` : name);
    b.title = t.url;
    b.setAttribute("aria-pressed", String(t === tab));
    b.disabled = !mine();
  });

  const can = mine();
  for (const b of $("nav").children) b.disabled = !can;
  $("nav").hidden = !human;
  const url = $("url");
  url.readOnly = !can;
  if (!url.dataset.typed || !can) url.value = tab ? tab.url : "";

  const keys = $("keys");
  if (!can && document.activeElement === keys) {
    releaseKeys();
    $("band").focus();
  }
  keys.hidden = !can || !tab || tab.crashed;
  if (keys.hidden || zoom.on !== picked) letGo();
  zoom.on = picked;
  $("comment").disabled = !online || !tab || tab.crashed;
  drawHint();

  let cover = "";
  if (!tab) cover = "No page open yet.";
  else if (tab.crashed) cover = human ? "This tab crashed. Press Reload to start it again." : "This tab crashed. Take the wheel to reload it.";
  else if (frames.waiting) cover = "Waiting for the page's first picture.";
  setText($("cover"), cover);
  $("shot").alt = tab ? `Live picture of ${tab.title || tab.url}` : "";

  drawBlocked(s);
  drawKept(s);
  if (tail) {
    tail = false;
    $("lines").scrollTop = $("lines").scrollHeight; // only now is the space it has settled
  }
}

// A page's confirm or prompt. The browser's own box is not in the live picture.
let asked = "";
function drawDialog(s) {
  const d = online && s.holder === "human" ? s.dialog : null;
  const key = d ? JSON.stringify([s.id, d]) : "";
  if (key === asked) return;
  asked = key;
  const had = $("dialog").contains(document.activeElement);
  $("dialog").hidden = !d;
  if (!d) {
    if (had) $("band").focus();
    return;
  }
  // It may come from a tab behind the one in view, so it is named as a browser would.
  const by = `The page at ${hostOf(s.tabs.find((t) => t.id === d.tab)?.url || "") || "an empty address"} asks`;
  setText($("dialog-by"), by);
  setText($("dialog-text"), d.text);
  $("dialog-in").hidden = d.kind !== "prompt";
  $("dialog-in").value = d.hint;
  $("dialog-no").hidden = d.kind === "alert";
  releaseKeys();
  say(`${by}: ${d.text}`);
  (d.kind === "prompt" ? $("dialog-in") : $("dialog-yes")).focus();
}
// Not through the queue: the click that opened the dialog waits there for its answer.
async function answerDialog(yes) {
  const error = await post({ session: picked, do: "dialog", tab: current()?.dialog?.tab, yes, text: $("dialog-in").value });
  if (error) setText($("error"), error);
}
$("dialog").addEventListener("submit", (e) => { e.preventDefault(); answerDialog(true); });
$("dialog-no").addEventListener("click", () => answerDialog(false));
$("dialog").addEventListener("keydown", (e) => { if (e.key === "Escape") answerDialog(false); });

const fingered = () => matchMedia("(pointer: coarse)").matches;
const FINGERS = "Draw a finger to scroll, hold then move to drag, pinch to enlarge.";
function drawHint() {
  const hint = $("hint");
  const focused = document.activeElement === $("keys");
  const s = current();
  const to = s && activeTab(s)?.url;
  const barred = s && refused(s).some((h) => h.id.replace(/:\d+$/, "") === hostOf(to || "").replace(/:\d+$/, ""));
  const want = !mine() ? "" : focused ? "in" : barred ? "barred" : "out";
  if (hint.dataset.want === want) return;
  hint.dataset.want = want;
  hint.replaceChildren();
  if (want === "in") {
    hint.append("Your keys go to the page. ");
    if (fingered()) hint.append(FINGERS);
    else {
      const out = el("span", "by-key");
      out.append(el("kbd", "", "Shift"), " ", el("kbd", "", "Esc"), " brings them back here.");
      hint.append(out);
    }
  } else if (want === "barred") {
    hint.append("This host is blocked for this session. Press Allow beside its name, then Reload.");
  } else if (want === "out") {
    hint.append(fingered() ? "Tap the page to click and type. " + FINGERS : "Click the page, or tab to it, to type in it.");
  }
}

function left(by) {
  const ms = Math.max(0, by - Date.now());
  return `${String(Math.floor(ms / 60000)).padStart(2, "0")}:${String(Math.floor(ms / 1000) % 60).padStart(2, "0")}`;
}
// How long the agent will still wait, when it set a limit: figures beside the request,
// and a line under the picture that shortens as the time goes.
function drawLeft(s) {
  const by = online && s.holder !== "human" && s.ask ? s.askBy : 0;
  $("clock").hidden = $("left").hidden = $("drain").hidden = !by;
  document.body.toggleAttribute("data-late", Boolean(by) && by - Date.now() < 60000);
  if (!by) return;
  setText($("clock"), left(by));
  const whole = by - (s.asked || by);
  $("drain").style.width = whole > 0 ? `${Math.max(0, (by - Date.now()) / whole * 100)}%` : "0";
  setText($("left"), "If you do not answer by then, the agent is told so.");
}
setInterval(() => { const s = current(); if (s) drawLeft(s); if (sessions.some((x) => x.askBy)) drawRail(); }, 1000);

/* ---------- log ---------- */

const refused = (s) => [...(blocked.get(s.id)?.values() || [])];

function drawBlocked(s) {
  const hosts = refused(s);
  $("blocked").hidden = hosts.length < 2; // one is answered on the desk
  keyed($("hosts"), hosts, (h) => {
    const li = el("li", "host");
    const what = el("div");
    what.append(el("span", "host-name", h.id), el("span", "host-why"));
    const b = el("button", "btn", "Allow");
    b.type = "button";
    b.setAttribute("aria-label", `Allow ${h.id}`);
    b.addEventListener("click", async () => {
      b.disabled = true;
      const ok = await send({ session: picked, do: "allow", host: h.id, why: h.reason });
      b.disabled = false;
      if (!ok) return;
      say(`Allowed ${h.id}`);
      $("lines").focus();
    });
    li.append(what, b);
    return li;
  }, (li, h) => {
    li.querySelector("button").disabled = !online;
    setText(li.querySelector(".host-why"), `${h.why}, ${clock(h.t)}`);
  });
}

$("take-small").addEventListener("click", () => send({ session: picked, do: "take" }));
$("allow-here").addEventListener("click", async () => {
  const b = $("allow-here");
  b.disabled = true;
  const ok = await send({ session: picked, do: "allow", host: b.dataset.host, why: b.dataset.why });
  b.disabled = false;
  if (ok) say(`Allowed ${b.dataset.host}`);
});

let kept = [];
function drawKept(s) {
  const site = hostOf(activeTab(s)?.url || "").replace(/^www\./, "");
  const can = mine() && site && site !== "about:blank";
  $("kept").hidden = !kept.length;
  keyed($("signins"), kept.map((k) => ({ ...k, id: k.host })), (k) => {
    const li = el("li", "host");
    const what = el("div");
    what.append(el("span", "host-name", k.host), el("span", "host-why"));
    const b = el("button", "btn", "Forget");
    b.type = "button";
    b.setAttribute("aria-label", `Forget the sign-in for ${k.host}`);
    b.addEventListener("click", async () => {
      if (!await send({ session: picked, do: "forget", host: k.host })) return;
      say(`Forgot ${k.host}`);
      $("lines").focus();
    });
    li.append(what, b);
    return li;
  }, (li, k) => {
    li.querySelector("button").disabled = !online;
    const until = new Date(k.kept + 30 * 864e5).toLocaleDateString("en-GB", { day: "numeric", month: "long" });
    setText(li.querySelector(".host-why"), `Until ${until}`);
  });
  $("keep").hidden = !can;
  $("keep").dataset.site = site;
  const verb = kept.some((k) => k.host === site) ? "Update" : "Keep";
  setText($("keep"), keepArmed ? `${verb} it: any agent here may use it for 30 days` : `${verb} the sign-in for ${site}`);
  $("keep").classList.toggle("btn-armed", Boolean(keepArmed));
}
let keepArmed = 0;
$("keep").addEventListener("click", async () => {
  const site = $("keep").dataset.site;
  if (!keepArmed) {
    keepArmed = setTimeout(() => { keepArmed = 0; draw(); }, 8000);
    draw();
    say(`Any agent on this machine may use the sign-in for ${site} for 30 days. Press again to keep it.`);
    return;
  }
  clearTimeout(keepArmed);
  keepArmed = 0;
  $("keep").disabled = true;
  if (await send({ session: picked, do: "keep", host: site })) say("Kept.");
  $("keep").disabled = false;
  draw();
});

function lineText(l) {
  if (l.kind !== "blocked" || !l.host || l.text.includes(l.host)) return l.text || l.host || "";
  return `${l.text} ${l.host}`.trim();
}

function lineNode(l) {
  const li = el("li", "line");
  li.dataset.kind = l.kind;
  let end = "";
  if (l.kind === "blocked") end = "blocked";
  else if (l.ok === false) { end = "failed"; li.dataset.bad = ""; }
  else if (l.kind === "verb" && l.ms !== undefined) end = `${l.ms} ms`;
  li.append(el("span", "line-t", clock(l.t)),
    el("span", "line-text", lineText(l)), el("span", "line-end", end));
  return li;
}

function drawLines() {
  const list = $("lines");
  list.replaceChildren(...(logs.get(picked) || []).map(lineNode));
  list.scrollTop = list.scrollHeight;
}

function addLine(l) {
  let lines = logs.get(l.session);
  if (!lines) logs.set(l.session, (lines = []));
  // A reconnect replays the last lines.
  if (lines.length && l.n <= lines[lines.length - 1].n) return;
  lines.push(l);
  if (l.kind === "blocked" && l.host) {
    if (!blocked.has(l.session)) blocked.set(l.session, new Map());
    const hosts = blocked.get(l.session);
    // Why it was refused decides whether to allow it: an address inside your own
    // network is another matter than a name left off the list.
    const why = l.text.startsWith(l.host + ": ") ? l.text.slice(l.host.length + 2) : l.text;
    hosts.delete(l.host); // newest last, so the cut below drops the oldest
    hosts.set(l.host, { id: l.host, reason: why, why: why.charAt(0).toUpperCase() + why.slice(1), t: l.t });
    if (hosts.size > KEEP) hosts.delete(hosts.keys().next().value);
  }
  if (l.kind === "verb" && heard) {
    const a = $("sessions").querySelector(`[data-key="${CSS.escape(l.session)}"] .feed`);
    a?.toggleAttribute("data-flash", true);
    setTimeout(() => a?.removeAttribute("data-flash"), 300);
  }
  if (l.kind === "blocked" && heard && l.t > opened) {
    say(`${l.session}: blocked ${l.host}`);
    if (l.session !== picked) drawRail();
  }
  // Allowed for the reason it was refused; a host refused again is listed again.
  if (l.kind === "human" && l.host) blocked.get(l.session)?.delete(l.host);
  const cut = lines.length > KEEP;
  if (cut) lines.shift();
  if (l.session !== picked) return;
  const list = $("lines");
  const atEnd = list.scrollHeight - list.scrollTop - list.clientHeight < 40;
  list.append(lineNode(l));
  if (cut) list.firstChild.remove();
  if (atEnd) list.scrollTop = list.scrollHeight;
  const s = current();
  if (l.host && s) {
    drawBlocked(s);
    drawRail();
    drawHint();
  }
}

/* ---------- frames ---------- */

const frames = { source: null, session: "", waiting: true, w: 0, h: 0, retry: 0 };

function watchFrames() {
  const want = online && current() && !document.hidden ? picked : ""; // nobody sees a tab in the background
  if (frames.session === want) return;
  frames.source?.close();
  clearTimeout(frames.retry);
  if (want && want !== frames.shown) {
    frames.waiting = true;
    $("shot").hidden = true;
  }
  frames.session = want;
  if (!want) return;
  frames.shown = want;
  const source = new EventSource("ui/frames?session=" + encodeURIComponent(want));
  frames.source = source;
  source.addEventListener("frame", (e) => {
    const f = JSON.parse(e.data);
    if (!(f.w > 0 && f.h > 0)) return;
    if (f.w !== frames.w || f.h !== frames.h) {
      frames.w = f.w;
      frames.h = f.h;
      document.body.style.setProperty("--ratio", String(f.w / f.h));
    }
    $("shot").src = "data:image/jpeg;base64," + f.jpg;
    if (frames.waiting) {
      frames.waiting = false;
      $("shot").hidden = false;
      draw();
    }
  });
  source.addEventListener("error", () => {
    // The browser retries a dropped stream itself; a refused one it closes for good.
    if (source.readyState !== EventSource.CLOSED) return;
    frames.retry = setTimeout(() => { frames.session = ""; watchFrames(); }, 2000);
  });
}

/* ---------- state ---------- */

function pick(id) {
  if (picked !== id) {
    releaseKeys();
    letGo();
    commenting(false);
  }
  picked = id;
  setText($("error"), "");
  endConfirm(false);
  drawLines();
  moved = tail = true;
  delete $("url").dataset.typed;
  history.replaceState(null, "", id ? "#" + encodeURIComponent(id) : location.pathname);
}

function onState(next) {
  const before = new Map(sessions.map((s) => [s.id, s]));
  const had = current();
  sessions = next.sessions;
  kept = next.kept;
  heard = online = true;
  for (const id of logs.keys()) {
    if (sessions.some((s) => s.id === id)) continue;
    logs.delete(id);
    blocked.delete(id);
  }

  const news = [];
  if (!current()) pick((sessions.find((s) => s.ask) || sessions[0])?.id || "");
  if (had && had.id !== picked) {
    const now = current();
    const gone = `${had.name || had.id} ended.`;
    if (now) setText($("error"), `${gone} This is ${now.name || now.id}.`); // an alert, so it is announced
    else news.push(gone);
  }
  for (const s of sessions) {
    const was = before.get(s.id);
    if (s.ask && s.ask !== was?.ask) news.push(`${s.name || s.id}: the agent asks. ${s.ask}`);
    if (s.id === picked && was && was.holder !== s.holder) {
      news.push(s.holder === "human" ? "You are driving." : "Agent is driving.");
    }
  }
  if (news.length) say(news.join(" "));
  watchFrames();
  draw();
}

function connect() {
  const source = new EventSource("ui/events");
  source.addEventListener("state", (e) => onState(JSON.parse(e.data)));
  source.addEventListener("log", (e) => addLine(JSON.parse(e.data)));
  source.addEventListener("bye", () => { source.close(); finish(); });
  source.addEventListener("error", () => {
    // Closed rather than retried means something answered and refused: a new host,
    // which does not know this page.
    if (source.readyState === EventSource.CLOSED) return finish();
    lost();
  });
  for (const kind of ["state", "log", "beat"]) source.addEventListener(kind, () => { lastHeard = Date.now(); });
  source.addEventListener("beat", () => {
    if (online || closed || !heard) return;
    online = true;
    watchFrames();
    draw();
  });
}

function lost() {
  if (online) say("The host is not answering. Retrying.");
  online = false;
  setText($("error"), "");
  heard = true;
  watchFrames();
  draw();
}

// A host that hangs keeps its connection, so no error comes: only its beat, every five
// seconds, stops. Without this the page would go on saying who drives.
let lastHeard = Date.now();
setInterval(() => { if (online && Date.now() - lastHeard > 12000) lost(); }, 1000);

function finish() {
  window.close(); // what follows is for a browser that will not
  closed = heard = true;
  online = false;
  sessions = [];
  say("This console has closed. Run handwheel console to open the new one.");
  watchFrames();
  draw();
}

/* ---------- taking the wheel ---------- */

$("take").addEventListener("click", async () => {
  if (document.body.hasAttribute("data-allowing")) return $("allow-here").click();
  const taking = current()?.holder !== "human";
  releaseKeys();
  await send({ session: picked, do: taking ? "take" : "handback", text: taking ? "" : $("note").value });
});

function endConfirm(open) {
  $("confirm").hidden = !open;
  document.querySelector(".minor").hidden = open;
  $("take").disabled = open || !online;
}
$("end").addEventListener("click", () => {
  const s = current();
  setText($("confirm-text"), `End ${s.name || s.id}? Its tabs are closed.`);
  endConfirm(true); $("end-no").focus();
});
$("end-no").addEventListener("click", () => { endConfirm(false); $("end").focus(); });
$("end-yes").addEventListener("click", async () => {
  if (await send({ session: picked, do: "end" })) $("band").focus();
  endConfirm(false);
});
$("confirm").addEventListener("keydown", (e) => { if (e.key === "Escape") $("end-no").click(); });

$("nav").addEventListener("click", (e) => {
  const to = e.target.dataset.nav;
  if (to) send({ session: picked, do: "nav", to });
});
$("bar").addEventListener("submit", (e) => {
  e.preventDefault();
  const typed = $("url").value.trim();
  if (!mine() || !typed) return;
  const local = /^(localhost|127\.|\[::1\])/i.test(typed);
  const to = /^[a-z][a-z0-9+.-]*:\/\//i.test(typed) ? typed : (local ? "http://" : "https://") + typed;
  const bad = /\s/.test(typed) || !URL.canParse(to);
  $("url").setAttribute("aria-invalid", String(bad));
  if (bad) {
    setText($("error"), "That is not a web address. Type one such as example.com.");
    return;
  }
  delete $("url").dataset.typed; // it may show where the page goes, though it keeps the focus
  send({ session: picked, do: "nav", to });
});
$("url").addEventListener("input", () => { $("url").dataset.typed = "1"; });
$("url").addEventListener("blur", () => {
  if (!$("url").dataset.typed || $("url").getAttribute("aria-invalid") === "true") return;
  delete $("url").dataset.typed;
  draw();
});

/* ---------- a comment for the agent ---------- */

// A part as a person calls it: the host names it by tag and the page's own words, which
// stay as the page wrote them.
const PARTS = { a: "link", button: "button", input: "field", textarea: "text box", select: "list", img: "image", fieldset: "group", form: "form", label: "label", h1: "heading", h2: "heading", h3: "heading", li: "item", p: "paragraph", td: "cell", th: "column head" };
function partName(name) {
  const m = /^<([a-z0-9-]+)[^>]*>\s*(.*)$/is.exec(name || "");
  if (!m) return name;
  return `the ${PARTS[m[1].toLowerCase()] || m[1].toLowerCase()}${m[2] ? ` ${m[2]}` : ""}`;
}
// The part of the page it is about, or nothing for the page as a whole.
let about = null;
function drawAbout() {
  setText($("comment-about"), about ? `About ${partName(about.name)}` : "About the page as a whole");
  $("point").replaceChildren();
  if (!about) return;
  // on the picture's edges, level with the part: a mark inside could be the page's own
  const x = el("span", "pin-x");
  x.style.left = `${about.x / frames.w * 100}%`;
  const y = el("span", "pin-y");
  y.style.top = `${about.y / frames.h * 100}%`;
  $("point").append(x, y);
}
function commenting(open) {
  if (open) {
    releaseKeys();
    letGo(); // a part is pointed at on the whole picture
  }
  about = null;
  drawAbout();
  $("comment-form").hidden = $("point").hidden = !open;
  draw();
  $("comment").setAttribute("aria-expanded", String(open));
  if (!open) $("comment-text").value = "";
}
$("comment").addEventListener("click", () => {
  const open = $("comment-form").hidden;
  commenting(open);
  if (open) $("comment-text").focus();
});
$("comment-no").addEventListener("click", () => { commenting(false); $("comment").focus(); });
$("comment-form").addEventListener("keydown", (e) => { if (e.key === "Escape") $("comment-no").click(); });
$("point").addEventListener("click", async (e) => {
  const r = $("point").getBoundingClientRect();
  const to = { x: (e.clientX - r.left) / r.width * frames.w, y: (e.clientY - r.top) / r.height * frames.h };
  const on = picked;
  setText($("error"), "");
  const got = await ask({ session: on, do: "point", ...to });
  if (on !== picked || $("comment-form").hidden) return;
  if (got.error) setText($("error"), got.error);
  else {
    about = { ref: got.ref, name: got.name, ...to };
    drawAbout();
    say(`About ${got.name}`);
  }
  $("comment-text").focus();
});
$("comment-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const ok = await send({ session: picked, do: "comment", ref: about?.ref || "", name: about?.name || "", text: $("comment-text").value });
  if (!ok) return;
  say("The agent will read it with its next command.");
  commenting(false);
  $("comment").focus();
});

/* ---------- driving the page ---------- */

const keys = $("keys");
const held = new Map(); // code -> the key event sent down
const mods = (e) => (e.altKey ? MOD.Alt : 0) | (e.ctrlKey ? MOD.Control : 0) | (e.metaKey ? MOD.Meta : 0) | (e.shiftKey ? MOD.Shift : 0);

function at(e) {
  const r = keys.getBoundingClientRect();
  const clamp = (v, max) => Math.max(0, Math.min(max - 1, Math.round(v)));
  return { x: clamp((e.clientX - r.left) / r.width * frames.w, frames.w), y: clamp((e.clientY - r.top) / r.height * frames.h, frames.h) };
}
function drive(body) {
  if (mine()) send({ session: picked, ...body }, true);
}

// Fingers work as on any page: a tap clicks, one finger scrolls, one held still and then
// moved drags. Two enlarge the picture here and move it, which the page is not told.
const fingers = new Map(); // pointer id -> where it is
const touch = { does: "", from: null, hold: 0, gap: 0 };
const zoom = { by: 1, x: 0, y: 0, on: "" };
function zoomTo(by, x, y) {
  const { clientWidth: w, clientHeight: h } = $("frame");
  zoom.by = Math.max(1, Math.min(5, by));
  zoom.x = Math.min(0, Math.max(w * (1 - zoom.by), x));
  zoom.y = Math.min(0, Math.max(h * (1 - zoom.by), y));
  const to = zoom.by === 1 ? "" : `translate(${zoom.x}px, ${zoom.y}px) scale(${zoom.by})`;
  $("shot").style.transform = keys.style.transform = to;
}
function finger(e, phase, count) {
  drive({ do: "mouse", phase, ...at(e), button: "left", clicks: count, mods: 0 });
}
// The middle of two fingers, from the picture's own corner, and how far apart they are.
function pair() {
  const [a, b] = fingers.values();
  const r = $("frame").getBoundingClientRect();
  return { x: (a.clientX + b.clientX) / 2 - r.left, y: (a.clientY + b.clientY) / 2 - r.top, gap: Math.max(1, Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY)) };
}
function fingerDown(e) {
  const now = { clientX: e.clientX, clientY: e.clientY };
  fingers.set(e.pointerId, now);
  clearTimeout(touch.hold);
  if (fingers.size === 1) {
    Object.assign(touch, { does: "tap", from: now });
    touch.hold = setTimeout(() => { touch.does = "drag"; finger(now, "down", 1); }, 450);
  } else {
    if (touch.does === "drag") finger(touch.from, "up", 1);
    touch.does = fingers.size === 2 ? "zoom" : "";
    if (touch.does) touch.from = pair();
  }
}
function fingerMove(e) {
  if (!fingers.has(e.pointerId)) return;
  const now = { clientX: e.clientX, clientY: e.clientY };
  fingers.set(e.pointerId, now);
  const from = touch.from;
  if (touch.does === "zoom") {
    const to = pair();
    const by = Math.max(1, Math.min(5, zoom.by * to.gap / from.gap));
    // what was under the fingers stays under them
    zoomTo(by, to.x - (from.x - zoom.x) * by / zoom.by, to.y - (from.y - zoom.y) * by / zoom.by);
    touch.from = to;
    return;
  }
  if (touch.does === "tap") {
    if (Math.hypot(now.clientX - from.clientX, now.clientY - from.clientY) < 8) return;
    clearTimeout(touch.hold);
    touch.does = "scroll";
  }
  if (touch.does === "scroll") {
    const a = at(from), b = at(now);
    if (a.x === b.x && a.y === b.y) return; // less than a pixel of the page: kept for the next move
    drive({ do: "wheel", ...b, dx: a.x - b.x, dy: a.y - b.y, mods: 0 });
  } else if (touch.does === "drag") finger(now, "move", 0);
  touch.from = now;
}
function fingerUp(e) {
  if (!fingers.delete(e.pointerId)) return;
  clearTimeout(touch.hold);
  if (touch.does === "drag") finger(e.type === "pointerup" ? e : touch.from, "up", 1);
  else if (touch.does === "tap" && e.type === "pointerup") {
    keys.focus({ preventScroll: true }); // or a phone shows no keyboard: after a tap the browser did not always do it
    const n = clicks(e);
    finger(e, "move", 0);
    finger(e, "down", n);
    finger(e, "up", n);
  }
  touch.does = ""; // the finger left after a pinch does nothing until it is lifted
}
function letGo() {
  if (touch.does === "drag") finger(touch.from, "up", 1);
  clearTimeout(touch.hold);
  fingers.clear();
  touch.does = "";
  if (zoom.by !== 1) zoomTo(1, 0, 0);
}

keys.addEventListener("pointerdown", (e) => {
  keys.setPointerCapture(e.pointerId);
  if (e.pointerType === "touch") return fingerDown(e);
  drive({ do: "mouse", phase: "down", ...at(e), button: BUTTONS[e.button] || "none", clicks: clicks(e), mods: mods(e) });
});
keys.addEventListener("pointermove", (e) => {
  if (e.pointerType === "touch") return fingerMove(e);
  const button = e.buttons & 1 ? "left" : e.buttons & 2 ? "right" : e.buttons & 4 ? "middle" : "none";
  drive({ do: "mouse", phase: "move", ...at(e), button, clicks: 0, mods: mods(e) });
});
for (const type of ["pointerup", "pointercancel"]) {
  keys.addEventListener(type, (e) => {
    if (e.pointerType === "touch") return fingerUp(e);
    drive({ do: "mouse", phase: "up", ...at(e), button: BUTTONS[e.button] || "left", clicks: press.count, mods: mods(e) });
  });
}
// A pointer event carries no click count, so double and triple clicks are counted here.
const press = { t: 0, x: 0, y: 0, count: 1 };
function clicks(e) {
  const again = e.timeStamp - press.t < 500 && Math.hypot(e.clientX - press.x, e.clientY - press.y) < 5;
  press.count = again ? Math.min(press.count + 1, 3) : 1;
  Object.assign(press, { t: e.timeStamp, x: e.clientX, y: e.clientY });
  return press.count;
}
keys.addEventListener("contextmenu", (e) => e.preventDefault());
keys.addEventListener("wheel", (e) => {
  e.preventDefault();
  const unit = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? frames.h : 1;
  drive({ do: "wheel", ...at(e), dx: e.deltaX * unit, dy: e.deltaY * unit, mods: mods(e) });
}, { passive: false });

// With Command held, only editing keys belong to the page; the rest (close, new tab,
// reload) stay with the browser the console is open in. Paste arrives as its own event.
const COMMAND_KEYS = new Set(["a", "b", "c", "i", "k", "u", "x", "z", "Enter", "Backspace", "ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown"]);

keys.addEventListener("keydown", (e) => {
  if (e.key === "Escape" && e.shiftKey) {
    e.preventDefault();
    releaseKeys();
    $("take").focus();
    return;
  }
  // Composition and phone keyboards report no usable key; their text arrives as input.
  if (e.isComposing || e.key === "Dead" || e.key === "Process" || e.key === "Unidentified") return;
  if (e.metaKey && e.key !== "Meta" && !COMMAND_KEYS.has(e.key.length === 1 ? e.key.toLowerCase() : e.key)) return;
  if (e.ctrlKey && !e.altKey && e.key.toLowerCase() === "v") return;
  e.preventDefault();
  const text = e.key === "Enter" ? "\r" : e.key.length === 1 && !e.metaKey && (!e.ctrlKey || e.altKey) ? e.key : "";
  const body = { do: "key", key: e.key, code: e.code, keyCode: e.keyCode };
  held.set(e.code, body);
  drive({ ...body, phase: "down", text, mods: mods(e) });
});
keys.addEventListener("keyup", (e) => {
  if (!held.delete(e.code)) return;
  e.preventDefault();
  drive({ do: "key", phase: "up", key: e.key, code: e.code, keyCode: e.keyCode, text: "", mods: mods(e) });
  // macOS sends no keyup for a key released while Command is down.
  if (e.key === "Meta") releaseKeys();
});
function releaseKeys() {
  for (const body of held.values()) drive({ ...body, phase: "up", text: "", mods: 0 });
  held.clear();
}
keys.addEventListener("paste", (e) => {
  e.preventDefault();
  const text = e.clipboardData.getData("text/plain");
  if (text) drive({ do: "text", text });
});
function typed() {
  if (keys.value) drive({ do: "text", text: keys.value });
  keys.value = "";
}
keys.addEventListener("input", (e) => {
  if (e.inputType === "deleteContentBackward") {
    const body = { do: "key", key: "Backspace", code: "Backspace", keyCode: 8, text: "", mods: 0 };
    drive({ ...body, phase: "down" });
    drive({ ...body, phase: "up" });
  } else if (!e.isComposing) typed();
});
keys.addEventListener("compositionend", typed);
keys.addEventListener("focus", drawHint);
keys.addEventListener("blur", () => { releaseKeys(); drawHint(); });

document.addEventListener("visibilitychange", watchFrames);


// H takes or hands back, J goes to the next session that needs you, C comments. Never
// while typing, and never while the keys go to the page.
addEventListener("keydown", (e) => {
  if (e.metaKey || e.ctrlKey || e.altKey || e.repeat) return;
  if (e.target.closest?.("input, textarea, select, [contenteditable]")) return;
  const k = e.key.toLowerCase();
  if (k === "h" && !$("take").disabled && !$("band").hidden) { e.preventDefault(); $("take").click(); }
  else if (k === "j" && !$("waiting").hidden) { e.preventDefault(); $("waiting").click(); }
  else if (k === "c" && !$("comment").disabled && !$("band").hidden) { e.preventDefault(); $("comment").click(); }
  else if (k === "a" && document.body.hasAttribute("data-allowing")) { e.preventDefault(); $("allow-here").click(); }
  else if (/^[1-9]$/.test(k) && sessions[+k - 1]) { e.preventDefault(); location.replace("#" + encodeURIComponent(sessions[+k - 1].id)); }
});

// In place, so the tab has no history of its own: a browser lets only such a tab
// close itself, which this one does when its host stops.
addEventListener("click", (e) => {
  const a = e.target.closest?.('a[href^="#"]');
  if (!a || a.classList.contains("skip") || e.metaKey || e.ctrlKey || e.shiftKey) return;
  e.preventDefault();
  location.replace(a.href);
});

addEventListener("hashchange", () => {
  const id = decodeURIComponent(location.hash.slice(1));
  if (!sessions.some((s) => s.id === id)) return;
  pick(id);
  watchFrames();
  draw();
});

connect();
// A still of each session's page, so the one that needs you is seen as well as read.
function thumbs() {
  if (document.hidden || !online) return;
  for (const a of $("sessions").querySelectorAll(".feed")) {
    const id = decodeURIComponent(a.hash.slice(1));
    a.querySelector("img").src = `ui/thumb?session=${encodeURIComponent(id)}&t=${Date.now()}`;
  }
}
setInterval(thumbs, 4000);
setTimeout(thumbs, 500);
setInterval(() => { if (sessions.some((s) => s.ask)) draw(); }, 30000); // the waits in the rail grow
