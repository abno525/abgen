#!/usr/bin/python3
"""documents PORT shows a project's papers and notes in the preview. LaTeX is
typeset again whenever a file changes, but only what somebody looks at. Nothing
in the project changes, unless its own latexmkrc says where the PDFs go.

documents --any succeeds if the project is one of documents, not of code."""

import hashlib
import html
import json
import os
import re
import shutil
import signal
import stat
import subprocess
import sys
import threading
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, quote, unquote, urlencode, urlsplit

ROOT = os.getcwd()
HERE = os.path.dirname(os.path.realpath(__file__))
OUT = os.path.expanduser("~/.abgen/documents")
LIMIT = float(os.environ.get("DOCUMENTS_LIMIT", 180))  # seconds for one document
MOST = 20000  # files looked at

SKIP = {"node_modules", "vendor", "target", "dist", "build", "venv", "__pycache__"}
PARTS = (".tex", ".bib", ".sty", ".cls")
SOURCES = PARTS + (".bst", ".pdf", ".png", ".jpg", ".jpeg", ".eps", ".csv", ".dat", ".tikz", "latexmkrc")
ABOUT = {"readme.md", "agents.md", "claude.md", "license.md", "changelog.md", "contributing.md"}  # not what the project is for
CODE = (".c .cc .cpp .cs .css .go .h .hs .html .java .js .jsx .kt .lua .mjs .php .pl .ps1 .py .rb .rs .scss .sh .svelte .swift"
        " .tf .ts .tsx .vue .yaml .yml .zig").split()
RC = (".latexmkrc", "latexmkrc")

CLASS = re.compile(r"\\documentclass\b")
COMMENT = re.compile(r"(?<!\\)%.*")
MAGIC = re.compile(r"^%\s*!\s*TEX\s+(?:TS-)?program\s*=\s*(\w+)", re.I | re.M)
UNICODE = re.compile(r"\\(?:usepackage|RequirePackage)\s*(?:\[[^\]]*\])?\s*\{[^}]*\b(?:fontspec|polyglossia|unicode-math)\b")
WRONG = re.compile(r"^(?:\./)?([^:\n]+\.\w+):(\d+): (.+)$", re.M)
FOLDERS = re.compile(r"^Latexmk: .*aux dir.*out dir.*:\s*'([^']*)',\s*'([^']*)'", re.M | re.I)
SIZE = re.compile(r"^Page\s+(\d+) size:\s+([\d.]+) x ([\d.]+)", re.M)
TURNED = re.compile(r"^Page\s+(\d+) rot:\s+(\d+)", re.M)


def walk():
    seen = 0
    for folder, dirs, names in os.walk(ROOT):
        dirs[:] = sorted(d for d in dirs if d[0] != "." and d not in SKIP)
        yield folder, names
        seen += len(names)
        if seen > MOST:
            return


def files():
    """What documents are made of, and when each file changed."""
    out = {}
    for folder, names in walk():
        for f in names:
            if not f.lower().endswith(SOURCES + (".md",)) or (f[0] == "." and f not in RC):
                continue
            path = os.path.join(folder, f)
            try:
                at = os.stat(path)
            except OSError:
                continue
            if stat.S_ISREG(at.st_mode):
                out[os.path.relpath(path, ROOT)] = at.st_mtime_ns
    return out


def text(path):
    try:
        with open(os.path.join(ROOT, path), encoding="utf-8", errors="replace") as f:
            return f.read(1 << 20)
    except OSError:
        return ""


known = {}  # by path: when it changed, and whether it is a document of its own


def whole(path, at):
    """A .tex file with a class. The others are parts."""
    if known.get(path, (0,))[0] != at:
        known[path] = (at, bool(CLASS.search(COMMENT.sub("", text(path)))))
    return known[path][1]


def stem(path):
    return os.path.splitext(os.path.basename(path))[0]


