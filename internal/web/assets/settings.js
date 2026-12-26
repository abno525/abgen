// Settings: what abgen needs on this PC, the logins it works with, where the
// projects are, and whether abgen starts by itself. They open by themselves the
// first time, and while something is missing that no project can do without.
"use strict";

const PARTS = { git: "Git", podman: "Podman", claude: "Claude Code", github: "GitHub", cloudflare: "Cloudflare", deepseek: "DeepSeek" };
const NEEDED = ["git", "podman", "claude"];
const NEXT = {
  programs: ["Install…", () => install("programs")], ids: ["Allow…", () => install("ids")], claude: ["Install…", () => install("claude")],
  identity: ["Set…", askIdentity], github: ["Connect…", connectGitHub],
  cloudflare: ["Connect…", () => askToken(() => lookAt("cloudflare"))], key: ["Add key…", askKey],
};
// Where a key can be ended, and what stops without it.
const KEYS = {
  claude: ["https://claude.ai/settings/claude-code", "Each project then asks you to log in once. A Claude that runs now goes on."],
  cloudflare: ["https://dash.cloudflare.com/profile/api-tokens", "Nothing can be deployed until you connect again. What is online stays online."],
  deepseek: ["https://platform.deepseek.com/api_keys", "No Claude Code with DeepSeek can start here until you add a key again. Those that run now go on."],
};
const parts = {}, tries = {}; // by part: what the server said, and how often it was asked
let job = null, atLogin = null, welcome = false;
let yours = null; // the folder with the projects, and the domain

const link = (href, textContent) => el("a", { href, target: "_blank", rel: "noreferrer", textContent });
const primary = (label) => button(label, null, { type: "submit", className: "go" });
let mainAction = null; // what the smaller dialog does with its main button, or Enter

async function lookAt(id) {
  const nr = tries[id] = (tries[id] ?? 0) + 1;
  parts[id] = { ...parts[id], wait: true };
  drawSettings();
  let now;
  try {
    now = await api("GET", `/api/setup/${id}`);
  } catch (err) {
    now = { state: "broken", note: sentence(err.message) };
  }
  if (tries[id] === nr) parts[id] = now;
  if (id === "github" && now.state !== "broken") gitHub(now.state === "ready"); // offline, it may still be connected
  drawSettings();
  return now;
}
const lookAtAll = () => Promise.all(Object.keys(PARTS).map(lookAt));

function openSettings(hello) {
  welcome = hello;
  compose("settings", welcome ? "Welcome to abgen" : "Settings", [], "", button("Check again", lookAtAll, { className: "side" }), shut("settings", "Close"));
  if (!welcome) $("#settings .away").focus();
  else Object.assign($("#settings-what"), { tabIndex: -1 }).focus(); // a space that was meant for something else mustn't close it
  lookAtAll();
  loadOwn();
  api("GET", "/api/setup/start").then(({ on }) => { atLogin = on; drawSettings(); }, () => {});
  followInstall();
}

async function loadOwn() {
  try {
    yours = await api("GET", "/api/settings");
  } catch { return; } // the list says so when the panel is gone
  drawSettings();
}

// Whoever closes the first page has seen where the projects go.
$("#settings").addEventListener("close", () => {
  if (yours?.first) api("PUT", "/api/settings", { projects: yours.projects, domain: yours.domain }).then(loadOwn, (err) => warn(`The folder for your projects isn't there yet: ${err.message}`));
});

