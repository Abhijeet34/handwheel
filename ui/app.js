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
// The console is often a tab behind others, so its icon says what the band would: a
// yellow disc asks for you, a full one is you driving, a ring is the agent.
const ICONS = {
  ask: '<circle cx="16" cy="16" r="13" fill="#ffdd00" stroke="#1a1917" stroke-width="4"/>',
  you: '<circle cx="16" cy="16" r="13" fill="#1a1917" stroke="#fcfbf8" stroke-width="3"/>',
  agent: '<circle cx="16" cy="16" r="11" fill="none" stroke="#85827a" stroke-width="5"/>',
};
function drawIcon(which) {
  const svg = which ? `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32">${ICONS[which]}</svg>` : "";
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

function holderWord(s) {
  if (!online) return "Not known";
  if (s.holder === "human") return "You are driving";
  if (s.ask) return "Waiting for you";
  const n = refused(s).length;
  if (n) return `${n} ${n === 1 ? "host" : "hosts"} blocked`;
  return s.busy ? "Agent, working" : "Agent, idle";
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

function drawRail() {
  keyed($("sessions"), sessions, () => {
    const li = el("li");
    const a = el("a", "hw-nav-item wheel-session");
    a.append(el("span"), el("span", "wheel-session-state"));
    li.append(a);
    return li;
  }, (li, s) => {
    const a = li.firstChild;
    a.href = "#" + encodeURIComponent(s.id);
    if (s.id === picked) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
    setText(a.children[0], s.name || s.id);
    a.children[0].title = s.name || s.id;
    setText(a.children[1], holderWord(s));
    a.children[1].toggleAttribute("data-asks", Boolean(s.ask) && s.holder !== "human");
  });
  const asks = sessions.filter((s) => s.ask && s.holder !== "human");
  if (moved && sessions.length) {
    moved = false;
    $("sessions").querySelector("[aria-current]")?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }
  setText($("waiting"), asks.length ? `${asks.length} waiting for you` : "");
  $("waiting").hidden = !asks.length;
  if (asks.length) $("waiting").href = "#" + encodeURIComponent((asks.find((s) => s.id !== picked) || asks[0]).id);
}

function aboutText(s) {
  const name = s.name || s.id;
  const where = s.mode === "headed" ? "in its own window" : "with no window of its own";
  if (s.holder === "human") return `${name}, ${where}. The agent waits until you hand back.`;
  if (s.ask && s.holder !== "human") return `${name}, ${where}. Waiting for you.`;
  if (s.busy) return `${name}, ${where}. Working now.`;
  return `${name}, ${where}. ${s.last ? "Idle since " + clock(s.last) + "." : "No command yet."}`;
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
  const sentence = !online ? "Connection lost" : human ? "You are driving" : s.ask ? "Agent is waiting for you" : "Agent is driving";
  const asking = sessions.filter((x) => x.ask && x.holder !== "human").length;
  document.title = `${asking ? `(${asking}) ` : ""}${sentence}: ${s.name || s.id}`;
  drawIcon(!online ? "" : asking ? "ask" : human ? "you" : "agent");
  setText($("holder"), sentence);
  setText($("about"), online ? aboutText(s) : `${human ? "You were" : "The agent was"} driving ${s.name || s.id}.`);
  setText($("take"), human ? "Hand it back" : "Take the wheel");
  $("take").disabled = $("end").disabled = $("end-yes").disabled = !online;
  $("ask").hidden = !s.ask;
  setText($("ask-text"), s.ask || "");

  drawDialog(s);

  const tab = activeTab(s);
  $("tabs").hidden = s.tabs.length < 2;
  keyed($("tabs"), s.tabs, (t) => {
    const b = el("button", "hw-tab wheel-tab");
    b.type = "button";
    b.addEventListener("click", () => send({ session: picked, do: "tab", tab: t.id }));
    return b;
  }, (b, t) => {
    const name = t.title || hostOf(t.url) || "New tab";
    setText(b, t.crashed ? `Crashed: ${name}` : name);
    b.title = t.url;
    b.setAttribute("aria-pressed", String(t === tab));
    b.disabled = !online;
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
  $("comment").disabled = !online || !tab || tab.crashed;
  drawHint();

  let cover = "";
  if (!tab) cover = "No page open yet.";
  else if (tab.crashed) cover = human ? "This tab crashed. Press Reload to start it again." : "This tab crashed. Take the wheel to reload it.";
  else if (frames.waiting) cover = "Waiting for the page's first picture.";
  setText($("cover"), cover);
  $("shot").alt = tab ? `Live picture of ${tab.title || tab.url}` : "";

  setText($("reach"), s.open
    ? `May reach any public host${s.allow.length ? `, and ${s.allow.join(", ")}` : ""}.`
    : s.allow.length ? `May reach only ${s.allow.join(", ")}.` : "May reach no host until you allow one.");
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
    hint.append("Your keys go to the page. ", el("kbd", "hw-kbd", "Shift"), " ", el("kbd", "hw-kbd", "Esc"), " brings them back here.");
  } else if (want === "barred") {
    hint.append("This host is blocked for this session. Press Allow beside its name, then Reload.");
  } else if (want === "out") {
    hint.append("Click the page, or tab to it, to type in it.");
  }
}

/* ---------- log ---------- */

const refused = (s) => [...(blocked.get(s.id)?.values() || [])];

function drawBlocked(s) {
  const hosts = refused(s);
  $("blocked").hidden = !hosts.length;
  keyed($("hosts"), hosts, (h) => {
    const li = el("li", "wheel-host");
    const what = el("div");
    what.append(el("span", "wheel-host-name", h.id), el("span", "wheel-host-why"));
    const b = el("button", "hw-btn", "Allow");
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
    setText(li.querySelector(".wheel-host-why"), `${h.why}, ${clock(h.t)}`);
  });
}

let kept = [];
function drawKept(s) {
  const site = hostOf(activeTab(s)?.url || "").replace(/^www\./, "");
  const can = mine() && site && site !== "about:blank";
  $("kept").hidden = !kept.length && !can;
  keyed($("signins"), kept.map((k) => ({ ...k, id: k.host })), (k) => {
    const li = el("li", "wheel-host wheel-host--kept");
    const what = el("div");
    what.append(el("span", "wheel-host-name", k.host), el("span", "wheel-host-why"));
    const b = el("button", "hw-btn", "Forget");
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
    setText(li.querySelector(".wheel-host-why"), `Until ${until}`);
  });
  $("keep").hidden = !can;
  $("keep").dataset.site = site;
  setText($("keep"), `${kept.some((k) => k.host === site) ? "Update" : "Keep"} the sign-in for ${site}`);
}
$("keep").addEventListener("click", async () => {
  $("keep").disabled = true;
  if (await send({ session: picked, do: "keep", host: $("keep").dataset.site })) say("Kept.");
  $("keep").disabled = false;
});

function lineText(l) {
  if (l.kind !== "blocked" || !l.host || l.text.includes(l.host)) return l.text || l.host || "";
  return `${l.text} ${l.host}`.trim();
}

function lineNode(l) {
  const li = el("li", "wheel-line");
  li.dataset.kind = l.kind;
  let end = "";
  if (l.kind === "blocked") end = "blocked";
  else if (l.ok === false) { end = "failed"; li.dataset.bad = ""; }
  else if (l.kind === "verb" && l.ms !== undefined) end = `${l.ms} ms`;
  li.append(el("span", "wheel-line-t", clock(l.t)),
    el("span", "wheel-line-text", lineText(l)), el("span", "wheel-line-end", end));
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
      $("frame").style.setProperty("--wheel-ratio", String(f.w / f.h));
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
    if (online) say("The host is not answering. Retrying.");
    online = false;
    setText($("error"), "");
    heard = true;
    watchFrames();
    draw();
  });
}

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
  const taking = current()?.holder !== "human";
  releaseKeys();
  await send({ session: picked, do: taking ? "take" : "handback" });
});

