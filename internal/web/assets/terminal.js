// One tab of an open project. It has a page of its own, shown in a frame by the
// panel, because xterm.js needs inline styles.
"use strict";

const q = new URLSearchParams(location.search), kind = q.get("kind") ?? q.get("tab").split("-")[0], host = document.getElementById("t");
const term = new Terminal({
  cursorBlink: true, scrollback: 5000, fontSize: 13, macOptionIsMeta: true,
  fontFamily: '"abgen blocks", "DejaVu Sans Mono", Consolas, monospace',
  theme: { background: "#0b0b0b", foreground: "#ece7e2", cursor: "#ff5f00", selectionBackground: "#b3420088" },
});
const fit = new FitAddon.FitAddon();
term.loadAddon(fit);
term.loadAddon(new WebLinksAddon.WebLinksAddon((_, url) => follow(url)));
term.open(host);
fit.fit();
// A click on an address of the project shows it in the preview. Others open in a
// tab of the browser. A link whose text isn't its address needs a question first,
// except to Anthropic's own pages: Claude Code's login is such a link.
function follow(url, hidden) {
  if (!q.has("machine") && parent.visit?.(url)) return; // on another machine, localhost is that one
  const known = !hidden || ["https://claude.ai", "https://claude.com"].includes(URL.parse(url)?.origin);
  if (known || confirm(`Open ${url}?`)) open(url, "_blank", "noopener");
}
term.options.linkHandler = { activate: (_, url) => follow(url, true) };

const enc = new TextEncoder();
let plain = q.has("old"); // this tab's tmux doesn't know the sign before a paste, or there is none
let ws = null, ended = false, tries = 0, timer = 0;
const note = (s) => term.write(`\r\n\x1b[2m${s.replaceAll("\n", "\r\n")}\x1b[0m\r\n`);
const send = (data) => { if (ws?.readyState === WebSocket.OPEN) ws.send(data); };

function connect() {
  clearTimeout(timer);
  ended = false;
  const path = [q.get("name"), q.get("tab")].map(encodeURIComponent).join("/");
  const s = ws = new WebSocket(`ws://${location.host}/api/work/${path}?cols=${term.cols}&rows=${term.rows}`);
  s.binaryType = "arraybuffer";
  s.onopen = () => {
    term.reset();
    if (q.has("machine")) term.write(`\x1b[2mConnecting to ${q.get("machine")}…\x1b[0m\r\n`); // it may be off, or far away
  };
  s.onmessage = (ev) => {
    if (tries) { tries = 0; said.hidden = true; }
    if (typeof ev.data !== "string") return term.write(new Uint8Array(ev.data));
    ended = true;
    parent.poll?.(); // the tab may be closed
    note(`${JSON.parse(ev.data).end}\nPress Enter to try again.`);
  };
  s.onclose = () => {
    if (ws !== s) return;
    ws = null;
    if (ended) return;
    timer = setTimeout(connect, Math.min(15, 2 ** tries++) * 1000);
    if (tries > 1) say("Not connected. What you type gets lost.", true);
  };
}

term.onData((d) => {
  if (ended && !ws) return d === "\r" && connect();
  const b = enc.encode(d);
  for (let i = 0; i < b.length; i += 16384) send(b.subarray(i, i + 16384));
});
term.onBinary((d) => send(Uint8Array.from(d, (c) => c.charCodeAt(0))));
term.onResize(({ cols, rows }) => send(JSON.stringify({ cols, rows })));
/* Copying and pasting work as in any page */

let held = ""; // what is selected in the tab's program. It shows that by itself.
const said = document.getElementById("said");
function say(text, stays) {
  said.textContent = text;
  said.hidden = false;
  clearTimeout(say.timer);
  if (!stays) say.timer = setTimeout(() => { said.hidden = true; }, 1800);
}
const copy = (text, otherwise) => navigator.clipboard.writeText(text).then(() => say("Copied"), () => say(otherwise));

host.addEventListener("mousedown", () => { held = ""; }, true);
term.attachCustomKeyEventHandler((ev) => {
  const down = ev.type === "keydown", key = ev.ctrlKey && !ev.altKey && !ev.metaKey ? ev.key.toLowerCase() : "";
  if (key === "v") return false; // the browser pastes
  if (ev.key === "F6" && !ev.ctrlKey && !ev.altKey && !ev.shiftKey && parent.leave) {
    ev.preventDefault();
    if (down) parent.leave();
    return false;
  }
  if (key === "c") {
    const text = term.getSelection() || held;
    if (!text && !ev.shiftKey) return true; // it stops the program, as usual
    ev.preventDefault(); // with Shift, the browser would open its inspector
    if (!down) return false;
    if (text) copy(text, "The browser doesn't allow copying");
    term.clearSelection();
    held = ""; // a second Ctrl+C stops the program
    return false;
  }
  if (down && !["Control", "Shift", "Alt", "Meta"].includes(ev.key)) held = "";
  // Shift+Enter is a new line for Claude Code, as in other terminals.
  if (ev.key !== "Enter" || !ev.shiftKey || kind === "shell") return true;
  if (ev.type === "keydown") send(enc.encode("\x1b\r"));
  ev.preventDefault();
  return false;
});
// tmux and Claude copy with this sequence. Only what the person looks at may do
// so, and nothing is ever read back.
term.parser.registerOscHandler(52, (data) => {
  const coded = data.slice(data.indexOf(";") + 1);
  if (coded === "?" || !document.hasFocus()) return true;
  try {
    const text = new TextDecoder().decode(Uint8Array.from(atob(coded), (c) => c.charCodeAt(0)));
    if (text) copy(held = text, "Press Ctrl+C to copy");
  } catch { /* not base64 */ }
  return true;
});

// A machine without tmux says so with this.
term.parser.registerOscHandler(7490, (data) => { plain ||= data === "plain"; return true; });

// A picture is kept in the project's home folder, and its path is typed: Claude
// can't see the clipboard, but takes a path for the picture.
document.addEventListener("paste", async (ev) => {
  if (!plain) send(enc.encode("\x1b[9001~")); // tmux leaves the selection, where the text would get lost
  const picture = [...ev.clipboardData.files].find((f) => f.type.startsWith("image/"));
  if (!picture || ev.clipboardData.getData("text/plain")) return;
  ev.preventDefault();
  ev.stopImmediatePropagation();
  say("Pasting the picture…");
  try {
    const url = await new Promise((ok, no) => { const r = new FileReader(); r.onload = () => ok(r.result); r.onerror = () => no(r.error); r.readAsDataURL(picture); });
    const res = await fetch(`/api/work/${encodeURIComponent(q.get("name"))}/pictures`, {
      method: "POST", headers: { "Content-Type": "application/json", "X-Abgen": "1" }, body: JSON.stringify({ tab: q.get("tab"), data: url.slice(url.indexOf(",") + 1) }),
    });
    const answer = await res.json();
    if (!res.ok) throw new Error(answer.error);
    said.hidden = true;
    term.paste(answer.path + " ");
  } catch (err) {
    say(`The picture can't be pasted: ${err.message}`);
  }
}, true);
let sized = 0; // while the owner drags the line beside it, the program inside needn't draw every step
new ResizeObserver(() => { clearTimeout(sized); sized = setTimeout(() => { if (host.offsetWidth && host.offsetHeight) fit.fit(); }, 60); }).observe(host);
addEventListener("focus", () => term.focus());
if (document.hasFocus()) term.focus(); // the panel chose this tab before the page was there
document.fonts.load('13px "abgen blocks"', "█").catch(() => {}).then(connect); // xterm.js measures each letter once