function drawSettings() {
  if (!$("#settings").open) return;
  const box = $("#settings-what"), at = box.contains(document.activeElement) ? document.activeElement.dataset.id : null;
  const row = (id) => {
    const p = parts[id] ?? {}, [label, act] = NEXT[p.next] ?? [], busy = job && !job.ended && job.what === p.next;
    const [mark, says] = !p.state ? ["…", "Looking"] : p.state === "ready" ? ["✓", "Ready"] : p.needed || p.state === "broken" ? ["!", "Needs you"] : ["○", "Not used yet"];
    return el("li", {},
      el("i", { className: `mark${mark === "!" ? " warn" : ""}`, textContent: mark, title: says, role: "img", ariaLabel: says }),
      el("b", { textContent: PARTS[id] }), el("span", { textContent: p.note ?? "Looking…" }),
      el("div", {}, p.key ? named(button("Remove…", () => forgetKey(id), { className: "plain" }), `${id} remove`) : null,
        act ? named(button(busy ? "Installing…" : p.key ? "Change…" : label, act, { className: p.needed ? "go" : "" }), id) : null));
  };
  const named = (b, id, title = PARTS[id.split(" ")[0]]) => { b.dataset.id = id; b.ariaLabel = `${title}: ${b.textContent}`; return b; };
  const mine = (id, title, note, label, act) => el("li", {}, el("i"), el("b", { textContent: title }), el("span", { textContent: note }), el("div", {}, named(button(label, act, { disabled: !yours }), id, title)));
  const start = tick("Start abgen when I log in", (ev) => turnStart(ev.target));
  Object.assign(start.firstChild, { checked: !!atLogin, disabled: atLogin === null });
  start.firstChild.dataset.id = "start";
  const missing = NEEDED.some((id) => parts[id]?.needed);
  box.replaceChildren(...[
    welcome ? text(missing ? "Before you can work on a project, this PC needs the things marked with “!”." : "Everything abgen needs is here. Close this, and write down what you want to make.") : null,
    el("h3", { textContent: "Needed" }), el("ul", { className: "parts" }, ...NEEDED.map(row)),
    el("h3", { textContent: "When you want them" }), el("ul", { className: "parts" }, ...Object.keys(PARTS).filter((id) => !NEEDED.includes(id)).map(row)),
    el("h3", { textContent: "Your projects" }), el("ul", { className: "parts" },
      mine("folder", "Folder", yours ? `They are in ${yours.projects}.` : "Looking…", "Change…", askFolder),
      mine("domain", "Domain", !yours ? "Looking…" : yours.domain ? `New sites get an address like name.${yours.domain}.` : "None. New sites get a free address from Cloudflare.", yours?.domain ? "Change…" : "Set…", askDomain),
      mine("environments", "Environments", "Containers, conversations, logins and downloads.", "Show…", showEnvironments)),
    start, el("p", { className: "made" }, el("a", { href: "licenses.txt", target: "_blank", textContent: "What abgen is made of" })),
  ].filter(Boolean));
  if (at) (box.querySelector(`[data-id="${at}"]`) ?? $("#settings .away")).focus({ preventScroll: true });
}

async function turnStart(box) {
  box.disabled = true;
  complain("settings");
  try {
    ({ on: atLogin } = await api("PUT", "/api/setup/start", { on: box.checked }));
  } catch (err) {
    complain("settings", err.message);
  }
  drawSettings();
}

/* The smaller dialog: one thing at a time */

let dialogue = null; // which one it is. Answers for an earlier one are dropped.
function small(title, content, error, ...actions) {
  compose("setting", title, content, error, ...actions);
}
function begin(kind, main) {
  mainAction = main;
  return dialogue = { kind };
}
$("#setting").addEventListener("close", () => {
  if ($("#setting").open) return; // the next one opened before this event came
  if (dialogue?.kind === "github" && dialogue.waits) api("DELETE", "/api/setup/github/login").catch(() => {});
  dialogue = mainAction = null;
});
$("#setting form").addEventListener("submit", (ev) => { ev.preventDefault(); mainAction?.(); });
$("#settings form").addEventListener("submit", (ev) => ev.preventDefault());

// saving does something with the main button, which waits meanwhile.
async function saving(a, label, f) {
  const go = $("#setting .go"), was = go.textContent;
  complain("setting");
  go.disabled = true;
  go.textContent = label;
  try {
    await f();
    if (dialogue === a) $("#setting").close();
    return true;
  } catch (err) {
    if (dialogue === a) complain("setting", err.message);
  }
  go.disabled = false;
  go.textContent = was;
  return false;
}

const field = (label, props) => el("label", {}, label, el("input", { autocomplete: "off", spellcheck: false, ...props }));

/* Installing */

const INSTALLS = {
  programs: ["Install programs", "abgen runs this. Your desktop asks for your password first."],
  ids: ["Let your user run containers", "abgen runs this. It gives your user a range of ids that only containers use. Your desktop asks for your password first."],
  claude: ["Install Claude Code", "abgen runs Anthropic's installer. It puts Claude Code into your home folder."],
};

