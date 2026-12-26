// The panel's page. Everything from the server is shown as text, never as HTML.
"use strict";

const STATUS = { idea: "Idea", active: "Working on", live: "Live", paused: "Paused", archived: "Archived" };
const SECTIONS = { site: "Sites", tool: "Tools", school: "School", papers: "Papers" }; // and those the owner makes
const DAY = 24 * 60 * 60 * 1000;

const $ = (s) => document.querySelector(s);
let entries = [], scanned = null, chosen = null, editing = null, filter = "All", sort = { by: "active", up: false };

function el(tag, props = {}, ...children) {
  const n = Object.assign(document.createElement(tag), props);
  n.append(...children.filter((c) => c != null));
  return n;
}

const name = (e) => e.project.name;
const at = (e) => (e.state.lastActive ? +new Date(e.state.lastActive) : 0);
const is = (key, value) => (e) => e.project[key] === value;
const kept = (test) => (e) => !is("status", "archived")(e) && test(e); // what isn't archived
const trouble = (e) => [...(e.issues ?? []).map((i) => i.text), ...(e.project.error ? [`Its catalog file has a mistake: ${e.project.error}`] : [])];

const FILTERS = [
  { All: kept(() => true),
    "Working on": (e) => is("status", "active")(e) || (is("status", "live")(e) && Date.now() - at(e) < 14 * DAY),
    Live: is("status", "live"), Ideas: is("status", "idea"), Paused: is("status", "paused"), Archive: is("status", "archived") },
  { "Needs a look": (e) => !e.new && trouble(e).length > 0, "New folders": (e) => e.new, "Only online": (e) => e.stray },
];
const TESTS = Object.assign({}, ...FILTERS);
const shownBy = (f) => (f === "Only online" ? strays : entries).filter(test(f));

// A project's kind is the section it is in. One that the owner made is there as
// long as a project is in it.
const section = (kind) => SECTIONS[kind] ?? kind;
const sections = () => [...Object.keys(SECTIONS), ...[...new Set(entries.map((e) => e.project.kind))].filter((k) => k && !(k in SECTIONS)).sort((a, b) => a.localeCompare(b))];
const test = (f) => (f.startsWith("in ") ? kept(is("kind", f.slice(3))) : TESTS[f]);
function groups() {
  const [first, last] = FILTERS.map((g) => Object.keys(g).map((label) => [label, label]));
  return [first, sections().map((k) => [`in ${k}`, section(k)]), last];
}
const COLUMNS = {
  name: ["Name", name],
  purpose: ["What it's for", (e) => e.project.purpose ?? ""],
  domain: ["Address", (e) => e.project.domain ?? ""],
  status: ["State", (e) => (e.new ? "New" : STATUS[e.project.status] ?? "")],
  active: ["Changed", at],
};

function ago(t) {
  if (!t) return "";
  const d = new Date(t), days = Math.ceil((new Date().setHours(0, 0, 0, 0) - d) / DAY);
  if (days <= 0) return "today";
  if (days === 1) return "yesterday";
  if (days < 14) return `${days} days ago`;
  if (days < 60) return `${Math.round(days / 7)} weeks ago`;
  if (days < 365) return `${Math.round(days / 30)} months ago`;
  return d.getFullYear() === new Date().getFullYear() - 1 ? "last year" : `in ${d.getFullYear()}`;
}

