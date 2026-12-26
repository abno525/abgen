// The preview: pages of the project beside the conversation, each in a tab of its
// own. They come through the panel, so that a site which refuses frames shows too.
"use strict";

let output = false; // what the preview's server says is shown instead

/* Which pages, by project. This tab of the browser remembers them. Port 0 is the
   one that every project has, others are of more servers in its container. */

const books = new Map();
function book(n) { // { all: [{ port, path, title, says, last, back, on }], now }
  if (books.has(n)) return books.get(n);
  let kept;
  try { kept = JSON.parse(sessionStorage.getItem(`preview ${n}`)); } catch { /* the first page then */ }
  const all = kept?.all?.length ? kept.all : [{ port: 0, path: "/" }];
  books.set(n, { all, now: all[kept?.now] ?? all[0] });
  return books.get(n);
}
function keepBook() {
  const { all, now } = book(here);
  sessionStorage.setItem(`preview ${here}`, JSON.stringify({ all: all.map(({ port, path, title }) => ({ port, path, title })), now: all.indexOf(now) }));
}

const within = (v) => `http://p${work.get(here).port}${v.port ? `-${v.port}` : ""}.abgen.localhost:${location.port}`;
const outside = (v) => (v.port ? `http://localhost:${v.port}` : new URL(work.get(here).url).origin); // as an agent would write it
const short = (v) => (outside(v) + v.path).slice(7).replace(/^([^/]+)\/$/, "$1");

/* Drawing. A page that was shown stays as it is while another one is in front. */

const frames = () => [...$("#page").children].filter((f) => f.of);
const frameOf = (v) => frames().find((f) => f.of === v);

function clearPreview() {
  $("#page").replaceChildren();
  $("#reload").classList.remove("fresh");
  output = false;
}

function drawPreview(s, e) {
  const b = book(here), v = b.now;
  if (!s.up && misses > 3) for (const f of frames()) if (!f.of.port) f.remove(); // a short restart of the server doesn't matter
  const up = !!v.port || s.up || !!frameOf(v), want = up && !output ? v : null; // without a page, what its server says
  let f = [...$("#page").children].find((x) => x.of === want);
  if (!f) {
    f = frame(want ? within(v) + v.path : `terminal.html?${new URLSearchParams({ name: here, tab: "preview" })}`, want ? "Preview" : "Output");
    f.of = want;
    if (want) {
      Object.assign(v, { says: false, last: null, back: false, on: false });
      f.addEventListener("load", () => {
        v.says = false; // its guide speaks right after that
        drawPlace();
        setTimeout(() => {
          if (v.says || !f.isConnected) return;
          v.title = ""; // it was the page's before
          drawViews(book(here));
        }, 300);
      });
    }
    $("#page").append(f);
  }
  for (const x of [...$("#page").children]) {
    if (x !== f && !x.of) x.remove();
    x.hidden = x !== f;
  }
  $("#what").textContent = output || e?.project.kind !== "site" ? "Output" : "Not running yet";
  $("#tab").hidden = $("#reload").hidden = $("#output").hidden = !up && !output;
  $("#output").ariaPressed = String(output);
  drawViews(b);
  drawPlace();
}

