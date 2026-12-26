// The workspace: one open project, its agents on the left, its preview on the
// right. The address after # says which one, so that Back and Reload work.
"use strict";

const KINDS = { claude: "Claude", deepseek: "Claude · DeepSeek", shell: "Shell" };
const THERE = { claude: "Claude", shell: "Shell" }; // on another machine. DeepSeek's key stays on this PC.
const AGENT = { asking: "has a question for you", waiting: "is done: it's your turn", working: "is working" };
const doing = (who, agent) => (AGENT[agent] ? `${who} ${AGENT[agent]}` : "Open");
const notes = new Map(); // what to say instead of a project's workspace: { text, wait }
let access = {}; // by project: the machines that its agents may use
let work = new Map(), changes = 0, here = null, mine = false, tab = "claude", misses = 0; // misses: how often in a row the open preview gave no answer

const wanted = () => { try { return decodeURIComponent(location.hash.slice(1)); } catch { return ""; } };
const path = (n) => `/api/work/${encodeURIComponent(n)}`;

// Only a click or a key in this page opens a project. A link from another site
// can lead here too; then there is a button first.
let asked = performance.getEntriesByType("navigation")[0]?.type === "reload" ? wanted() : null;
function go(n) {
  if (n && n === here) return mine && work.has(n) ? undefined : open(n);
  asked = n;
  location.hash = n ? encodeURIComponent(n) : "";
}

// The second Claude of a project is "claude-2". On another machine it has that
// machine's name.
function label(id) {
  const all = tabs(work.get(here)), t = all.find((x) => x.id === id);
  if (t?.machine) {
    const n = all.filter((x) => x.machine === t.machine && x.kind === t.kind).indexOf(t);
    return (t.kind === "shell" ? "" : `${THERE[t.kind]} · `) + t.machine + (n ? ` ${n + 1}` : "");
  }
  const [kind, n] = (id ?? "").split("-");
  return !(kind in KINDS) ? "" : n ? `${KINDS[kind].split(" · ").at(-1)} ${n}` : KINDS[kind];
}
const tabs = (s) => s?.tabs ?? Object.keys(KINDS).map((id) => ({ id }));
const working = (s) => tabs(s).filter((t) => t.agent === "working").map((t) => t.id);

const frame = (src, title) => el("iframe", { src, title });

/* What is open: asked again and again. Less often while nobody looks, but the
   title still says how many agents are waiting. */

let silent = 0; // how often in a row there was no answer
async function poll() {
  clearTimeout(poll.timer);
  const before = changes;
  let answered = false;
  try {
    const look = here && !document.hidden && document.hasFocus(); // then a note on the desktop isn't needed
    const all = await api("GET", `/api/work${look ? `?look=${encodeURIComponent(here)}` : ""}`);
    answered = true;
    if (before === changes) { // otherwise this is from before something was opened or stopped
      const was = working(work.get(here));
      work = new Map(all.map((s) => [s.name, s]));
      if (was.some((id) => !working(work.get(here)).includes(id))) finished();
      gone();
      misses = work.get(here)?.up ? 0 : misses + 1;
      if (here) drawWork();
      const n = all.filter((s) => ["asking", "waiting"].includes(s.agent) && (document.hidden || s.name !== here)).length;
      document.title = (n ? `(${n}) ` : "") + (here ? `${here} · abgen` : "abgen");
      dots();
    }
  } catch (err) { answered ||= !!err.status; }
  silent = answered ? 0 : silent + 1;
  $("#lost").hidden = silent < 2; // once is nothing: abgen may just be updated
  clearTimeout(poll.timer);
  poll.timer = setTimeout(poll, document.hidden ? 10000 : 3000);
}

// Claude is done, so the preview shows what is new. Whoever is typing in it
// isn't interrupted: then the button lights up.
function finished() {
  refresh(here); // it may have committed something
  if ($("#page").contains(document.activeElement)) $("#reload").classList.add("fresh");
  else reload(...frames());
}

function sign(who, agent) {
  queueMicrotask(inStep); // it is on the page by then, and not yet seen
  return el("i", { className: `dot ${agent ?? ""}`, title: doing(who, agent), ariaLabel: doing(who, agent), role: "img" });
}
// Signs are drawn anew every few seconds. All rings turn by the page's clock, so
// that a new one goes on where the last one was.
function inStep() {
  for (const a of document.getAnimations()) if (a.animationName === "turn") a.startTime = 0;
}
const dot = (n) => (work.has(n) ? sign("An agent", work.get(n).agent) : null);