async function install(what) {
  const a = begin("install", () => startInstall(a, what)), [title, how] = INSTALLS[what];
  if (job && !job.ended) return drawInstall();
  small(title, [text("Looking…", "dim")], "", shut("setting"));
  let plan;
  try {
    plan = await api("GET", `/api/setup/plan/${what}`);
  } catch (err) {
    if (dialogue === a) complain("setting", err.message);
    return;
  }
  if (dialogue !== a) return;
  small(title, [
    what === "programs" && text(`Missing on this PC: ${(plan.names ?? []).join("; ")}.`),
    ...(plan.command ? [text(how), lines([plan.command]), text("You can also run it in a terminal yourself, and then choose “Check again”.", "dim")]
      : [text("abgen doesn't know how to install programs on this Linux. Install them the way you usually do, and then choose “Check again”.")]),
  ], "", shut("setting", plan.command ? "Cancel" : "Close"), plan.command ? primary(what === "ids" ? "Allow" : "Install") : null);
}

async function startInstall(a, what) {
  const go = $("#setting .go");
  go.disabled = true;
  try {
    job = await api("POST", "/api/setup/job", { what });
  } catch (err) {
    if (dialogue === a) complain("setting", err.message);
    go.disabled = false;
    return;
  }
  followInstall();
}

// followInstall follows an installation until it ends, also while no dialog shows it.
let following = false;
async function followInstall() {
  if (following) return;
  following = true;
  let ran = !!job && !job.ended;
  try {
    for (;;) {
      const was = job;
      try {
        job = await api("GET", "/api/setup/job");
      } catch (err) {
        if (!ran) throw err;
        await new Promise((ok) => setTimeout(ok, 2000)); // abgen may just be started again
        continue;
      }
      if (ran && !job.what) job = { what: was.what, ended: true, output: was.output, error: "The panel was started again meanwhile, so it isn't known how this ended. Close this, and choose “Check again”." };
      if (!job.what || (job.ended && !ran)) break; // an old one
      ran = true;
      if (dialogue?.kind === "install") drawInstall();
      drawSettings();
      if (job.ended) {
        lookAtAll();
        break;
      }
      await new Promise((ok) => setTimeout(ok, 700));
    }
  } catch { /* the panel is gone, and the list says so */ }
  following = false;
}

function drawInstall() {
  const [title] = INSTALLS[job.what];
  if (job.ended && !job.error) return $("#setting").close();
  let out = $("#setting pre");
  if (!out) small(title, [out = el("pre", { className: "lines", tabIndex: 0, ariaLabel: "Output" })], "", shut("setting", "Hide"));
  const low = out.scrollHeight - out.scrollTop - out.clientHeight < 40;
  out.textContent = job.output || (job.ended ? "" : "Waiting…");
  out.hidden = !out.textContent;
  if (low) out.scrollTop = out.scrollHeight;
  if (!job.ended) return;
  complain("setting", job.error);
  const { what } = job;
  mainAction = () => install(what);
  act("setting", shut("setting", "Close"), primary("Try again"));
}

/* GitHub */

async function connectGitHub() {
  const a = begin("github", connectGitHub), title = "Connect GitHub";
  small(title, [text("Asking GitHub for a code…", "dim")], "", shut("setting"));
  a.waits = true;
  let l;
  try {
    l = await api("POST", "/api/setup/github/login");
    if (dialogue !== a) return;
    const copy = button("Copy", async () => {
      try { await navigator.clipboard.writeText(l.code); copy.textContent = "Copied"; } catch { copy.textContent = "Select it and press Ctrl+C"; }
    });
    small(title, [
      el("ol", {}, el("li", {}, "Copy this code: ", el("span", { className: "code" }, el("b", { textContent: l.code }), copy)),
        el("li", {}, link(l.address, "Open this page at GitHub"), " and enter it there."), el("li", { textContent: "Allow “GitHub CLI” to use your account. Then come back." })),
      text("GitHub CLI is GitHub's own program, gh. abgen uses it to back up your projects, and other programs on this PC can use it too.", "dim"),
      text("Waiting for you…", "dim"),
    ], "", shut("setting"));
    while (!l.ended) {
      await new Promise((ok) => setTimeout(ok, 1500));
      if (dialogue !== a) return;
      l = await api("GET", "/api/setup/github/login");
    }
    if (l.error) throw new Error(l.error);
  } catch (err) {
    if (dialogue !== a) return;
    a.waits = false;
    return small(title, [], err.message, shut("setting"), primary("Try again"));
  }
  a.waits = false;
  if (dialogue === a) $("#setting").close();
  lookAt("github");
  lookAt("git");
}