function drawViews({ all, now }) {
  const key = JSON.stringify([here, all.map((v) => [v.title, short(v)]), all.indexOf(now)]), row = $("#views");
  if (key === drawViews.last) return;
  drawViews.last = key;
  const inside = row.contains(document.activeElement);
  row.hidden = all.length < 2;
  row.replaceChildren(...all.map((v) => {
    const text = v.title || short(v).split(/[?#]/)[0].split("/").at(-1) || short(v);
    return el("span", { className: "tab", role: "presentation", onauxclick: (ev) => { if (ev.button === 1) closeView(v); } },
      el("button", { type: "button", role: "tab", ariaSelected: String(v === now), title: short(v), onclick: () => front(v) }, el("span", { textContent: text })),
      el("button", { type: "button", className: "close", textContent: "×", ariaLabel: `Close ${text}`, title: "Close", onclick: () => closeView(v) }));
  }));
  const on = row.querySelector("[aria-selected='true']");
  on.parentElement.scrollIntoView({ block: "nearest", inline: "nearest" });
  if (inside) on.focus();
}

function drawPlace() {
  if (!work.has(here)) return;
  const v = book(here).now, f = !!frameOf(v) && !output;
  $("#what").hidden = f;
  $("#earlier").hidden = $("#later").hidden = !f;
  // Where nothing speaks, such as in a PDF, Back leads to where it last did.
  $("#earlier").disabled = v.says ? !v.back : !v.last;
  $("#later").disabled = !v.says || !v.on;
  $("#tab").href = (v.port ? within(v) : outside(v)) + v.path;
  if (document.activeElement !== $("#url")) $("#url").value = short(v);
}

/* Going somewhere */

function front(v) {
  book(here).now = v;
  output = false;
  keepBook();
  drawWork();
}

function addView(v) {
  const { all, now } = book(here);
  if (all.length > 19) return warn("Close some of the preview's tabs first.");
  all.splice(all.indexOf(now) + 1, 0, v);
  front(v);
}

function closeView(v) {
  const b = book(here), i = b.all.indexOf(v);
  if (b.all.length < 2 || i < 0) return;
  b.all.splice(i, 1);
  frameOf(v)?.remove();
  front(b.now === v ? b.all[Math.min(i, b.all.length - 1)] : b.now);
}

// guide tells a page's guide what to do: see guide.js. It returns false if there
// is none.
function guide(v, abgen, path) {
  const f = frameOf(v);
  if (!f || !v.says) return false;
  f.contentWindow.postMessage({ abgen, path }, within(v));
  return true;
}

function reload(...which) {
  $("#reload").classList.remove("fresh");
  for (const f of which) if (!guide(f.of, "reload")) f.remove();
  drawWork();
}

// ours reads an address of the project. An agent writes them as they are in the
// container, with localhost. Other projects' have a name of their own.
function ours(typed) {
  const s = work.get(here), t = /^:?\d{2,5}$/.test(typed) ? `localhost:${typed.replace(":", "")}` : typed;
  const at = URL.parse(t.startsWith("/") || /^https?:/i.test(t) ? t : `http://${t}`, outside(book(here).now));
  if (!s || !at || !/^https?:$/.test(at.protocol)) return null;
  const path = at.pathname + at.search + at.hash, own = at.host.match(/^p(\d+)(?:-(\d+))?\.abgen\.localhost:(\d+)$/);
  if (own) return Number(own[1]) === s.port && own[3] === location.port ? { port: Number(own[2] ?? 0), path } : null;
  if (!["127.0.0.1", "0.0.0.0", "[::1]", "[::]"].includes(at.hostname) && !/(^|\.)localhost$/.test(at.hostname)) return null;
  if (at.host === location.host || [...work.values()].some((x) => x !== s && new URL(x.url).host === at.host)) return null;
  const port = Number(at.port || 80);
  return { port: port === s.port ? 0 : port, path };
}

// visit shows an address of the project in the preview: in the tab that shows it
// already, or in the one in front if that is of the same server, or in a new one.
// It returns false for all other addresses.
function visit(typed, { beside, stay } = {}) {
  const to = work.has(here) && ours(typed);
  if (!to) return false;
  const { all, now } = book(here), same = all.find((v) => v.port === to.port && v.path === to.path);
  if (split.now === 100) share(50);
  if (same && !stay) {
    const f = frameOf(same);
    front(same);
    if (f && !guide(same, "go", to.path)) reload(f);
  } else if (beside || (!stay && now.port !== to.port)) addView(to);
  else {
    if (now.port === to.port && !output && guide(now, "go", to.path)) return true;
    frameOf(now)?.remove();
    Object.assign(now, { title: "" }, to);
    front(now);
  }
  if (!to.port && !work.get(here).up) warn(`Nothing answers on port ${work.get(here).port} of ${here} yet. It shows here when something does.`);
  return true;
}

addEventListener("message", (ev) => {
  const f = frames().find((x) => x.contentWindow === ev.source), { abgen, path, title, back, on, url, beside } = ev.data ?? {};
  if (!f || !work.has(here) || ev.origin !== within(f.of)) return;
  if ((abgen === "at" || abgen === "to") && typeof path === "string" && path.startsWith("/")) {
    if (abgen === "at") Object.assign(f.of, { last: path, title: title === undefined ? f.of.title : String(title).slice(0, 100), back: !!back, on: !!on, says: true });
    f.of.path = path;
    keepBook();
    drawViews(book(here));
    drawPlace();
  } else if (abgen === "open" && typeof url === "string" && !f.hidden) visit(url, { beside: !!beside });
});

$("#visit").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const typed = $("#url").value.trim();
  if (typed && !visit(typed, { stay: true })) window.open(/^https?:/i.test(typed) ? typed : `https://${typed}`, "_blank", "noopener");
  $("#url").blur();
  drawPlace();
});
$("#url").addEventListener("focus", () => $("#url").select());
$("#url").addEventListener("blur", drawPlace);
$("#url").addEventListener("keydown", (ev) => { if (ev.key === "Escape") { ev.stopPropagation(); $("#url").blur(); } });
$("#earlier").addEventListener("click", () => {
  const v = book(here).now;
  if (guide(v, "back")) return;
  v.path = v.last;
  reload(frameOf(v));
});
$("#later").addEventListener("click", () => guide(book(here).now, "on"));
$("#output").addEventListener("click", () => { output = !output; drawWork(); });
$("#reload").addEventListener("click", () => { const f = frameOf(book(here).now); if (f) reload(f); });
$("#another").addEventListener("click", () => { addView({ port: 0, path: "/" }); $("#url").focus(); });