function dots() {
  for (const tr of $("tbody").rows) {
    tr.querySelector(".dot")?.remove();
    const d = dot(name(tr.entry));
    if (d) tr.cells[0].append(d);
  }
  if (chosen && openness(name(chosen)) !== told) details(false);
}

const redraw = () => (here ? drawWork() : dots());

/* Going in and out */

function enter() {
  const n = wanted(), e = entries.find((x) => name(x) === n), next = e ? n : null;
  if (next === here) return;
  here = next;
  mine = false;
  document.body.classList.toggle("working", !!here);
  for (const s of ["#list", "#info", "#filters", "#bar", "#hints"]) $(s).hidden = !!here;
  for (const s of ["#work", "#rail", "#workbar", "#workhints"]) $(s).hidden = !here;
  clear();
  if (!here) {
    render();
    row()?.focus();
  } else {
    chosen = e;
    if (!notes.get(n)?.wait) notes.delete(n);
    if (asked === n) open(n);
    drawWork();
    refresh(n);
    follow(n);
  }
  asked = null;
  poll();
}

function clear() {
  $("#term").replaceChildren();
  clearPreview();
}

// change opens or stops a project. By the time it's done, another one may be here.
async function change(n, method, doing, failed) {
  notes.set(n, { text: doing, wait: true });
  redraw();
  try {
    const s = await api(method, path(n));
    notes.delete(n);
    return s;
  } catch (err) {
    notes.set(n, { text: `${failed}: ${err.message}` });
  } finally {
    changes++;
  }
}

async function open(n) {
  const opening = change(n, "POST", "Opening…", "It can't be opened"), note = notes.get(n);
  progress(() => notes.get(n) === note, "Getting the programs that projects need", "about 5 GB of the disk", (text) => {
    note.text = text ?? "Opening…";
    redraw();
  });
  const s = await opening;
  if (s) work.set(n, s);
  if (here !== n) return;
  if (s) {
    clear();
    mine = true;
    pick("claude");
  }
  drawWork();
  poll();
}

// progress says how far the image of a container is, while something waits that
// may need one.
async function progress(still, what, more, tell) {
  for (let last; still(); await new Promise((ok) => setTimeout(ok, 1500))) {
    const { step, of } = await api("GET", "/api/image").catch(() => ({}));
    const text = of ? `${what}: step ${step} of ${of}. This happens the first time and after some updates, and takes several minutes and ${more}.` : undefined;
    if (still() && text !== last) tell(last = text);
  }
}

async function stop(n) {
  if (await change(n, "DELETE", "Stopping…", "It can't be stopped")) {
    work.delete(n);
    if (here === n) return go("");
  }
  redraw();
}

/* Tabs */

async function add(kind, machine) {
  const n = here;
  if (work.get(n).old && !machine) return warn(`${n} was opened before abgen was updated. Stop it and open it again to get more tabs. Claude goes on where it was.`);
  try {
    const { id } = await api("POST", `${path(n)}/tabs`, { kind, machine }), s = work.get(n);
    changes++;
    if (s && !tabs(s).some((t) => t.id === id)) { // beside those of its kind, as the server has them
      const last = tabs(s).findLastIndex((t) => t.id.split("-")[0] === id.split("-")[0]);
      s.tabs = tabs(s).toSpliced(last < 0 ? tabs(s).length : last + 1, 0, { id, ...(machine && { machine, kind }) });
    }
    if (here === n) pick(id);
    poll();
  } catch (err) {
    warn(`There is no new tab: ${err.message}`);
  }
}

async function closeTab(id) {
  const n = here, s = work.get(n), was = label(id);
  s.tabs = tabs(s).filter((t) => t.id !== id);
  changes++;
  gone(id);
  try {
    const { note } = await api("DELETE", `${path(n)}/${id}`);
    if (note) warn(note, 20);
  } catch (err) {
    warn(`${was} can't be closed: ${err.message}`);
  }
  changes++;
  poll();
}

// gone takes away what belongs to closed tabs. Another window may have closed
// them, or their program did.
function gone() {
  const s = work.get(here);
  if (!s || !mine) return;
  const left = tabs(s).map((t) => t.id);
  for (const f of [...$("#term").children]) if (!left.includes(f.tab)) f.remove();
  if (!left.includes(tab)) pick(left.filter((id) => id < tab && id.startsWith(tab.split("-")[0])).at(-1) ?? left[0]);
  else drawWork();
}

function warn(text, seconds = 8) {
  $("#problem").textContent = text;
  $("#problem").hidden = false;
  clearTimeout(warn.timer);
  warn.timer = setTimeout(() => { $("#problem").hidden = true; }, seconds * 1000);
}

