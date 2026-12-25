// The form for a new project. The name follows the idea until the owner types one.
"use strict";

const idea = $("#idea"), nameIn = $("#new-name"), NAME = /[^a-z0-9-]+/g;
let noGitHub = false; // it isn't connected
let from = "", filled = "", named = false, busy = false, asks = 0, timer = 0;

const FIELDS = [...$("#templates").querySelectorAll("input"), $("#github")];
const template = () => $("#templates input:checked");
const own = () => nameIn.value.replace(/^-+|-+$/g, ""); // a dash at the end: there is more to come
const order = () => ({ name: named ? own() : "", idea: idea.value, template: template().value, from, github: $("#github").checked && !noGitHub });
const say = (text, bad) => { $("#free").textContent = text; $("#free").className = bad ? "bad" : ""; };

// More than the first line shows only while the form is in use. While a project
// is being made, nothing in it can change.
function show() {
  const content = !!(from || named || idea.value.trim());
  $("#how").hidden = !(busy || content || $("#new").contains(document.activeElement));
  $("#about").textContent = template().parentElement.title;
  $("#keep").disabled = busy || !idea.value.trim();
  for (const x of [$("#create"), nameIn, ...FIELDS]) x.disabled = busy;
  $("#github").disabled ||= noGitHub;
  $("#github-connect").hidden = !noGitHub;
  idea.readOnly = busy;
  $("#clear").hidden = busy || !content;
  $("#create").textContent = busy ? "Creating…" : "Create";
}

// gitHub: whether repos can be made there. Otherwise the box is of no use, and
// what the owner had chosen comes back with the connection.
let wished = true;
function gitHub(ready) {
  if (noGitHub === !ready) return;
  noGitHub = !ready;
  if (noGitHub) wished = $("#github").checked;
  $("#github").checked = ready && wished;
  show();
  if (!$("#how").hidden) typed();
}
$("#github-connect").addEventListener("click", () => openSettings(false));

// check asks for a name that is free, or whether the owner's is.
async function check() {
  clearTimeout(timer);
  const n = ++asks, o = order();
  if (!o.name && !o.idea.trim()) {
    nameIn.value = "";
    say("");
    return false;
  }
  try {
    const a = await api("GET", `/api/names?${new URLSearchParams({ ...o, idea: o.idea.trim().slice(0, 300), github: o.github ? "1" : "" })}`);
    if (n !== asks) return false; // something was typed since
    if (!named) nameIn.value = a.name;
    say(a.taken ?? a.note, !!a.taken);
    return !a.taken;
  } catch (err) {
    if (n === asks) say(err.message, true);
    return false;
  }
}

function typed() {
  asks++; // what is under way is about the past
  clearTimeout(timer);
  timer = setTimeout(check, 250);
  show();
}

function reset() {
  asks++;
  clearTimeout(timer);
  from = filled = idea.value = nameIn.value = "";
  named = busy = false;
  say("");
  show();
}

// startIdea fills the form with an idea from the list. What the owner is writing
// there isn't thrown away for it.
function startIdea(e) {
  if (busy) return;
  if (idea.value.trim() && idea.value !== filled) {
    idea.focus();
    show();
    asks++;
    clearTimeout(timer);
    say(`Create, keep or clear this one first, then start ${name(e)}.`, true);
    return;
  }
  reset();
  from = nameIn.value = name(e);
  named = true;
  idea.value = filled = e.project.idea || (e.project.purpose ?? "").replace(/ \(\?\)$/, "");
  const t = e.project.template || (e.project.kind === "tool" ? "blank" : "page");
  for (const x of FIELDS) if (x.name === "template") x.checked = x.value === t;
  idea.focus();
  show();
  check();
}

async function submit(ev) {
  ev.preventDefault();
  if (busy) return;
  const o = order();
  if (!o.name && !o.idea.trim()) return idea.focus();
  busy = true;
  show();
  try {
    if (!o.name && !(await check())) return;
    asks++;
    clearTimeout(timer);
    const { entry, note } = await api("POST", "/api/projects", { ...o, name: own() });
    reset();
    await load(false);
    const away = here !== null; // the owner went on to another project
    if (!away) go(name(entry));
    $("#note").textContent = [away && `${name(entry)} is ready.`, note].filter(Boolean).join(" ");
    $("#note").hidden = !away && !note;
  } catch (err) {
    say(err.message, true);
  } finally {
    busy = false;
    show();
  }
}

async function keep() {
  if (busy) return;
  busy = true;
  show();
  try {
    asks++;
    clearTimeout(timer);
    const { entry } = await api("POST", "/api/ideas", order());
    reset();
    filter = "Ideas";
    $("#search").value = "";
    chosen = entry;
    await load(false);
    row()?.focus();
  } catch (err) {
    say(err.message, true);
  } finally {
    busy = false;
    show();
  }
}

$("#new").addEventListener("submit", submit);
$("#keep").addEventListener("click", keep);
$("#clear").addEventListener("click", () => { reset(); idea.focus(); });
// A click beside the fields leaves the focus where it is. Otherwise the form
// would close under the mouse before the click counts.
$("#how").addEventListener("mousedown", (ev) => { if (!ev.target.closest("input, button")) ev.preventDefault(); });
$("#how").addEventListener("mouseup", (ev) => { if (ev.target.closest("#templates, label:has(#github)")) setTimeout(() => idea.focus()); });
idea.addEventListener("input", typed);
nameIn.addEventListener("input", () => {
  const at = nameIn.selectionStart;
  nameIn.value = from && nameIn.value === from ? from : nameIn.value.toLowerCase().replaceAll("ł", "l").normalize("NFD").replace(/\p{M}/gu, "").replace(NAME, "-");
  nameIn.setSelectionRange(at, at);
  named = nameIn.value !== "";
  typed();
});
for (const x of FIELDS) x.addEventListener("change", typed);
$("#new").addEventListener("focusin", show);
$("#new").addEventListener("focusout", () => setTimeout(show));
$("#new").addEventListener("keydown", (ev) => {
  if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing && ev.target === idea) {
    ev.preventDefault();
    $("#new").requestSubmit();
  } else if (ev.key === "Escape") {
    ev.preventDefault();
    if (row()) row().focus();
    else ev.target.blur();
  }
});
show();
