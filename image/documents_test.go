package image

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The viewer runs in the container. Here, programs that only look like LaTeX and
// the others take their place, and write down what they were asked.
var standIns = map[string]string{
	"latexmk": `#!/bin/bash
echo "$PWD: $*" >>"$HOME/log"
for a; do case $a in -outdir=*) out=${a#*=} ;; esac; done
if [ -e .latexmkrc ]; then out=pdf; mkdir -p pdf; printf "Latexmk: Normalized aux dir, out dir, out2 dir:\n  'build', 'pdf', 'pdf'\n"; fi
s=$(<"${!#}")
case $s in *SLOW*) sleep 60 ;; esac
name=$(basename "${!#}" .tex); pages=$(grep -c PAGE "${!#}")
[ "$pages" = 0 ] || printf 'PDF %s\n%s' "$pages" "$s" >"$out/$name.pdf"
case $s in *WRONG*) printf './%s:7: Undefined control sequence.\nl.7 \\WRONG\n   here\n./%s:7: Undefined control sequence.\nl.7 \\WRONG\n' "${!#}" "${!#}"; exit 12 ;; esac
`,
	"pdfinfo": `#!/bin/bash
[ "$(head -c 3 "${!#}")" = PDF ] || exit 1
n=$(head -1 "${!#}" | cut -d' ' -f2)
for ((i = 1; i <= n; i++)); do printf 'Page %4d size:  595.276 x 841.89 pts (A4)\nPage %4d rot:   %d\n' $i $i $((i == 2 ? 90 : 0)); done
`,
	"pdftocairo": "#!/bin/bash\necho \"picture $*\"; head -1 \"${@: -2:1}\"\n",
	"pandoc":     "#!/bin/bash\necho \"<h1>note</h1>\"; cat \"${!#}\"\n",
}

type viewer struct {
	t         *testing.T
	dir, home string
	url       string
}

func (v viewer) put(files map[string]string) {
	v.t.Helper()
	for name, s := range files {
		p := filepath.Join(v.dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			v.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			v.t.Fatal(err)
		}
	}
}

func (v viewer) command(args ...string) *exec.Cmd {
	at, _ := filepath.Abs("documents/documents.py")
	cmd := exec.Command("python3", append([]string{"-I", at}, args...)...)
	cmd.Dir = v.dir
	cmd.Env = []string{"PATH=" + v.home + "/bin:" + os.Getenv("PATH"), "HOME=" + v.home, "LC_ALL=C.UTF-8", "DOCUMENTS_LIMIT=1.5"}
	return cmd
}