// pick shows a tab. Those shown before stay as they are, out of sight.
function pick(t) {
  tab = t;
  let f = [...$("#term").children].find((x) => x.tab === t);
  if (!f) {
    const s = work.get(here), { machine, kind = t.split("-")[0] } = tabs(s).find((x) => x.id === t) ?? {};
    f = Object.assign(frame(`terminal.html?${new URLSearchParams({ name: here, tab: t, kind, ...(machine && { machine }), ...(s?.old && !machine && { old: 1 }) })}`, label(t)), { tab: t });
    f.addEventListener("load", () => { if (tab === t && !kinds.matches(":popover-open")) f.contentWindow.focus(); });
    $("#term").append(f);
  }
  for (const x of $("#term").children) x.hidden = x !== f;
  drawWork();
  if ($("#page").contains(document.activeElement)) return; // somebody types in the preview
  f.focus();
  f.contentWindow?.focus();
}

/* Drawing */

function drawTabs(s) {
  const all = tabs(s), now = JSON.stringify([here, tab, all]);
  if (now === drawTabs.last) return;
  drawTabs.last = now;
  const inside = $("#tabs").contains(document.activeElement);
  $("#tabs").replaceChildren(...all.map(({ id, agent, kind = id.split("-")[0] }) => {
    const more = id.includes("-"), who = label(id).replace(KINDS.deepseek, "DeepSeek");
    return el("span", { className: "tab", role: "presentation", onauxclick: (ev) => { if (more && ev.button === 1) closeTab(id); } },
      el("button", { type: "button", role: "tab", ariaSelected: String(id === tab), onclick: () => pick(id) }, label(id),
        agent ? sign(who, agent) : null),
      more ? el("button", { type: "button", className: "close", textContent: "×", ariaLabel: `Close ${label(id)}`, title: kind === "shell" ? "Close" : "Close. Its conversation is kept.", onclick: () => closeTab(id) }) : null);
  }));
  const on = $("#tabs [aria-selected='true']");
  on?.scrollIntoView({ block: "nearest", inline: "nearest" });
  if (inside) on?.focus();
}

/* The menu of new tabs. Machines come in when it is open: only then are ssh's
   settings read. */

const kinds = $("#kinds");
const item = (text, onclick, mark) => el("button", { type: "button", role: "menuitem", onclick }, el("b", { textContent: text }), mark ? el("i", { textContent: mark, ariaHidden: "true" }) : null);
const pickItem = (text, f) => item(text, () => { kinds.hidePopover(); f(); });
const heading = (text) => el("p", { textContent: text });

function place() {
  const at = $("#more").getBoundingClientRect();
  kinds.style.top = `${at.bottom + 2}px`;
  kinds.style.left = `${Math.max(8, Math.min(at.left, innerWidth - kinds.offsetWidth - 8))}px`;
}
function fill(...items) {
  kinds.replaceChildren(...items.filter(Boolean));
  place();
  kinds.querySelector("button").focus();
}

async function mainMenu() {
  const wait = heading("Looking for machines…");
  fill(...Object.entries(KINDS).map(([kind, text]) => pickItem(text, () => add(kind))), wait);
  let more;
  try {
    const { machines } = await api("GET", "/api/machines");
    more = [heading("On another machine"), ...machines.map((m) => item(m.name, () => machineMenu(m), "›"))];
  } catch (err) {
    more = [heading(`The machines can't be read: ${err.message}`)];
  }
  if (!wait.isConnected) return; // closed, or further in by now
  wait.replaceWith(...more, pickItem("Another machine…", newMachine));
  place();
}

function machineMenu(m) {
  const others = Object.keys(access).filter((p) => p !== here && access[p].some((a) => a.machine === m.name)).sort();
  const n = here, given = (access[n] ?? []).find((a) => a.machine === m.name);
  const back = item(`‹ ${m.name}`, mainMenu);
  back.ariaLabel = `${m.name}: back to the menu`;
  fill(back, heading("A tab that runs there"),
    ...Object.entries(THERE).map(([kind, text]) => pickItem(text, () => add(kind, m.name))),
    heading(given?.left ? `${n}'s old key is still there` : given ? `${n}'s agents may use it` : `${n}'s agents can't use it`),
    given ? pickItem("Take that back", () => revoke(n, m.name)) : pickItem("Let them use it…", () => ask(n, m.name)),
    others.length ? heading("Others with a key for it") : null,
    ...others.map((p) => pickItem(`Take it back from ${p}`, () => revoke(p, m.name))),
    m.own ? heading("Added by you") : null,
    m.own ? pickItem("Remove it from this menu", () => forget(m.name)) : null);
}