def documents(all):
    """What there is to see, the newest change first."""
    tex = {p for p in all if p.endswith(".tex") and whole(p, all[p])}
    parts = [(p, at) for p, at in all.items() if p.endswith(PARTS) and p not in tex]
    made = {stem(p) for p in tex}  # their PDFs are no documents of their own
    out = []
    for p, at in all.items():
        kind, newest, late = "", at, False
        if p in tex:
            kind, folder = "tex", os.path.join(os.path.dirname(p), "")
            newest = max([at] + [t for part, t in parts if part.startswith(folder)])
        elif p.lower().endswith(".pdf") and stem(p) not in made:
            kind = "pdf"
        elif p.lower().endswith(".md"):
            kind, late = "note", os.path.basename(p).lower() in ABOUT
        if kind:
            order = (late, -(newest // 10**9), ("tex", "pdf", "note").index(kind), -at, p)
            out.append((order, {"path": p, "kind": kind}))
    return [d for _, d in sorted(out, key=lambda x: x[0])]


def anything():
    """More documents than code. Elsewhere, the project's own server needs the port."""
    papers = code = 0
    for _, names in walk():
        for f in map(str.lower, names):
            papers += f.endswith((".tex", ".pdf", ".md")) and f not in ABOUT
            code += os.path.splitext(f)[1] in CODE
    return papers > code


def run(args, limit, cwd=None, **more):
    """Runs a program, and ends all that it started if it takes too long."""
    p = subprocess.Popen(args, cwd=cwd, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, start_new_session=True, **more)
    try:
        out, _ = p.communicate(timeout=limit)
        return p.returncode, out
    except subprocess.TimeoutExpired:
        os.killpg(p.pid, signal.SIGKILL)
        return None, p.communicate()[0]


def engine(path, all):
    source = text(path)
    if m := MAGIC.search(source):
        name = m[1].lower()
    else:
        folder = os.path.join(os.path.dirname(path), "")
        near = [source] + [text(p) for p in all if p.endswith((".sty", ".cls")) and p.startswith(folder) and stem(p) in source]
        name = "xelatex" if any(UNICODE.search(COMMENT.sub("", s)) for s in near) else ""
    return {"xelatex": "-pdfxe", "lualatex": "-pdflua"}.get(name, "-pdf")


def wrong(code, said):
    """What to tell about a run that failed."""
    if code is None:
        return f"This took more than {LIMIT:.0f} seconds, so it was stopped."
    found = []
    for m in WRONG.finditer(said):
        line = f"{m[1]}, line {m[2]}: {m[3]}"
        # TeX shows the place in the next lines: "l.12 \wrong".
        if (at := re.search(rf"^l\.{m[2]} (.*)$", said[m.end():m.end() + 600], re.M)) and at[1].strip():
            line += f"\n    {at[1].strip()}"
        if line not in found:
            found.append(line)
    if not found:
        found = re.findall(r"^! .+$", said, re.M) or said.strip().splitlines()[-4:]
    more = [f"… and {len(found) - 3} more"] if len(found) > 3 else []
    return "\n".join(found[:3] + more) or "LaTeX failed without a word."


typesetting, drawing = threading.Semaphore(2), threading.Semaphore(4)


class Paper:
    """A LaTeX document, or a PDF that is there already."""

    def __init__(self, path):
        self.path, self.lock, self.busy, self.error = path, threading.Lock(), False, ""
        self.seen = None  # the files as they were the last time
        self.file, self.version, self.pages = "", "", []
        self.out = os.path.join(OUT, hashlib.sha256(path.encode()).hexdigest()[:16])

    def look(self, kind, all):
        with self.lock:
            if kind == "pdf":
                if self.seen != all[self.path]:
                    self.seen = all[self.path]
                    self.show(os.path.join(ROOT, self.path), f"{self.seen:x}")
            elif not self.busy:
                made = {stem(p) for p in all if p.endswith(".tex")}
                now = {p: t for p, t in all.items() if not p.endswith(".md") and not (p.endswith(".pdf") and stem(p) in made)}
                if now != self.seen:
                    self.seen, self.busy = now, True
                    threading.Thread(target=self.typeset, args=(all,), daemon=True).start()
            return {"version": self.version, "pages": self.pages, "busy": self.busy, "error": self.error}

    def show(self, file, version):
        _, out = run(["pdfinfo", "-f", "1", "-l", "99999", file], 20, stderr=subprocess.DEVNULL)
        said = out.decode(errors="replace")
        turned = {n for n, by in TURNED.findall(said) if by in ("90", "270")}
        pages = [[float(h), float(w)] if n in turned else [float(w), float(h)] for n, w, h in SIZE.findall(said)]
        if not pages:
            self.error = self.error or "This PDF can't be read."
            return
        self.file, self.version, self.pages = file, version, pages
        if file.startswith(ROOT):
            self.error = ""

    def typeset(self, all):
        error = "LaTeX couldn't be started."
        made = None
        try:
            with typesetting:
                error, made = self.latexmk(all)
        except OSError as e:
            error = f"LaTeX couldn't be started: {e}"
        finally:
            with self.lock:
                self.busy, self.error = False, error
                if made:
                    old = self.file
                    self.show(*made)
                    if old and old != self.file:
                        for f in os.listdir(self.out):  # the one before may still be on its way to the page
                            if f.startswith("shown-") and os.path.join(self.out, f) not in (old, self.file):
                                os.remove(os.path.join(self.out, f))

    def latexmk(self, all):
        folder, file = os.path.split(os.path.join(ROOT, self.path))
        os.makedirs(self.out, exist_ok=True)
        args = ["latexmk", "-interaction=nonstopmode", "-file-line-error", "-dir-report"]
        own = any(os.path.exists(os.path.join(folder, r)) for r in RC)
        if not own:
            args += [engine(self.path, all), f"-outdir={self.out}"]
        long = {"max_print_line": "2000", "error_line": "254", "half_error_line": "238"}  # no lines cut in two
        code, out = run(args + [f"./{file}" if file[0] == "-" else file], LIMIT, folder, stderr=subprocess.STDOUT, env={**os.environ, **long})
        said = out.decode(errors="replace")
        error = "" if code == 0 else wrong(code, said)
        where = self.out
        if own and (m := FOLDERS.search(said)):
            where = os.path.join(folder, m[2])
        pdf = os.path.join(where, stem(file) + ".pdf")
        try:
            with open(pdf, "rb") as f:
                version = hashlib.file_digest(f, "sha256").hexdigest()[:16]
        except OSError:
            return error or f"LaTeX made no {stem(file)}.pdf.", None
        if version == self.version:
            return error, None
        shown = os.path.join(self.out, f"shown-{version}.pdf")
        shutil.copyfile(pdf, shown)  # LaTeX writes over the other one while this is being read
        return error, (shown, version)


papers, guard = {}, threading.Lock()


def paper(path):
    with guard:
        return papers.setdefault(path, Paper(path))


def note(path):
    try:
        code, out = run(["pandoc", "--from=gfm+yaml_metadata_block", "--to=html5", "--mathml", "--no-highlight", "--", os.path.join(ROOT, path)], 20, stderr=subprocess.DEVNULL)
        if code == 0:
            return out
    except OSError:
        pass
    return f"<pre>{html.escape(text(path))}</pre>".encode()


class Handler(SimpleHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def __init__(self, *args):
        super().__init__(*args, directory=ROOT)

    def log_message(self, *_):
        pass

    def list_directory(self, _):
        self.send_error(404)

    def send(self, body, kind, *headers, status=200):
        self.send_response(status)
        # A note can hold HTML. Scripts in it don't run.
        self.send_header("Content-Security-Policy", "default-src 'self'; img-src 'self' data: https:; style-src 'self' 'unsafe-inline'")
        for k, v in (("Content-Type", kind), ("Content-Length", str(len(body))), ("X-Content-Type-Options", "nosniff"), *headers):
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        url = urlsplit(self.path)
        path, query = unquote(url.path), {k: v[0] for k, v in parse_qs(url.query).items()}
        fresh = ("Cache-Control", "no-store")
        try:
            if path == "/":
                with open(os.path.join(HERE, "page.html"), "rb") as f:
                    return self.send(f.read(), "text/html; charset=utf-8", fresh)
            if path == "/.documents/page.js":
                with open(os.path.join(HERE, "page.js"), "rb") as f:
                    return self.send(f.read(), "text/javascript; charset=utf-8", fresh)
            if path.startswith("/.documents/"):
                return self.document(path.split("/")[2], query, fresh)
            if any(p.startswith(".") for p in path.split("/")):
                return self.send_error(404)
            if self.headers.get("Sec-Fetch-Dest") == "iframe" and any(d["path"] == path[1:] for d in documents(files())):
                self.send_response(302)  # beside a conversation, a document's own address shows it on the page
                self.send_header("Location", f"/?{urlencode({'doc': path[1:]})}")
                self.send_header("Content-Length", "0")
                return self.end_headers()
            super().do_GET()  # a picture in a note
        except (BrokenPipeError, ConnectionResetError):
            self.close_connection = True

    def document(self, what, query, fresh):
        all = files()
        docs = documents(all)
        doc = next((d for d in docs if d["path"] == query.get("doc")), None)
        if what == "state":
            doc = doc or (docs[0] if docs else None)
            if doc:
                doc = {**doc, **(paper(doc["path"]).look(doc["kind"], all) if doc["kind"] != "note" else {"version": f"{all[doc['path']]:x}"})}
            return self.send(json.dumps({"docs": docs, "doc": doc}).encode(), "application/json", fresh)
        if doc and what == "note" and doc["kind"] == "note":
            return self.send(note(doc["path"]), "text/html; charset=utf-8", fresh)
        if doc and doc["kind"] != "note" and (file := paper(doc["path"]).file):
            if what == "pdf":
                with open(file, "rb") as f:
                    name = quote(stem(doc["path"]) + ".pdf")
                    return self.send(f.read(), "application/pdf", fresh, ("Content-Disposition", f"inline; filename*=UTF-8''{name}"))
            if what == "page" and query.get("n", "").isdecimal():
                n = query["n"]
                if query.get("v", "").isalnum() and os.path.exists(at := os.path.join(paper(doc["path"]).out, f"shown-{query['v']}.pdf")):
                    file = at
                with drawing:
                    code, png = run(["pdftocairo", "-png", "-singlefile", "-scale-to-x", "1400", "-scale-to-y", "-1", "-f", n, "-l", n, file, "-"], 60, stderr=subprocess.DEVNULL)
                if code == 0 and png:
                    return self.send(png, "image/png", ("Cache-Control", "max-age=31536000, immutable"))
        self.send_error(404)


if __name__ == "__main__":
    if sys.argv[1:] == ["--any"]:
        sys.exit(0 if anything() else 1)
    server = ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), Handler)
    print("Your papers and notes are in the preview. LaTeX is typeset again when a file changes.", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
