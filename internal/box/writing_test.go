package box

import (
	"context"
	"encoding/json"
	"errors"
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

	"github.com/abno525/abgen/templates"
)

// TestPodmanWriting: a new Writing project shows its PDF without a question, and
// a paper from before abgen does so without a change in its folder.
func TestPodmanWriting(t *testing.T) {
	needsPodman(t)
	ctx := context.Background()
	b := pc(t)
	const name, old = "zz-writing", "zz-papers"
	if err := templates.Write(filepath.Join(b.Root, name), "writing", templates.Fill{Name: name, Idea: "A paper", Date: time.Now()}); err != nil {
		t.Fatal(err)
	}
	put(t, b.Root, map[string]string{
		old + "/pismo żółte.tex": `\documentclass[a4paper]{scrartcl}
\usepackage[polish]{babel}
\usepackage{fontspec,fontawesome5,booktabs,tcolorbox}
\setmainfont{Source Sans 3}
\begin{document}
\faEnvelope\ Zażółć gęślą jaźń \cite{a}. \input{parts/one}
\bibliographystyle{plain}\bibliography{refs}
\end{document}`,
		old + "/parts/one.tex": "\\begin{tcolorbox}A part\\end{tcolorbox}",
		old + "/refs.bib":      "@book{a, author={Ann Żak}, title={A Book}, publisher={P}, year={2020}}",
	})
	before := tree(t, filepath.Join(b.Root, old))
	for i, n := range []string{name, old} {
		free, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := free.Addr().(*net.TCPAddr).Port
		free.Close()
		t.Cleanup(func() { b.Stop(ctx, n) })
		if i == 0 {
			if err := b.Begin(n, "A paper"); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.Open(ctx, n, port); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Attach(ctx, n, "preview"); err != nil {
			t.Fatal(err)
		}
		get := func(path string) string {
			res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, path))
			if err != nil {
				return ""
			}
			defer res.Body.Close()
			s, _ := io.ReadAll(res.Body)
			return string(s)
		}
		var s struct {
			Doc struct {
				Path, Version, Error string
				Busy                 bool
				Pages                [][2]float64
			}
		}
		began := time.Now()
		for time.Since(began) < 90*time.Second {
			if json.Unmarshal([]byte(get("/.documents/state")), &s) == nil && s.Doc.Path != "" && !s.Doc.Busy {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Logf("%s: %.1f s", n, time.Since(began).Seconds())
		if s.Doc.Error != "" || len(s.Doc.Pages) != 1 || !strings.HasSuffix(s.Doc.Path, ".tex") {
			screen, _ := exec.Command("podman", "exec", container(n), "tmux", "-L", "preview", "capture-pane", "-p", "-t", "x").Output()
			t.Fatalf("%s: %+v\n%s", n, s, screen)
		}
		doc := "?doc=" + url.QueryEscape(s.Doc.Path)
		if p := get("/.documents/page" + doc + "&n=1&v=" + s.Doc.Version); !strings.HasPrefix(p, "\x89PNG") || len(p) < 5000 {
			t.Errorf("%s: a page of %d bytes", n, len(p))
		}
		if p := get("/.documents/pdf" + doc); !strings.HasPrefix(p, "%PDF-") {
			t.Errorf("%s: a PDF of %d bytes", n, len(p))
		}
		if i == 0 {
			if h := get("/.documents/note?doc=notes.md"); !strings.Contains(h, "<h1 id=\"notes\">Notes</h1>") {
				t.Errorf("the note: %s", h)
			}
			if _, err := os.Stat(filepath.Join(b.Root, n, "pdf", "paper.pdf")); err != nil {
				t.Error("the owner finds no PDF in the folder:", err)
			}
			if out, err := exec.Command("podman", "exec", container(n), "bash", "-c", `git init -q . && git add -A && git ls-files`).Output(); err != nil || strings.Contains(string(out), ".pdf") || strings.Contains(string(out), "build/") {
				t.Errorf("in git: %s %v", out, errors.Unwrap(err))
			}
		} else if after := tree(t, filepath.Join(b.Root, n)); strings.Join(after, "\n") != strings.Join(before, "\n") {
			t.Errorf("its folder changed: %q", after)
		}
	}
	// What agents are told to do for the port. It must not match their own
	// command lines, which have the same words in them.
	exec.Command("podman", "exec", "-d", container(name), "bash", "-c", "sleep 60; : pkill -x documents").Run()
	if out, err := exec.Command("podman", "exec", container(name), "bash", "-c", "pkill -x documents; sleep .3; pgrep -x documents; pgrep -fc '^bash -c sleep 60'").CombinedOutput(); strings.TrimSpace(string(out)) != "1" {
		t.Errorf("giving up the port: %s %v", out, err)
	}
	out, _ := exec.Command("podman", "exec", container(old), "bash", "-c", "pdftotext ~/.abgen/documents/*/shown-*.pdf -; pdffonts ~/.abgen/documents/*/shown-*.pdf").Output()
	for _, want := range []string{"Zażółć gęślą jaźń [1]", "A part", "Ann Żak", "SourceSans3"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the paper misses %q:\n%s", want, out)
		}
	}
}