async function api(method, path, body) {
  const opts = { method };
  if (method !== "GET") {
    opts.headers = { "Content-Type": "application/json", "X-Abgen": "1" };
    opts.body = JSON.stringify(body ?? {});
  }
  const res = await fetch(path, opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw Object.assign(new Error(data.error || `The panel answered ${res.status}`), { status: res.status });
  return data;
}

// site links to a project's address. Before it goes live, there is nothing to link to.
function site(e, text) {
  const d = e.project.domain;
  if (!d) return null;
  if (["idea", "active"].includes(e.project.status)) return text ? null : el("span", { className: "later", textContent: d, title: "Not online yet" });
  return el("a", { href: `https://${d}/`, target: "_blank", rel: "noreferrer", textContent: text ?? d });
}

// An idea becomes a project where its folder is, if it has one.
const startable = (e) => e.project.status === "idea" && (!e.state.exists || e.state.empty);
function enterRow(e) {
  if (e.stray) return;
  if (startable(e)) startIdea(e);
  else if (e.state.exists) go(name(e));
  else edit(e);
}

/* The list */

function rows() {
  const q = $("#search").value.trim().toLowerCase();
  const text = (e) => [name(e), e.project.purpose, e.project.domain, e.project.worker].join(" ").toLowerCase();
  const value = COLUMNS[sort.by][1];
  const order = (a, b) => (typeof a === "number" ? a - b : a.localeCompare(b, "en", { sensitivity: "base" }));
  // A search looks everywhere, the archive too. New folders always come first.
  return (q ? [...entries, ...strays].filter((e) => text(e).includes(q)) : shownBy(filter))
    .sort((a, b) => b.new - a.new || order(value(a), value(b)) * (sort.up ? 1 : -1) || order(name(a), name(b)));
}

function render() {
  const searching = $("#search").value.trim() !== "";
  const inside = $("tbody").contains(document.activeElement) || $("#info").contains(document.activeElement);
  if ((["New folders", "Only online"].includes(filter) || filter.startsWith("in ")) && !shownBy(filter).length) filter = "All";
  $("#count").textContent = entries.length ? ` — ${several(entries.length, "project")}` : "";
  $("#filters").replaceChildren(...groups().flatMap((group, i) => {
    const buttons = group.map(([key, label]) => [key, label, shownBy(key).length])
      .filter(([, , n]) => n > 0 || i === 0)
      .map(([key, label, n]) => el("button", {
        type: "button", className: i === 2 ? "warn" : "", ariaPressed: String(!searching && key === filter),
        onclick: () => { filter = key; $("#search").value = ""; chosen = null; render(); $("#list").scrollTop = 0; [...$("#filters").children].find((b) => b.ariaPressed === "true")?.focus(); },
      }, el("b", { textContent: label }), el("span", { textContent: n })));
    if (i === 1 && entries.length) buttons.push(el("button", { type: "button", className: "more", textContent: "New section…", onclick: newSection }));
    return i > 0 && buttons.length ? [el("hr"), ...buttons] : buttons;
  }));
  $("thead tr").replaceChildren(...Object.entries(COLUMNS).map(([key, [label]]) => {
    const on = key === sort.by;
    return el("th", { className: `c-${key}`, ariaSort: on ? (sort.up ? "ascending" : "descending") : "none" }, el("button", {
      type: "button", textContent: label + (on ? (sort.up ? " ▴" : " ▾") : ""),
      onclick: () => { sort = { by: key, up: on ? !sort.up : key !== "active" }; render(); $(`th.c-${key} button`).focus(); },
    }));
  }));
  const show = rows();
  $("tbody").replaceChildren(...show.map((e) => {
    const t = trouble(e);
    const flag = t.length ? el("span", { className: "flag", textContent: "!", title: t.join("\n"), ariaLabel: "Needs a look:" }) : null;
    const cell = (key, ...children) => el("td", { className: `c-${key}` }, ...children);
    const tr = el("tr", { onclick: (ev) => { if (!ev.target.closest("a")) choose(e, true); }, ondblclick: () => enterRow(e) },
      cell("name", name(e)),
      cell("purpose", flag, e.new ? "A new folder. Edit it to say what it is." : e.project.purpose ?? ""),
      cell("domain", site(e)), cell("status", COLUMNS.status[1](e)), cell("active", ago(at(e))));
    tr.children[1].title = e.project.purpose ?? "";
    tr.entry = e;
    return tr;
  }));
  $("#none").hidden = show.length > 0 || !entries.length;
  $("#shown").textContent = `${show.length} shown`;
  dots();
  choose(show.find((e) => chosen && name(e) === name(chosen) && !e.stray === !chosen.stray) ?? show[0] ?? null);
  if (inside) row()?.focus({ preventScroll: true });
}

const row = () => [...$("tbody").rows].find((tr) => tr.entry === chosen);

function choose(e, focus) {
  const other = !e || !chosen || name(e) !== name(chosen);
  chosen = e;
  for (const tr of $("tbody").rows) {
    tr.ariaSelected = String(tr.entry === e);
    tr.tabIndex = tr.entry === e ? 0 : -1;
  }
  if (focus) row()?.focus({ preventScroll: true });
  row()?.scrollIntoView({ block: "nearest" });
  details(other);
}

/* The details */

let picture = null, soon = 0;
function details(other) {
  const e = chosen;
  if (!e) return $("#info").replaceChildren();
  const g = e.state.git, p = e.project, facts = [];
  const add = (k, v) => v && facts.push(el("dt", { textContent: k }), el("dd", {}, v));
  const s = work.get(p.name), note = notes.get(p.name), inside = $("#info").contains(document.activeElement);
  told = openness(p.name);
  add("State", COLUMNS.status[1](e));
  add("Workspace", s && doing("An agent", s.agent));
  for (const a of access[p.name] ?? []) {
    add(a.left ? "Old key on" : "May use", el("span", { className: "uses" }, a.machine,
      el("button", { type: "button", textContent: a.left ? "Try again" : "Take back", onclick: () => revoke(p.name, a.machine) }),
      a.left ? el("button", { type: "button", textContent: "Forget", title: `Stop listing it. The key opens ${a.machine} until its line in ~/.ssh/authorized_keys there is gone.`, onclick: () => drop(p.name, a.machine) }) : null));
  }
  add("May read", p.github && (p.github === "all" ? "Every repo that you can read at GitHub" : `${p.github} at GitHub`));
  add("Section", section(p.kind));
  add("Address", site(e));
  add(`On ${cloud.front}`, onFront(e));
  add("Worker", p.worker);
  add("Changed", ago(at(e)));
  add("Branch", g.branch);
  add("Not committed", g.dirty && (g.dirty === 1 ? "1 file" : `${g.dirty} files`));
  for (const b of g.leftover ?? []) add("Not merged", `${b.name} (${b.commits === 1 ? "1 commit" : `${b.commits} commits`})`);
  for (const u of g.unsafe ?? []) add("Git not run", u);
  if (other || !e.state.site?.page || !picture) picture = e.state.site?.page ? look(e) : null;
  $("#info").replaceChildren(...[
    picture,
    el("h2", { textContent: p.name }),
    p.idea || p.purpose ? el("p", { className: "idea", textContent: p.idea || p.purpose }) : null,
    ...(e.issues ?? []).map((i) => el("p", { className: `issue ${i.kind === "down" || i.kind === "gone" ? "bad" : "warn"}` }, el("span", { textContent: i.text }), fix(e, i.kind))),
    p.error ? el("p", { className: "bad", textContent: trouble(e).at(-1) }) : null,
    note && !note.wait ? el("p", { className: "bad", textContent: note.text }) : null,
    el("div", { className: "do" }, e.state.exists || startable(e) ? el("button", { type: "button", className: "go", textContent: startable(e) ? "Start" : "Open", onclick: () => enterRow(e) }) : null,
      s ? el("button", { type: "button", textContent: note?.wait ? note.text : "Stop", disabled: !!note?.wait, title: "End its container and everything that runs in it. Files and conversations stay.", onclick: () => stop(p.name) }) : null,
      e.stray ? null : el("button", { type: "button", textContent: "Edit", onclick: () => edit(e) }),
      e.stray ? null : el("button", { type: "button", textContent: "Delete", onclick: () => openDelete(e) }), site(e, "Visit"),
      e.stray ? el("a", { href: DASHBOARD, target: "_blank", rel: "noreferrer", textContent: "Look at Cloudflare" }) : null),
    el("dl", {}, ...facts),
  ].filter(Boolean));
  if (inside) row()?.focus({ preventScroll: true });
}

// openness: what the details say about a project's workspace. When it changes,
// they are drawn again.
let told = "";
const openness = (n) => JSON.stringify([work.get(n)?.agent ?? work.has(n), notes.get(n), access[n], cloud.links, looking.has(n)]);

// look asks for a picture of the site. The first one takes a few seconds, so
// projects that are only passed on the way don't start one.
function look(e) {
  const box = el("div", { className: "picture", textContent: "Taking a picture…" });
  clearTimeout(soon);
  soon = setTimeout(() => {
    const img = el("img", { alt: `The front page of ${e.project.domain}` });
    img.onload = () => box.replaceChildren(img);
    img.onerror = async () => {
      box.textContent = "No picture";
      const why = await api("GET", img.getAttribute("src")).catch((err) => err.message);
      if (typeof why === "string") box.textContent = `No picture: ${why}`;
    };
    img.src = `/pictures/${encodeURIComponent(name(e))}`;
  }, 250);
  return box;
}

/* Editing */

function edit(e) {
  editing = e;
  const f = $("#edit form"), p = e.project;
  $("#edit-name").textContent = p.name;
  f.purpose.value = p.purpose ?? "";
  f.status.value = p.status || "active";
  f.kind.replaceChildren(...sections().map((k) => new Option(section(k), k)));
  f.kind.value = p.kind || "tool";
  f.domain.value = p.domain ?? "";
  const may = p.github ?? "", own = e.state.git.github;
  f.github.replaceChildren(new Option("Only public repos", ""),
    ...[...new Set([own, may])].filter((r) => r && r !== "all").map((r) => new Option(r === own ? `Its own repo too, ${r}` : `One repo too, ${r}`, r)),
    new Option("Every repo that you can read, private ones too", "all"));
  f.github.value = may;
  $("#edit-error").hidden = true;
  $("#edit").showModal();
}

// put changes a project's entry. The server refuses if it isn't as shown here any more.
async function put(e, change) {
  const { purpose = "", status = "", kind = "", domain = "", github = "" } = e.project, was = { purpose, status, kind, domain, github };
  const now = await api("PUT", `/api/projects/${encodeURIComponent(name(e))}`, { ...was, ...change, was });
  entries[entries.findIndex((x) => name(x) === name(now))] = now;
  return now;
}

async function save(ev) {
  ev.preventDefault();
  const f = $("#edit form"), e = editing;
  try {
    const now = await put(e, { purpose: f.purpose.value, status: f.status.value, kind: f.kind.value, domain: f.domain.value, github: f.github.value });
    if ((e.project.domain ?? "") !== (now.project.domain ?? "")) picture = null;
    $("#edit").close();
    render();
    row()?.focus();
  } catch (err) {
    $("#edit-error").textContent = err.message;
    $("#edit-error").hidden = false;
    if (err.status === 409) load(false); // so that it opens with what is there now
  }
}

/* Deleting. The question says what goes, what is nowhere else, and what stays. */

let deleting = null; // the project's name
function openDelete(e) {
  deleting = name(e);
  drawDelete(e);
  refresh(deleting).then(() => { // what it said may be from a while ago
    const now = entries.find((x) => name(x) === deleting);
    if (now && deleting === name(e) && !$("#deleting .actions .bad").disabled) drawDelete(now);
  });
}
$("#deleting").addEventListener("close", () => { deleting = null; });

function drawDelete(e) {
  const n = name(e), p = e.project, g = e.state.git, s = work.get(n), full = e.state.exists && !e.state.empty;
  const and = (all) => all.filter(Boolean).join(", ").replace(/, ([^,]*)$/, " and $1");
  const only = !full ? "" : g.unsafe?.length || g.error ? "abgen can't check whether all of it is on GitHub."
    : !g.repo || !g.remotes ? "This PC has the only copy: it isn't on GitHub."
      : and([g.unpushed && several(g.unpushed, "commit"), g.dirty && several(g.dirty, "changed file"), g.leftover?.length && `the ${g.leftover.length === 1 ? "branch" : "branches"} ${and(g.leftover.map((b) => b.name))}`]);
  const live = p.status === "live" && p.domain, may = (access[n] ?? []).map((a) => a.machine);
  compose("deleting", `Delete ${n}?`, [
    text(`${e.state.exists ? "Its folder, its conversations and its place in this list go" : "It goes"} to the trash of your desktop. Until you empty that, you can get ${e.state.exists ? "them" : "it"} back.`),
    only && text(only.endsWith(".") ? only : `Not on GitHub yet: ${only}.`, "warn"),
    s && text(s.agent === "working" ? "An agent is working in it right now." : "It is open. What runs in it ends.", "warn"),
    may.length ? text(`Its ${may.length === 1 ? "key" : "keys"} for ${and(may)} will be taken back first.`) : null,
    g.remotes ? text("What you pushed stays on GitHub.", "dim") : null,
    live && el("p", { className: "dim" }, `${p.domain} stays online${linkTo(p.domain) ? `, and so does its link on ${cloud.front}` : ""}. To end that, delete its Worker `, el("a", { href: DASHBOARD, target: "_blank", rel: "noreferrer", textContent: "at Cloudflare" }), "."),
  ], "", e.state.exists ? button("Only its environment…", () => { $("#deleting").close(); askDiscard({ name: n }); }, { className: "side" }) : null,
  shut("deleting"), button("Delete", () => remove(n), { className: "bad" }));
}

async function remove(n) {
  const yes = $("#deleting .actions .bad"), show = rows(), i = show.findIndex((e) => name(e) === n);
  for (const b of $("#deleting .actions").children) b.disabled = true;
  yes.textContent = "Deleting…";
  complain("deleting");
  try {
    const { note } = await api("DELETE", `/api/projects/${encodeURIComponent(n)}`);
    entries = entries.filter((e) => name(e) !== n);
    work.delete(n);
    changes++;
    if (chosen && name(chosen) === n) chosen = show[i + 1] ?? show[i - 1] ?? null;
    if (deleting === n) $("#deleting").close();
    if (here === n) go("");
    render();
    row()?.focus();
    tell(`${n} is in the trash now.${note ? ` ${note}` : ""}`, note ? 20 : undefined);
    loadAccess();
  } catch (err) {
    if (deleting !== n) return warn(`${n} isn't deleted: ${err.message}`);
    for (const b of $("#deleting .actions").children) b.disabled = false;
    yes.textContent = "Delete";
    complain("deleting", err.message);
    refresh(n);
  }
}

/* A new section: its name, and which projects go there */

function newSection() {
  const f = $("#section form"), all = entries.filter((e) => e.project.status !== "archived" && !e.project.error).sort((a, b) => name(a).localeCompare(name(b), "en", { sensitivity: "base" }));
  f.reset();
  $("#pick").replaceChildren(...all.map((e) => el("label", { title: e.project.purpose ?? "" },
    el("input", { type: "checkbox", value: name(e), checked: e === chosen }), el("b", { textContent: name(e) }), el("span", { textContent: section(e.project.kind) || "New" }))));
  $("#section-error").hidden = true;
  $("#section").showModal();
  $("#pick :checked")?.scrollIntoView({ block: "center" });
}

async function saveSection(ev) {
  ev.preventDefault();
  const f = $("#section form"), typed = f.title.value.trim(), same = (s) => s.toLowerCase() === typed.toLowerCase();
  const kind = sections().find((k) => same(section(k)) || same(k)) ?? typed, picked = [...$("#pick").querySelectorAll(":checked")].map((x) => x.value);
  try {
    if (!typed) throw new Error("Give it a name.");
    if (!picked.length) throw new Error("Tick at least one project. A section without any isn't kept.");
    for (const n of picked) {
      const e = entries.find((x) => name(x) === n);
      if (e && e.project.kind !== kind) await put(e, { kind, status: e.project.status || "active" });
    }
    $("#section").close();
    filter = `in ${kind}`;
    $("#search").value = "";
    render();
    row()?.focus();
  } catch (err) {
    $("#section-error").textContent = err.message;
    $("#section-error").hidden = false;
    render();
    if (err.status === 409) load(false);
  }
}

/* Loading */

function age() {
  if (!scanned) return;
  const min = Math.floor((Date.now() - scanned) / 60000);
  $("#scanned").textContent = min < 1 ? "Checked just now" : min < 60 ? `Checked ${min} min ago` : `Checked ${ago(scanned)}`;
}

async function load(again) {
  $("#again").disabled = true;
  if (again || !scanned) loadCloud();
  if (again) $("#scanned").textContent = "Checking…";
  try {
    const l = again ? await api("POST", "/api/scan") : await api("GET", "/api/projects");
    entries = l.entries ?? [];
    scanned = new Date(l.scanned);
    $("#problem").hidden = true;
    $("#note").textContent = l.note ?? "";
    $("#note").hidden = !l.note;
    render();
    enter();
  } catch (err) {
    $("#problem").textContent = `The list can't be loaded: ${err.message}. Is abgen still running?`;
    $("#problem").hidden = false;
  }
  $("#again").disabled = false;
  age();
}

for (const [v, t] of Object.entries(STATUS)) $("#edit form").status.append(new Option(t, v));
$("#search").addEventListener("input", render);
$("#edit form").addEventListener("submit", save);
$("#section form").addEventListener("submit", saveSection);
for (const b of document.querySelectorAll("dialog .cancel")) b.addEventListener("click", () => b.closest("dialog").close());
$("#again").addEventListener("click", () => load(true));
document.addEventListener("keydown", (ev) => {
  if ($("dialog[open]") || ev.ctrlKey || ev.metaKey || ev.altKey || ev.target.closest?.("#new")) return;
  if (here) {
    if (ev.key === "Escape") go("");
    return;
  }
  const searching = ev.target === $("#search"), step = { ArrowDown: 1, ArrowUp: -1 }[ev.key];
  if (step) {
    ev.preventDefault();
    const show = [...$("tbody").rows].map((tr) => tr.entry), i = show.indexOf(chosen);
    if (show.length) choose(show[Math.max(0, Math.min(show.length - 1, searching ? 0 : i + step))], true);
  } else if (ev.key === "Enter" && chosen && (searching || !ev.target.closest("button, a"))) {
    ev.preventDefault();
    enterRow(chosen);
  } else if (ev.key === "/" && !searching) {
    ev.preventDefault();
    $("#search").select();
  } else if (ev.key === "n" && !searching) {
    ev.preventDefault();
    $("#idea").focus();
  }
});
setInterval(age, 30000);
document.addEventListener("visibilitychange", () => {
  // Coming back after a while: look again, but not under an open form.
  if (!document.hidden && scanned && Date.now() - scanned > 10 * 60000 && !$("dialog[open]")) load(true);
});
addEventListener("DOMContentLoaded", () => load(false)); // the other scripts are there by then