function endConfirm(open) {
  $("confirm").hidden = !open;
  $("take").hidden = $("end").hidden = open;
}
$("end").addEventListener("click", () => {
  const s = current();
  setText($("confirm-text"), `End ${s.name || s.id}? Its tabs and sign-ins are discarded.`);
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

// The part of the page it is about, or nothing for the page as a whole.
let about = null;
function drawAbout() {
  setText($("comment-about"), about ? `About ${about.name}` : "About the page");
  $("point").replaceChildren();
  if (!about) return;
  const pin = el("span", "wheel-pin");
  pin.style.left = `${about.x / frames.w * 100}%`;
  pin.style.top = `${about.y / frames.h * 100}%`;
  $("point").append(pin);
}
function commenting(open) {
  if (open) releaseKeys();
  about = null;
  drawAbout();
  $("comment-form").hidden = $("point").hidden = !open;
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

keys.addEventListener("pointerdown", (e) => {
  keys.setPointerCapture(e.pointerId);
  drive({ do: "mouse", phase: "down", ...at(e), button: BUTTONS[e.button] || "none", clicks: clicks(e), mods: mods(e) });
});
keys.addEventListener("pointermove", (e) => {
  const button = e.buttons & 1 ? "left" : e.buttons & 2 ? "right" : e.buttons & 4 ? "middle" : "none";
  drive({ do: "mouse", phase: "move", ...at(e), button, clicks: 0, mods: mods(e) });
});
for (const type of ["pointerup", "pointercancel"]) {
  keys.addEventListener(type, (e) => {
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

// In place, so the tab has no history of its own: a browser lets only such a tab
// close itself, which this one does when its host stops.
addEventListener("click", (e) => {
  const a = e.target.closest?.('a[href^="#"]');
  if (!a || a.classList.contains("wheel-skip") || e.metaKey || e.ctrlKey || e.shiftKey) return;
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