/* Who the owner is, for git */

async function askIdentity() {
  const who = field("Name", { maxLength: 100, placeholder: "Ann Lee" }), mail = field("Email", { maxLength: 200, placeholder: "ann@example.org" });
  const a = begin("identity", async () => {
    if (await saving(a, "Saving…", () => api("PUT", "/api/setup/git/who", { name: who.lastChild.value, email: mail.lastChild.value }))) lookAt("git");
  });
  small("Who are you?", [text("Git writes this into every version of your projects, on this PC and at GitHub. In a public repo, everybody can read it."), who, mail], "", shut("setting"), primary("Save"));
  who.lastChild.focus();
  const at = await api("GET", "/api/setup/git/who").catch(() => ({}));
  if (dialogue !== a || !at.email || who.lastChild.value || mail.lastChild.value) return;
  who.lastChild.value = at.name;
  mail.lastChild.value = at.email;
  mail.after(text("This address is GitHub's own for you. It keeps your real one private.", "dim"));
}

/* The folder and the domain. A change makes the panel put itself together again. */

const reopen = () => location.replace(`/?settings${location.hash}`);

function askFolder() {
  const folder = field("Folder", { maxLength: 500, value: yours.projects });
  const a = begin("folder", async () => {
    if (await saving(a, "Saving…", () => api("PUT", "/api/settings", { projects: folder.lastChild.value, domain: yours.domain }))) reopen();
  });
  small("The folder for your projects", [
    text("abgen makes new projects there. Folders that are in it already show up in the list, and stay as they are."),
    folder, text("Take one that is only for projects: an agent gets all of a project's folder. If it isn't there yet, abgen makes it.", "dim"),
  ], "", shut("setting"), primary("Save"));
  folder.lastChild.select();
}

function askDomain() {
  const domain = field("Domain", { maxLength: 200, value: yours.domain, placeholder: "example.org" });
  const a = begin("domain", async () => {
    if (await saving(a, "Saving…", () => api("PUT", "/api/settings", { projects: yours.projects, domain: domain.lastChild.value }))) reopen();
  });
  small("Your domain", [
    text("With a domain of your own, new sites get an address below it, such as name.example.org. It has to be in the Cloudflare account that you connect."),
    domain, text("Without one, new sites get a free address that ends with workers.dev. Projects that you have keep their address.", "dim"),
  ], "", shut("setting"), primary("Save"));
  domain.lastChild.select();
}

/* Environments: what abgen keeps for a project outside its folder. */

const amount = (n) => (n >= 1e9 ? `${(n / 1e9).toFixed(1)} GB` : `${Math.ceil(n / 1e6)} MB`);

async function showEnvironments() {
  const a = begin("environments", null), title = "Environments";
  small(title, [text("Looking…", "dim")], "", shut("setting", "Close"));
  let all;
  try {
    all = await api("GET", "/api/environments") ?? [];
  } catch (err) {
    if (dialogue === a) complain("setting", err.message);
    return;
  }
  if (dialogue !== a) return;
  const sum = all.reduce((n, e) => n + e.home + e.downloads, 0);
  small(title, [
    text(all.length ? `Each project that you opened has one: a home folder with conversations, Claude's login and what the agents installed, and downloads. Together they take ${amount(sum)}. A project itself stays when you remove its environment.` : "No project has one yet. It is made when you open a project."),
    all.length ? el("ul", { className: "parts environments" }, ...all.map((e) => el("li", {},
      el("b", { textContent: e.name }),
      el("span", { textContent: [`${amount(e.home)}${e.downloads ? `, and ${amount(e.downloads)} of downloads` : ""}`, e.gone ? "the project isn't here any more" : e.open ? "open now" : `used ${ago(e.used)}`].join(" · ") }),
      el("div", {}, Object.assign(button("Remove…", () => askDiscard(e, showEnvironments)), { ariaLabel: `${e.name}: Remove…` }))))) : null,
  ], "", shut("setting", "Close"));
}

