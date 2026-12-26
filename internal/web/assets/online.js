// What leaves this PC: pushing to GitHub, deploying to Cloudflare, and links on
// the owner's front page. Each has a dialog that says first what will happen.
"use strict";

const DASHBOARD = "https://dash.cloudflare.com/?to=/:account/workers-and-pages";
let cloud = { links: [] }, strays = []; // Workers without a project, as entries of the list
const looking = new Set(); // projects that are being looked at again
const jobs = new Map(); // by project: its deployment, under way or the last one
const latest = new Map(); // by project: the number of the last look at it
const unread = new Set(); // projects whose deployment failed while its dialog was closed
const orders = new Map(); // by project: what the owner said yes to
const timers = new Map();
let clouds = 0, looks = 0; // so that an answer from before a newer one is dropped

const at2 = (part, n, rest = "") => `/api/${part}/${encodeURIComponent(n)}${rest}`;
const several = (n, what) => `${n} ${what}${n === 1 ? "" : "s"}`;
// Errors begin in lower case. A file or a project at the start keeps its name.
const sentence = (s) => (/^[a-z']+[ ,]/.test(s) && !entries.some((e) => s.startsWith(`${name(e)} `)) ? s.charAt(0).toUpperCase() + s.slice(1) : s) + (/[.!?…]$/.test(s) ? "" : ".");
const button = (textContent, onclick, props = {}) => el("button", { type: "button", textContent, onclick, ...props });
const text = (textContent, className = "") => el("p", { textContent, className });
const lines = (all, count = all.length) => el("div", { className: "lines", tabIndex: 0, textContent: [...all, ...(count > all.length ? [`… and ${count - all.length} more`] : [])].join("\n") });
const tick = (label, onchange) => el("label", { className: "tick" }, el("input", { type: "checkbox", onchange }), label);

// compose fills a dialog, and opens it if it isn't yet.
function compose(id, title, content, error, ...actions) {
  $(`#${id}-title`).textContent = title;
  $(`#${id}-what`).replaceChildren(...content.filter(Boolean));
  complain(id, error);
  act(id, ...actions);
  if (!$(`#${id}`).open) $(`#${id}`).showModal();
}
// act gives a dialog other buttons. Whoever uses the keyboard goes on from the
// one that changes nothing.
function act(id, ...buttons) {
  const row = $(`#${id} .actions`), had = row.contains(document.activeElement);
  row.replaceChildren(...buttons.filter(Boolean));
  if ($(`#${id}`).open && (had || document.activeElement === document.body)) row.querySelector(".away")?.focus({ preventScroll: true });
}
function complain(id, error) {
  $(`#${id}-error`).textContent = error ? sentence(error) : "";
  $(`#${id}-error`).hidden = !error;
}
const shut = (id, label = "Cancel") => button(label, () => $(`#${id}`).close(), { className: "away" });

/* What is at Cloudflare */

async function loadCloud() {
  const nr = ++clouds;
  try {
    const now = await api("GET", "/api/cloudflare");
    if (nr !== clouds) return;
    cloud = now;
  } catch { return; } // the list says so when the panel is gone
  cloud.links ??= [];
  strays = (cloud.strays ?? []).map((w) => ({
    stray: true, state: { git: {}, lastActive: w.modified },
    project: { name: w.name, status: "live", domain: w.hosts?.[0], purpose: "A Worker at Cloudflare that belongs to no project here." },
  }));
  if (cloud.error) warn(`Cloudflare can't be asked: ${cloud.error}`);
  if (!here && entries.length) render();
}

// refresh looks at one project again.
async function refresh(n) {
  const nr = ++looks;
  latest.set(n, nr);
  looking.add(n);
  if (!here) details(false);
  try {
    const now = await api("GET", at2("projects", n)), i = entries.findIndex((x) => name(x) === n);
    if (latest.get(n) !== nr) return;
    if (i >= 0) entries[i] = now;
  } catch { /* it stays as it was seen last */ }
  if (latest.get(n) !== nr) return;
  looking.delete(n);
  if (here) drawWork();
  else render();
}

// fix is the button beside what is wrong with a project.
function fix(e, kind) {
  const n = name(e), busy = looking.has(n);
  switch (kind) {
    case "unpushed": return button("Push…", () => openPush(n));
    case "leftover": return button("Push…", () => openPush(n, true));
    case "onlyhere": return button("Back up…", () => openPush(n));
    case "nogit": return button("Set up git…", () => openPush(n));
    case "empty": case "gone": return button("Archive", () => archive(e));
    case "down": return button(busy ? "Checking…" : "Check again", () => refresh(n), { disabled: busy });
  }
  return null;
}

async function archive(e) {
  try {
    await put(e, { status: "archived", kind: e.project.kind || "tool" });
    tell(`${name(e)} is in the archive now. Edit it to bring it back.`);
    render();
  } catch (err) {
    warn(`${name(e)} can't be archived: ${err.message}`);
    if (err.status === 409) load(false);
  }
}

// drawOnline draws the buttons in the workspace's bar.
function drawOnline(e) {
  const g = e?.state.git ?? {}, j = jobs.get(here), failed = unread.has(here);
  $("#push").hidden = !e?.state.exists || e.state.empty;
  $("#push").replaceChildren(g.unsafe?.length || g.lastCommit ? (g.remotes || g.unsafe?.length ? "Push" : "Back up") : "Set up git",
    g.remotes && g.unpushed ? el("span", { textContent: g.unpushed, title: `${several(g.unpushed, "commit")} on this branch` }) : "");
  $("#deploy").hidden = !e?.state.worker && !j;
  $("#deploy").textContent = running(here) ? "Deploying…" : failed ? "Deploy failed" : "Deploy";
  $("#deploy").classList.toggle("failed", failed);
}
$("#push").addEventListener("click", () => openPush(here));
$("#deploy").addEventListener("click", () => openDeploy(here));

/* The token */

let next = null; // what waits for it
async function askToken(f) {
  if (!cloud.newToken) await loadCloud();
  next = f;
  $("#token form").reset();
  $("#token-link").href = cloud.newToken;
  complain("token");
  $("#token").showModal();
}
$("#token form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const token = $("#token form").token.value.trim(), save = $("#token .go");
  if (!token) return complain("token", "Paste the token first.");
  complain("token");
  save.disabled = true;
  save.textContent = "Trying it…";
  try {
    await api("PUT", "/api/cloudflare", { token });
    const open = $("#token").open; // otherwise the owner went away meanwhile
    $("#token").close();
    $("#token form").reset();
    loadCloud();
    if (open) next?.();
  } catch (err) {
    complain("token", err.message);
  }
  save.disabled = false;
  save.textContent = "Save";
});

/* Deploying */

let deploying = null; // what the dialog shows: { n, plan, wait, error, view }
const running = (n) => jobs.has(n) && !jobs.get(n).ended;

function openDeploy(n) {
  deploying = { n };
  if (!running(n) && !unread.delete(n)) return plan();
  drawJob();
  redraw();
}
$("#deploying").addEventListener("close", () => { deploying = null; });

async function plan() {
  const d = deploying = { n: deploying.n, wait: true };
  drawPlan();
  progress(() => deploying === d && d.wait, "Getting the program that puts projects online", "about 0.5 GB of the disk", (text) => { d.says = text; drawPlan(); });
  try {
    d.plan = await api("GET", at2("deploy", d.n, "/plan"));
  } catch (err) {
    if (err.status === 428 && deploying === d) {
      $("#deploying").close();
      return askToken(() => openDeploy(d.n));
    }
    d.error = err.message;
  }
  d.wait = false;
  if (deploying === d) drawPlan();
}

function drawPlan() {
  const { n, plan: p, wait, says, error } = deploying, title = `Deploy ${n}`;
  const other = wait ? null : button("Change the token…", () => { $("#deploying").close(); askToken(() => openDeploy(n)); }, { className: "side" });
  if (!p) {
    return compose("deploying", title, [wait && text(says ?? "Looking at the project and at Cloudflare…", "dim")], error,
      other, shut("deploying"), error && button("Look again", plan, { className: "go" }));
  }
  const go = button("Deploy", () => start({ seen: p.id }), { className: "go", disabled: !!p.warnings });
  const ticks = (p.warnings ?? []).map((w) => tick(w, () => { go.disabled = ticks.some((t) => !t.firstChild.checked); }));
  const facts = {
    "Goes to": p.addresses?.join("\n"),
    Worker: `${p.worker} (${p.online ? `changed ${ago(p.online)}` : "new"})`,
    Version: [p.commit, p.dirty && `${several(p.dirty, "file")} with changes that aren't committed`].filter(Boolean).join("\nand "),
    Steps: p.steps.join(" → "),
  };
  compose("deploying", title, [
    el("dl", {}, ...Object.entries(facts).filter(([, v]) => v).flatMap(([k, v]) => [el("dt", { textContent: k }), el("dd", { textContent: v })])),
    ...ticks, ...(p.notes ?? []).map((x) => text(x, "dim")),
  ], "", other, shut("deploying"), go);
}

async function start(order) {
  const d = deploying;
  for (const b of $("#deploying .actions").children) b.disabled = true;
  try {
    jobs.set(d.n, await api("POST", at2("deploy", d.n), order));
    orders.set(d.n, order);
    d.view = null;
    if (deploying === d) drawJob();
    follow(d.n);
  } catch (err) {
    if (deploying !== d) return warn(`${d.n} isn't deployed: ${err.message}`);
    d.error = err.message;
    d.plan = null;
    drawPlan();
  }
}

// follow asks how a deployment goes, until it has ended.
async function follow(n) {
  clearTimeout(timers.get(n));
  let j = null;
  try {
    j = await api("GET", at2("deploy", n));
  } catch { /* the panel is gone, maybe only for a moment */ }
  const before = running(n) ? jobs.get(n) : null;
  if (j && !j.steps && before) j = { ...before, ended: true, error: "abgen was started again in the meantime. Look again to see what is online." };
  if (j?.steps && j.error && !jobs.has(n)) unread.add(n); // it failed before this page was there
  if (j?.steps) jobs.set(n, j);
  if (before && j?.ended) ended(n, j);
  clearTimeout(timers.get(n));
  if (running(n)) timers.set(n, setTimeout(follow, j ? 1000 : 3000, n));
  if (deploying?.n === n && deploying.view) drawJob();
  if (here === n) drawWork();
}

function ended(n, j) {
  refresh(n);
  if (j.online) loadCloud();
  if (deploying?.n === n && deploying.view) return;
  if (j.error) {
    unread.add(n);
    warn(`${n}: ${j.error}`, 20);
  } else tell([`${n} is online${j.host ? ` at ${j.host}` : ""}.`, j.note].filter(Boolean).join(" "));
}

const OFFERS = { notests: ["Deploy without the tests", { noTests: true }], overwrite: ["Deploy anyway", { overwrite: true }] };
const MARKS = { done: "✓", failed: "✕", skipped: "–" };

// drawJob changes only what is new, so that the output can be read and copied.
function drawJob() {
  const d = deploying, { n } = d, j = jobs.get(n);
  if (!d.view) {
    d.view = { end: el("div", { className: "what", role: "status" }), steps: el("ul", { className: "steps" }), out: el("pre", { className: "lines", tabIndex: 0, ariaLabel: "Output" }) };
    compose("deploying", `Deploying ${n}`, Object.values(d.view), "");
    d.drawn = "";
  }
  const { end, steps, out } = d.view, low = out.scrollHeight - out.scrollTop - out.clientHeight < 40;
  if (out.textContent !== (j.output ?? "")) {
    out.textContent = j.output ?? "";
    if (low) out.scrollTop = out.scrollHeight;
  }
  const add = j.ended && j.online && linkable(j.host) && !linkTo(j.host), now = JSON.stringify([{ ...j, output: "" }, add]);
  if (now === d.drawn) return;
  d.drawn = now;
  steps.replaceChildren(...j.steps.map((s) => el("li", { className: s.state ?? "" },
    s.state === "doing" ? el("i", { className: "dot working" }) : el("span", { textContent: MARKS[s.state] ?? "·", ariaHidden: "true" }), s.name)));
  inStep();
  $("#deploying-title").textContent = j.ended && j.online ? `${n} is online` : `Deploying ${n}`;
  end.replaceChildren(...[j.address && el("a", { href: j.address, target: "_blank", rel: "noreferrer", textContent: j.address }), j.note && text(j.note)].filter(Boolean));
  end.hidden = !end.childNodes.length;
  complain("deploying", j.error);
  const order = orders.get(n), [label, more] = (order && OFFERS[j.offer]) ?? ["Look again", null];
  act("deploying", ...(!j.ended ? [
    button("Stop", () => halt(n), { disabled: !!j.fixed, title: j.fixed ? "It is on its way to Cloudflare." : "" }),
    shut("deploying", "Hide"),
  ] : j.online ? [
    add ? button(`Add to ${cloud.front}…`, () => askLink(n, j.host)) : null, shut("deploying", "Close"),
  ] : [
    shut("deploying", "Close"), button(label, () => (more ? start({ ...order, ...more }) : plan()), { className: "go" }),
  ]));
}

async function halt(n) {
  try {
    await api("DELETE", at2("deploy", n));
  } catch (err) {
    if (deploying?.n === n) complain("deploying", err.message);
  }
  follow(n);
}

/* Links on the front page */

const linkTo = (host) => cloud.links.find((l) => l.url.toLowerCase().replace(/\/$/, "") === `https://${host}`);
const linkable = (host) => !!host && !!cloud.front && cloud.ready && !cloud.error && ![cloud.front, `www.${cloud.front}`].includes(host);

// onFront says whether a project is linked to, with the button to change that.
function onFront(e) {
  const d = e.project.domain, l = linkTo(d);
  if (e.project.status !== "live" || !linkable(d)) return null;
  return el("span", { className: "uses" }, l ? l.title : "No link", l ? button("Take off", () => unlink(l)) : button("Add…", () => askLink(name(e), d)));
}

let linking = "";
function askLink(n, host) {
  linking = `https://${host}/`;
  $("#linking-title").textContent = `Add ${n} to ${cloud.front}`;
  $("#linking-what").textContent = `It comes last in the list there, and leads to ${linking}`;
  $("#linking form").title.value = n.charAt(0).toUpperCase() + n.slice(1).replaceAll("-", " ");
  complain("linking");
  $("#linking").showModal();
}
$("#linking form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const go = $("#linking .go"), url = linking;
  go.disabled = true;
  try {
    const links = await api("PUT", "/api/links", { title: $("#linking form").title.value, url });
    cloud.links = links;
    loadCloud(); // one that is under way is from before this
    $("#linking").close();
    tell(`It is on ${cloud.front}. The page shows it within a few minutes.`);
  } catch (err) {
    complain("linking", err.message);
  }
  go.disabled = false;
  relinked();
});