kinds.addEventListener("toggle", (ev) => { if (ev.newState === "open") mainMenu(); });
kinds.addEventListener("keydown", (ev) => {
  const step = { ArrowDown: 1, ArrowUp: -1 }[ev.key], all = [...kinds.querySelectorAll("button")];
  if (step) all.at((all.indexOf(document.activeElement) + step) % all.length).focus();
  if (step) ev.preventDefault();
  ev.stopPropagation(); // Escape closes the menu, not the project
});
addEventListener("blur", () => kinds.hidePopover()); // a click in a terminal

/* Other machines */

function newMachine() {
  $("#machine form").reset();
  $("#machine-error").hidden = true;
  $("#machine").showModal();
}
$("#machine form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const typed = $("#machine form").machine.value.trim().replace(/^ssh\s+/, "");
  const wrong = !typed ? "Write its name or address." : /^([\w][\w.-]*@)?[\w][\w.-]*(:\d{1,5})?$/.test(typed) ? "" : "Write it as in ann@192.168.1.20 or ann@example.org:2222.";
  $("#machine-error").textContent = wrong;
  $("#machine-error").hidden = !wrong;
  if (wrong) return;
  $("#machine").close();
  add("shell", typed);
});

async function forget(machine) {
  try {
    await api("DELETE", `/api/machines/${encodeURIComponent(machine)}`);
  } catch (err) {
    warn(`${machine} stays in the menu: ${err.message}`);
  }
}

const accessPath = (n, machine) => `/api/access/${encodeURIComponent(n)}/${encodeURIComponent(machine)}`;
async function loadAccess() {
  try {
    access = await api("GET", "/api/access");
  } catch (err) { // the list says so when the panel is gone
    if (err.status) warn(`It isn't known which projects may use other machines: ${err.message}`, 30);
  }
  redraw();
}

// ask is the owner's yes to letting a project's agents use a machine.
let asking = null;
function ask(n, machine) {
  asking = { n, machine };
  $("#access-title").textContent = `Let ${n} use ${machine}?`;
  $("#access-what").textContent = `The agents and everything else in ${n}'s container can then do on ${machine} whatever your login there can.`;
  $("#access-error").hidden = true;
  $("#access").showModal();
}
$("#access form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const { n, machine } = asking, go = $("#access .go"), cancel = $("#access .cancel");
  $("#access-error").hidden = true;
  go.disabled = cancel.disabled = true; // it can't be left halfway
  go.textContent = "Trying it…";
  try {
    await api("PUT", accessPath(n, machine));
    $("#access").close();
    tell(`${n}'s agents can now use ssh ${machine.replace(/^.*@/, "").replace(/:\d+$/, "")}. One that runs already doesn't know it yet: tell it.`);
  } catch (err) {
    $("#access-error").textContent = err.message;
    $("#access-error").hidden = false;
  }
  go.disabled = cancel.disabled = false;
  go.textContent = "Allow";
  loadAccess();
});
$("#access").addEventListener("cancel", (ev) => { if ($("#access .go").disabled) ev.preventDefault(); }); // Escape

// drop is for a machine that will never answer again.
async function drop(n, machine) {
  try {
    await api("DELETE", `${accessPath(n, machine)}?only=list`);
  } catch (err) {
    warn(err.message);
  }
  loadAccess();
}

async function revoke(n, machine) {
  tell(`Taking the key off ${machine}…`, 30);
  try {
    const { note } = await api("DELETE", accessPath(n, machine));
    $("#note").hidden = true;
    if (note) warn(note, 60);
    else tell(`${n} can't use ${machine} any more.`);
  } catch (err) {
    $("#note").hidden = true;
    warn(`That didn't work: ${err.message}`, 20);
  }
  loadAccess();
}

function tell(text, seconds = 12) {
  $("#note").textContent = text;
  $("#note").hidden = false;
  clearTimeout(tell.timer);
  tell.timer = setTimeout(() => { $("#note").hidden = true; }, seconds * 1000);
}
loadAccess();