func view(t *testing.T) viewer {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	v := viewer{t: t, dir: t.TempDir(), home: t.TempDir()}
	os.Mkdir(v.home+"/bin", 0o755)
	for name, s := range standIns {
		if err := os.WriteFile(filepath.Join(v.home, "bin", name), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

func (v *viewer) serve() {
	v.t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		v.t.Fatal(err)
	}
	port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	cmd := v.command(port)
	if err := cmd.Start(); err != nil {
		v.t.Fatal(err)
	}
	v.t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	v.url = "http://127.0.0.1:" + port
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if res, err := http.Get(v.url + "/"); err == nil {
			res.Body.Close()
			return
		} else if time.Now().After(end) {
			v.t.Fatal(err)
		}
	}
}

func (v viewer) get(path string) (int, string, http.Header) {
	v.t.Helper()
	res, err := http.Get(v.url + path)
	if err != nil {
		v.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

type state struct {
	Docs []struct{ Path, Kind string }
	Doc  *struct {
		Path, Kind, Version, Error string
		Pages                      [][2]float64
		Busy                       bool
	}
}

// state asks until nothing is being typeset.
func (v viewer) state(doc string) (s state) {
	v.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		_, b, _ := v.get("/.documents/state?doc=" + url.QueryEscape(doc))
		s = state{}
		if err := json.Unmarshal([]byte(b), &s); err != nil {
			v.t.Fatal(err, b)
		}
		if s.Doc == nil || !s.Doc.Busy {
			return s
		} else if time.Now().After(end) {
			v.t.Fatal("it never ends")
		}
	}
}

func (v viewer) log() string {
	b, _ := os.ReadFile(v.home + "/log")
	os.Remove(v.home + "/log")
	return string(b)
}

func (v viewer) files() string {
	var out []string
	filepath.Walk(v.dir, func(p string, fi os.FileInfo, _ error) error {
		if !fi.IsDir() {
			rel, _ := filepath.Rel(v.dir, p)
			out = append(out, rel)
		}
		return nil
	})
	return strings.Join(out, " ")
}

const class = "\\documentclass{article}\nPAGE\n"

// In the preview, the address of a document leads to it on the page. Elsewhere
// it is just the file.
func TestAddressOfADocument(t *testing.T) {
	t.Parallel()
	v := view(t)
	v.put(map[string]string{"notes/a & b.md": "# A", "paper.pdf": "PDF 1\nx", "a.png": "x"})
	v.serve()
	for path, want := range map[string]string{"/notes/a%20&%20b.md": "/?doc=notes%2Fa+%26+b.md", "/paper.pdf": "/?doc=paper.pdf", "/a.png": "", "/none.md": "", "/": ""} {
		for _, dest := range []string{"iframe", "document"} {
			req, _ := http.NewRequest("GET", v.url+path, nil)
			req.Header.Set("Sec-Fetch-Dest", dest)
			res, err := http.DefaultTransport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if got := res.Header.Get("Location"); got != want && dest == "iframe" || got != "" && dest != "iframe" {
				t.Errorf("%s as %s leads to %q", path, dest, got)
			}
		}
	}
}

func TestTypeset(t *testing.T) {
	t.Parallel()
	v := view(t)
	v.put(map[string]string{"paper.tex": class + "PAGE", "parts/one.tex": "% \\documentclass{x}\ntext", "paper.pdf": "PDF 1\nold", "README.md": "x"})
	before := v.files()
	v.serve()
	s := v.state("")
	if s.Doc.Path != "paper.tex" || len(s.Docs) != 2 || s.Doc.Error != "" || len(s.Doc.Pages) != 2 || s.Doc.Pages[0] != [2]float64{595.276, 841.89} || s.Doc.Pages[1] != [2]float64{841.89, 595.276} {
		t.Errorf("%+v", s)
	}
	if got := v.log(); !strings.HasPrefix(got, v.dir+": -interaction=nonstopmode") || !strings.Contains(got, " -pdf -outdir="+v.home+"/") || strings.Count(got, "\n") != 1 {
		t.Errorf("asked: %s", got)
	}
	if b, _ := os.ReadFile(v.dir + "/paper.pdf"); v.files() != before || string(b) != "PDF 1\nold" {
		t.Errorf("the project changed: %s", v.files())
	}
	old := s.Doc.Version
	page := "/.documents/page?doc=paper.tex&n=2&v=" + old
	if code, b, h := v.get(page); code != 200 || !strings.HasSuffix(b, "PDF 2\n") || !strings.Contains(b, "-f 2 -l 2") || h.Get("Content-Type") != "image/png" || !strings.Contains(h.Get("Cache-Control"), "immutable") {
		t.Errorf("a page: %d %q %v", code, b, h)
	}
	if code, b, h := v.get("/.documents/pdf?doc=paper.tex"); code != 200 || !strings.HasPrefix(b, "PDF 2\n") || h.Get("Content-Disposition") != "inline; filename*=UTF-8''paper.pdf" {
		t.Errorf("the PDF: %d %q %v", code, b, h)
	}

	// Nothing changes, so nothing is done. Then a part does.
	v.state("")
	if got := v.log(); got != "" {
		t.Errorf("for nothing: %s", got)
	}
	v.put(map[string]string{"parts/one.tex": "other text", "paper.tex": class + "PAGE\nPAGE \\WRONG"})
	s = v.state("")
	if len(s.Doc.Pages) != 3 || s.Doc.Version == old || s.Doc.Error != "paper.tex, line 7: Undefined control sequence.\n    \\WRONG" {
		t.Errorf("%+v", s.Doc)
	}
	if code, b, _ := v.get(page); code != 200 || !strings.HasSuffix(b, "PDF 2\n") {
		t.Errorf("a page that was asked for just before: %d %q", code, b)
	}
	now := s.Doc.Version
	v.put(map[string]string{"paper.tex": "\\documentclass{article} SLOW"})
	if s = v.state(""); s.Doc.Version != now || len(s.Doc.Pages) != 3 || !strings.Contains(s.Doc.Error, "so it was stopped") {
		t.Errorf("without a new PDF, the last one stays: %+v", s.Doc)
	}
	v.put(map[string]string{"paper.tex": class})
	if s = v.state(""); s.Doc.Error != "" || len(s.Doc.Pages) != 1 {
		t.Errorf("mended: %+v", s.Doc)
	}
	if kept, _ := filepath.Glob(v.home + "/.abgen/documents/*/shown-*.pdf"); len(kept) != 2 {
		t.Errorf("only this one and the one before are kept: %q", kept)
	}
}

// A project's own latexmkrc says where the PDFs go. That they change there is no
// reason to typeset again.
func TestOwnSettings(t *testing.T) {
	t.Parallel()
	v := view(t)
	v.put(map[string]string{".latexmkrc": "$out_dir = 'pdf';", "paper.tex": class})
	v.serve()
	s := v.state("")
	if len(s.Docs) != 1 || len(s.Doc.Pages) != 1 || s.Doc.Error != "" {
		t.Errorf("%+v", s)
	}
	if got := v.log(); strings.Contains(got, "-outdir") || strings.Contains(got, " -pdf") {
		t.Errorf("asked: %s", got)
	}
	v.state("")
	if got := v.log(); got != "" {
		t.Errorf("again, because of its own PDF: %s", got)
	}
}

func TestEngines(t *testing.T) {
	t.Parallel()
	v := view(t)
	v.put(map[string]string{
		"a.tex": class + "% \\usepackage{fontspec}", "b.tex": class + "\\usepackage[no-math]{amsmath, fontspec}",
		"c.tex": "% !TeX program = lualatex\n" + class + "\\usepackage{fontspec}", "own/d.tex": class + "\\usepackage{look}", "own/look.sty": "\\RequirePackage{polyglossia}",
	})
	v.serve()
	for doc, want := range map[string]string{"a.tex": " -pdf ", "b.tex": " -pdfxe ", "c.tex": " -pdflua ", "own/d.tex": " -pdfxe "} {
		v.state(doc)
		if got := v.log(); !strings.Contains(got, want) || !strings.HasPrefix(got, filepath.Join(v.dir, filepath.Dir(doc))+":") {
			t.Errorf("%s: %s", doc, got)
		}
	}
}

func TestDocuments(t *testing.T) {
	t.Parallel()
	v := view(t)
	v.serve()
	if s := v.state(""); s.Doc != nil || len(s.Docs) != 0 {
		t.Errorf("nothing: %+v", s)
	}
	v.put(map[string]string{"README.md": "about", "old.pdf": "PDF 1", "bad.pdf": "what", "notes/a b.md": "# A", "notes/x.png": "picture", "node_modules/x/x.md": "", ".git/x.md": "", ".secret.md": "SECRET", ".env": "SECRET"})
	hour := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(v.dir, "README.md"), hour, hour)
	late := time.Now().Add(time.Minute)
	os.Chtimes(filepath.Join(v.dir, "notes/a b.md"), late, late)
	s := v.state("gone.tex")
	if len(s.Docs) != 4 || s.Doc.Path != "notes/a b.md" || s.Doc.Kind != "note" || s.Doc.Version == "" {
		t.Errorf("%+v", s)
	}
	if code, b, h := v.get("/.documents/note?doc=notes%2Fa%20b.md"); code != 200 || b != "<h1>note</h1>\n# A" || strings.Contains(h.Get("Content-Security-Policy"), "script-src") || !strings.HasPrefix(h.Get("Content-Security-Policy"), "default-src 'self';") {
		t.Errorf("%d %q %v", code, b, h)
	}
	if s := v.state("old.pdf"); len(s.Doc.Pages) != 1 || s.Doc.Error != "" {
		t.Errorf("%+v", s.Doc)
	}
	if s := v.state("bad.pdf"); s.Doc.Error != "This PDF can't be read." {
		t.Errorf("%+v", s.Doc)
	}
	if code, b, _ := v.get("/notes/x.png"); code != 200 || b != "picture" {
		t.Errorf("a note's picture: %d %q", code, b)
	}
	for _, p := range []string{"/.env", "/%2eenv", "/.git/x.md", "/notes/", "/notes/../.env", "/.documents/note?doc=.secret.md", "/.documents/pdf?doc=..%2Fx.pdf", "/.documents/page?doc=old.pdf&n=-1"} {
		if code, b, _ := v.get(p); code != 404 || strings.Contains(b, "SECRET") {
			t.Errorf("%s: %d %q", p, code, b)
		}
	}
	if got := v.log(); got != "" {
		t.Errorf("LaTeX without LaTeX: %s", got)
	}
}

// The preview starts the viewer only for a project of documents: anywhere else
// it would take the port of the project's own server.
func TestAny(t *testing.T) {
	t.Parallel()
	for files, want := range map[string]bool{
		"": false, "README.md AGENTS.md": false, "notes.md": true, "a/b/x.pdf": true, "notes.md main.go": false, "docs/a.md docs/b.md x/a.PY": true,
		"paper.tex package.json": true, "node_modules/x/x.pdf": false, "paper.tex parts/a.tex plot.py": true, "docs/plan.md index.ts b.ts": false,
	} {
		v := view(t)
		for f := range strings.FieldsSeq(files) {
			v.put(map[string]string{f: class})
		}
		if got := v.command("--any").Run() == nil; got != want {
			t.Errorf("%q: %v", files, got)
		}
	}
}

func TestTag(t *testing.T) {
	if !strings.HasPrefix(Main.Tag(), "localhost/abgen:") || Main.Tag() == Deploy.Tag() {
		t.Error(Main.Tag(), Deploy.Tag())
	}
	if Deploy.Tag() != "localhost/abgen-deploy:2aa8fd17dc26" {
		t.Log("the image for deploying is built again:", Deploy.Tag())
	}
}