async function unlink(l) {
  try {
    const links = await api("DELETE", `/api/links?${new URLSearchParams({ url: l.url })}`);
    cloud.links = links;
    loadCloud(); // one that is under way is from before this
    tell(`${l.title} is off ${cloud.front}. The page shows that within a few minutes.`);
  } catch (err) {
    warn(`${l.title} stays on ${cloud.front}: ${err.message}`);
  }
  relinked();
}
function relinked() {
  if (deploying?.view) drawJob();
  if (!here) details(false);
}

/* Pushing */

let pushing = null; // what the dialog shows: { n, all, look, error }

// openPush shows what would go to GitHub. With all, other branches are ticked too.
async function openPush(n, all) {
  const p = pushing = { n, all };
  compose("pushing", `Push ${n}`, [text("Looking at the commits…", "dim")], "", shut("pushing"));
  try {
    p.look = await api("GET", at2("push", n));
  } catch (err) {
    p.error = err.message;
  }
  if (pushing === p) drawPush();
}
$("#pushing").addEventListener("close", () => { pushing = null; });

function drawPush() {
  const p = pushing, { n, look: l, error } = p;
  if (!l) return compose("pushing", `Push ${n}`, [], error, shut("pushing"), button("Look again", () => openPush(n, p.all), { className: "go" }));
  const all = l.branches ?? [], title = l.start ? `Set up git for ${n}` : l.new ? `Back up ${n}` : `Push ${n}`;
  if (!l.start && !all.length) {
    return compose("pushing", title, [
      l.loose ? text(`${several(l.loose, "commit")} of this project ${l.loose === 1 ? "is" : "are"} on no branch, so ${l.loose === 1 ? "it" : "they"} can't go to GitHub, and git may delete ${l.loose === 1 ? "it" : "them"} later. To keep ${l.loose === 1 ? "it" : "them"}, run this in the project's shell: git switch -c NAME. NAME is your choice.`, "warn")
        : text(`Everything that is committed is at GitHub, in ${l.repo}.`),
      l.dirty && text(`${several(l.dirty, "file")} with changes that aren't committed.`, "dim")], "", shut("pushing", "Close"));
  }
  const go = button(l.start ? "Commit and push" : "Push", () => startPush(p, picks.filter((x) => x.checked).map((x) => x.value)), { className: "go" });
  const ready = () => { go.disabled = yes.some((t) => !t.firstChild.checked) || (!l.start && !picks.some((x) => x.checked)); };
  const picks = all.map((b) => el("input", { type: "checkbox", value: b.name, disabled: !!b.behind, checked: !b.behind && (l.new || p.all || !!b.current), onchange: ready }));
  const yes = [l.public && tick("Everybody can read this repo. That's fine for what I push.", ready), l.unknown && tick("GitHub couldn't be asked who can read this repo. Push anyway, even if it's everybody.", ready), l.secrets && tick("I looked at these. They may go to GitHub.", ready)].filter(Boolean);
  compose("pushing", title, [
    text(l.new ? `To a new private repo at GitHub, ${l.repo}.` : `To ${l.repo} at GitHub${l.public ? ", which is public" : l.unknown ? "" : ", which is private"}.`),
    all.some((b) => b.behind) && text("GitHub has commits that aren't here. Get them first: run “git pull” for the project in a terminal on this PC.", "warn"),
    ...all.map((b, i) => b.behind ? el("label", { className: "branch" }, picks[i], el("b", { textContent: b.name }), `${several(b.count, "commit")}, but GitHub has others`) : el("details", { open: all.length === 1 },
      el("summary", {}, el("label", { className: "branch" }, picks[i], el("b", { textContent: b.name }), several(b.count, "commit"))), lines(b.commits, b.count))),
    l.start && text(`The first commit gets ${several(l.count, "file")}:`), l.start && lines(l.files, l.count),
    l.ignore && text(`.gitignore gets these lines, so that they stay out: ${l.ignore.join(", ")}`, "dim"),
    l.dirty && text(`${several(l.dirty, "file")} with changes that aren't committed won't go along.`, "dim"),
    l.loose && text(`${several(l.loose, "commit")} on no branch won't go along either. To keep ${l.loose === 1 ? "it" : "them"}, run this in the project's shell: git switch -c NAME`, "warn"),
    l.secrets && text("This looks secret:", "warn"), l.secrets && lines(l.secrets), ...yes,
  ], "", shut("pushing"), go);
  ready();
}

async function startPush(p, branches) {
  const go = $("#pushing .go");
  for (const x of $("#pushing").querySelectorAll("input, .go")) x.disabled = true;
  go.textContent = "Pushing…";
  try {
    const { address } = await api("POST", at2("push", p.n), { seen: p.look.id, branches });
    if (pushing === p) $("#pushing").close();
    tell(`${p.n} is at GitHub: ${address}`);
  } catch (err) {
    if (pushing === p) {
      Object.assign(p, { look: null, error: err.message }); // part of it may have worked
      drawPush();
    } else warn(`${p.n} isn't pushed: ${err.message}`, 20);
  }
  refresh(p.n);
}

// Enter on a tick isn't a yes to the whole.
for (const id of ["deploying", "pushing"]) $(`#${id} form`).addEventListener("submit", (ev) => ev.preventDefault());