// askDiscard asks before an environment goes. back is where Cancel leads.
function askDiscard(e, back = () => $("#setting").close()) {
  const n = e.name, keep = tick("Keep the conversations with the agents"), s = work.get(n);
  keep.firstChild.checked = !e.gone;
  const a = begin("discard", async () => {
    if (!await saving(a, "Removing…", () => api("DELETE", `/api/environments/${encodeURIComponent(n)}`, { keep: keep.firstChild.checked }))) return;
    work.delete(n);
    changes++;
    if (here === n) go("");
    tell(`${n}'s environment is removed.${e.gone ? "" : " It gets a new one when you open it."}`);
    poll();
    back();
  });
  small(`Remove ${n}'s environment?`, [
    text(e.gone ? "The project isn't here any more, and this is what is left of it." : "The project's folder stays as it is. When you open it again, it gets a new environment."),
    text(`What goes: ${[s && "its container with everything that runs in it", "what the agents installed there", "Claude's login"].filter(Boolean).join(", ")}, and ${e.downloads ? `${amount(e.downloads)} of ` : ""}downloads.`),
    s && text(s.agent === "working" ? "An agent is working in it right now." : "It is open now.", "warn"),
    keep, text("The downloads are deleted. The rest goes to the trash of your desktop, and takes up space until you empty that.", "dim"),
  ], "", button("Cancel", () => back(), { className: "away" }), button("Remove", () => mainAction(), { className: "bad go" }));
}

/* Keys */

function askKey() {
  const key = field("Key", { type: "password", maxLength: 300 });
  const a = begin("key", async () => {
    if (await saving(a, "Trying it…", () => api("PUT", "/api/setup/keys/deepseek", { key: key.lastChild.value }))) lookAt("deepseek");
  });
  small("Connect DeepSeek", [
    el("ol", {}, el("li", {}, link(KEYS.deepseek[0], "Open this page at DeepSeek"), ". You pay there for what you use."), el("li", { textContent: "Press “Create new API key”, copy the key, and paste it here." })),
    key, text("It stays on this PC, in ~/.config/abgen. Only the Claude Code that works with DeepSeek gets it.", "dim"),
  ], "", shut("setting"), primary("Save"));
  key.lastChild.focus();
}

function forgetKey(id) {
  const [where, then] = KEYS[id];
  const a = begin("forget", async () => {
    if (!await saving(a, "Removing…", () => api("DELETE", `/api/setup/keys/${id}`))) return;
    lookAt(id);
    if (id === "cloudflare") loadCloud();
  });
  small(`Remove the key for ${PARTS[id]}?`, [text(then), el("p", { className: "dim" }, "This only deletes it from this PC. To end the key itself, ", link(where, `go to ${PARTS[id]}`), ".")], "", shut("setting"), primary("Remove"));
}

$("#settings-open").addEventListener("click", () => openSettings(false));
addEventListener("DOMContentLoaded", async () => {
  if (location.search === "?settings") {
    history.replaceState(null, "", "/" + location.hash);
    return openSettings(false);
  }
  lookAt("github"); // for the form
  if (location.hash.length > 1) return; // on the way to a project
  const [, ...now] = await Promise.all([loadOwn(), ...NEEDED.map(lookAt)]);
  const hello = () => { if ((yours?.first || now.some((p) => p.needed)) && !$("dialog[open]")) openSettings(true); };
  // Whoever began to write an idea meanwhile isn't interrupted.
  if (!$("#new").contains(document.activeElement)) return hello();
  $("#new").addEventListener("focusout", function left() {
    setTimeout(() => { // the form keeps the focus while another window is used
      if ($("#new").contains(document.activeElement)) return;
      $("#new").removeEventListener("focusout", left);
      hello();
    });
  });
});