function drawWork() {
  if (!here) return;
  const e = entries.find((x) => name(x) === here), s = work.get(here), note = notes.get(here), ready = s && mine && !note;
  const names = (left) => (access[here] ?? []).filter((a) => !a.left === !left).map((a) => a.machine).join(", ");
  const uses = [names(false) && `may use ${names(false)}`, names(true) && `its old key is still on ${names(true)}`].filter(Boolean).join(" · ");
  $("#where").replaceChildren(el("b", { textContent: here }), site(e) ?? "", uses ? el("span", { id: "uses", textContent: uses, title: "Take that back with + or in the project's details." }) : "");
  $("#stop").disabled = !s || !!note?.wait;
  drawOnline(e);
  $("#split").hidden = !ready;
  $("#busy").hidden = !!ready;
  $("#say").textContent = note?.text ?? (s ? `${here} is open.` : `${here} is closed.`);
  $("#open").hidden = !!note?.wait;

  const old = $("#rail").contains(document.activeElement) ? document.activeElement.name : null;
  const show = entries.filter((x) => work.has(name(x)) || name(x) === here || TESTS["Working on"](x));
  show.sort((a, b) => work.has(name(b)) - work.has(name(a)) || at(b) - at(a));
  $("#rail").replaceChildren(...show.map((x) => el("button", {
    type: "button", name: name(x), title: x.project.purpose ?? "", ariaCurrent: name(x) === here ? "page" : null, onclick: () => go(name(x)),
  }, el("span", { textContent: name(x) }), dot(name(x)))));
  if (old) $("#rail").querySelector(`[name="${CSS.escape(old)}"]`)?.focus();

  if (!ready) return;
  drawTabs(s);

  drawPreview(s, e);
}

/* The line between the conversation and the preview. Close to an edge, it hides
   that side. Until then each keeps enough width to work in: Claude's login even
   wipes its address away where its question doesn't fit in one line. */

const split = $("#split"), divider = $("#divider");
function share(percent) {
  const least = split.clientWidth ? Math.min(40, 34000 / split.clientWidth) : 0;
  const p = percent < least / 2 ? 0 : percent > 100 - least / 2 ? 100 : Math.round(Math.max(least, Math.min(100 - least, percent)) * 10) / 10;
  split.now = p;
  split.style.setProperty("--left", `${p}fr`);
  split.style.setProperty("--right", `${100 - p}fr`);
  divider.ariaValueNow = String(Math.round(p));
  localStorage.setItem("split", p);
}
share(Number(localStorage.getItem("split") ?? 50) || 0);
divider.addEventListener("pointerdown", (ev) => {
  if (ev.button) return;
  ev.preventDefault();
  divider.focus();
  divider.setPointerCapture(ev.pointerId);
  split.classList.add("moving");
});
divider.addEventListener("pointermove", (ev) => {
  if (!divider.hasPointerCapture(ev.pointerId)) return;
  const { left, width } = split.getBoundingClientRect();
  share((ev.clientX - left) / width * 100);
});
divider.addEventListener("lostpointercapture", () => split.classList.remove("moving"));
divider.addEventListener("dblclick", () => share(50));
divider.addEventListener("keydown", (ev) => {
  const step = { ArrowLeft: -4, ArrowRight: 4 }[ev.key], to = { Home: 0, End: 100, Enter: 50 }[ev.key];
  if (!step && to === undefined) return;
  ev.preventDefault();
  share(to ?? (split.now === 0 ? 5 * step : split.now === 100 ? 100 + 5 * step : split.now + step));
});

// In a terminal, Tab belongs to its program. F6 calls this there.
function leave() { ($("#tabs [aria-selected='true']") ?? $("#back")).focus(); }
addEventListener("keydown", (ev) => {
  if (ev.key !== "F6" || !here || $("#split").hidden || $("dialog[open]")) return;
  ev.preventDefault();
  pick(tab);
});

$("#open").addEventListener("click", () => open(here));
$("#back").addEventListener("click", () => go(""));
$("#stop").addEventListener("click", () => stop(here));
addEventListener("hashchange", enter);
document.addEventListener("visibilitychange", () => { if (!document.hidden) poll(); });

/* Notes on the desktop come from the panel's program, so that they also come
   when this page is closed. */

async function drawNotes(change) {
  try {
    const { on } = await change;
    Object.assign($("#notes"), { hidden: false, textContent: `Notifications: ${on ? "on" : "off"}`, title: "On your desktop, when an agent has a question or is done", onclick: () => drawNotes(api("PUT", "/api/notes", { on: !on })) });
  } catch (err) {
    if (err.status) warn(`That didn't work: ${err.message}`);
  }
}
drawNotes(api("GET", "/api/notes"));

// A click on a note opens a page of its own. One that waits in the background
// with nothing half-written makes room, or there would be one more every time.
const pages = new BroadcastChannel("abgen");
if (location.search === "?note") {
  history.replaceState(null, "", "/" + location.hash);
  pages.postMessage("here");
}
pages.onmessage = () => { if (document.hidden && !$("dialog[open]") && !$("#idea").value) window.close(); };
poll();
