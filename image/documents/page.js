// Shows one document, and asks every second whether it changed. The panel loads
// this page again when Claude is done, so the place is kept for that.
"use strict";

const $ = (s) => document.querySelector(s), at = (what, more) => `/.documents/${what}?${new URLSearchParams(more)}`;
const GROUPS = { tex: "LaTeX", pdf: "PDFs", note: "Notes" };
let pick = sessionStorage.getItem("doc") ?? ""; // "" is the one that changed last
let shown = { path: null, version: null }, menu = "", asked = 0, timer = 0;

function text(sel, s) {
  if ($(sel).textContent !== s) $(sel).textContent = s;
  $(sel).hidden = !s;
}

async function look() {
  clearTimeout(timer);
  const nr = ++asked;
  let soon = false;
  try {
    const s = await (await fetch(at("state", { doc: pick }))).json();
    if (nr !== asked) return;
    soon = s.doc?.busy;
    await draw(s, nr);
  } catch {
    if (nr === asked) text("#say", "The preview's server doesn't answer.");
  }
  if (nr === asked) timer = setTimeout(look, document.hidden ? 5000 : soon ? 400 : 1000);
}

async function draw({ docs, doc }, nr) {
  if (pick && doc?.path !== pick) pick = ""; // it's gone
  drawMenu(docs, doc);
  $("#none").hidden = !!doc;
  text("#say", doc?.busy ? "Typesetting…" : "");
  text("#error", doc?.error ?? "");
  $("#pdf").hidden = !doc?.pages?.length;
  $("#pages").hidden = !doc?.pages;
  $("article").hidden = doc?.kind !== "note";
  if (!doc) return void (shown = { path: null, version: null });
  const other = doc.path !== shown.path;
  if (!other && doc.version === shown.version) return;
  if (doc.kind === "note") await drawNote(doc);
  else drawPages(doc, other);
  if (nr !== asked || (!doc.version && !other)) return;
  shown = { path: doc.path, version: doc.version };
  if (other) scrollTo(0, 0);
  if (doc.version && place.for !== doc.path) { // the first time that there is something to see
    place.for = doc.path;
    scrollTo(0, Number(sessionStorage.getItem(`at ${doc.path}`) ?? 0));
  }
}

function drawMenu(docs, doc) {
  const now = JSON.stringify([docs.map((d) => d.path).sort(), !pick && doc?.path]);
  if (now === menu) return;
  menu = now;
  $("#name").textContent = docs.length === 1 ? doc.path : "";
  $("#docs").hidden = docs.length < 2;
  $("#docs").replaceChildren(new Option(pick || !doc ? "The latest change" : `Latest: ${doc.path}`, ""), ...Object.entries(GROUPS).flatMap(([kind, label]) => {
    const all = docs.filter((d) => d.kind === kind).map((d) => d.path).sort((a, b) => a.localeCompare(b, undefined, { numeric: true }));
    if (!all.length) return [];
    const g = Object.assign(document.createElement("optgroup"), { label });
    g.append(...all.map((p) => new Option(p, p)));
    return [g];
  }));
  $("#docs").value = pick;
}

// A page keeps its picture until the new one is there, so nothing flickers.
function drawPages(doc, other) {
  const box = $("#pages");
  if (other) box.replaceChildren();
  while (box.children.length > doc.pages.length) box.lastChild.remove();
  doc.pages.forEach(([w, h], i) => {
    const img = box.children[i] ?? box.appendChild(Object.assign(new Image(), { loading: "lazy" }));
    img.style.aspectRatio = `${w} / ${h}`;
    img.alt = `Page ${i + 1} of ${doc.pages.length}`;
    img.src = at("page", { doc: doc.path, n: i + 1, v: doc.version });
  });
  $("#pdf").href = at("pdf", { doc: doc.path });
}

async function drawNote(doc) {
  const from = new URL(doc.path.split("/").map(encodeURIComponent).join("/"), `${location.origin}/`);
  const page = new DOMParser().parseFromString(await (await fetch(at("note", { doc: doc.path }))).text(), "text/html");
  for (const x of page.querySelectorAll("[src]")) x.setAttribute("src", new URL(x.getAttribute("src"), from));
  for (const a of page.querySelectorAll("a[href]")) {
    const href = a.getAttribute("href");
    if (href.startsWith("#")) continue;
    const to = new URL(href, from);
    a.href = to;
    a.target = "_blank";
    a.rel = "noreferrer";
    if (to.origin === from.origin) a.dataset.doc = decodeURIComponent(to.pathname.slice(1));
  }
  $("article").replaceChildren(...page.body.childNodes);
}

function choose(path) {
  pick = path;
  sessionStorage.setItem("doc", pick);
  menu = "";
  look();
}

function place() {
  if (place.for && place.for === shown.path) sessionStorage.setItem(`at ${shown.path}`, scrollY);
}

$("#docs").addEventListener("change", () => choose($("#docs").value));
// A link to another document of the project shows that one.
$("article").addEventListener("click", (ev) => {
  const to = ev.target.closest("a")?.dataset.doc;
  if (!to || ![...$("#docs").querySelectorAll("optgroup option")].some((o) => o.value === to)) return;
  ev.preventDefault();
  choose(to);
});
addEventListener("scroll", place, { passive: true });
document.addEventListener("visibilitychange", () => { if (!document.hidden) look(); });
look();
