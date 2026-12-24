package push

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// known are the forms of keys that can be told from other text. The pattern is
// only tried where one of the marks is, which is much faster.
var known = []struct {
	what  string
	marks string
	re    *regexp.Regexp
}{
	{"a private key", "PRIVATE KEY", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY`)},
	{"a GitHub token", "ghp_|gho_|ghu_|ghs_|ghr_|github_pat_", regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{50})`)},
	{"a Cloudflare token", "cfk_|cfut_|cfat_|cfast_", regexp.MustCompile(`\bcf(k|ut|at|ast)_[A-Za-z0-9]{40}`)},
	{"an Anthropic key", "sk-ant-", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20}`)},
	{"an API key", "sk-", regexp.MustCompile(`\bsk-(proj-|svcacct-|or-v1-)?[A-Za-z0-9]{32}`)},
	{"an AWS key", "AKIA|ASIA", regexp.MustCompile(`\bA(KIA|SIA)[0-9A-Z]{16}\b`)},
	{"a Google key", "AIza|GOCSPX-", regexp.MustCompile(`\b(AIza[0-9A-Za-z_-]{35}|GOCSPX-[0-9A-Za-z_-]{28})`)},
	{"a Slack token", "xox", regexp.MustCompile(`\bxox[abprs]-[0-9A-Za-z-]{20}`)},
	{"a Stripe key", "k_live_", regexp.MustCompile(`\b[rs]k_live_[0-9A-Za-z]{20}`)},
	{"an npm token", "npm_", regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}`)},
	{"a GitLab token", "glpat-", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20}`)},
	{"a Hugging Face token", "hf_", regexp.MustCompile(`\bhf_[A-Za-z0-9]{30}`)},
	{"a Discord webhook", "/api/webhooks/", regexp.MustCompile(`discord(app)?\.com/api/webhooks/\d{15,}/[A-Za-z0-9_-]{40}`)},
}

var (
	private  = regexp.MustCompile(`^(\.env|\.env\..+|\.dev\.vars|\.dev\.vars\..+|id_(rsa|dsa|ecdsa|ed25519)|\.netrc|\.git-credentials)$`)
	examples = regexp.MustCompile(`\.(example|sample|template|dist)$`)
	telling  = regexp.MustCompile(`(?i)secret|token|key|pass|auth|salt|hash|credential`)
)

// value is a secret of the owner's that is known by what it is.
type value struct {
	what string
	is   []byte
}

// values reads the owner's own keys, and the secrets that the project has beside
// git. It returns nothing of them but in checker.
func values(keys, dir string) []value {
	var out []value
	files, _ := os.ReadDir(keys)
	for _, f := range files {
		if fi, err := f.Info(); err != nil || !fi.Mode().IsRegular() || fi.Size() > 4<<10 {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(keys, f.Name()))
		for l := range bytes.Lines(b) {
			if l = bytes.TrimSpace(l); len(l) >= 16 {
				out = append(out, value{"your " + f.Name(), l})
			}
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return out
	}
	defer root.Close()
	files, _ = os.ReadDir(dir)
	for _, f := range files {
		if fi, err := f.Info(); err != nil || !fi.Mode().IsRegular() || fi.Size() > 64<<10 || !private.MatchString(f.Name()) || examples.MatchString(f.Name()) {
			continue
		}
		b, _ := root.ReadFile(f.Name())
		for l := range strings.Lines(string(b)) {
			name, v, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(l), "export "), "=")
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if name = strings.TrimSpace(name); ok && telling.MatchString(name) && len(v) >= 12 {
				out = append(out, value{name + " from " + f.Name(), []byte(v)})
			}
		}
	}
	return out
}

// checker finds what looks like a secret. It says where and of which kind, and
// never what it is.
type checker struct {
	values []value
	found  []string
	seen   map[string]bool // file and kind
}

const enough = 30 // lines that somebody reads

// list is what the owner gets to see.
func (c *checker) list() []string {
	if more := len(c.seen) - len(c.found); more > 0 {
		return append(slices.Clone(c.found), fmt.Sprintf("… and %d more", more))
	}
	return c.found
}

func (c *checker) add(file, what, where string) {
	if where != "" {
		where = " (" + where + ")"
	}
	s := file + ": " + what
	if c.seen == nil {
		c.seen = map[string]bool{}
	}
	if !c.seen[s] && len(c.found) < enough {
		c.found = append(c.found, s+where)
	}
	c.seen[s] = true
}

// name looks at what a file is called.
func (c *checker) name(file, where string) {
	if n := path.Base(file); private.MatchString(n) && !examples.MatchString(n) {
		c.add(file, "a file for secrets", where)
	}
}

func (c *checker) text(file string, b []byte, where string) {
	for _, v := range c.values {
		if bytes.Contains(b, v.is) {
			c.add(file, v.what, where)
			return
		}
	}
	for _, k := range known {
		if marked(b, k.marks) && k.re.Match(b) {
			c.add(file, k.what, where)
			return
		}
	}
}

func marked(b []byte, marks string) bool {
	for m := range strings.SplitSeq(marks, "|") {
		if bytes.Contains(b, []byte(m)) {
			return true
		}
	}
	return false
}

// each gives the lines of r. A very long one comes in parts that overlap, so
// that no key is cut in two.
func each(r io.Reader, f func(line []byte, starts bool)) error {
	const most, overlap = 256 << 10, 512
	in, starts := bufio.NewReaderSize(r, most), true
	var before []byte
	for {
		b, err := in.ReadSlice('\n')
		if len(b) > 0 {
			f(append(before[:len(before):len(before)], b...), starts)
		}
		before, starts = nil, true
		if errors.Is(err, bufio.ErrBufferFull) {
			before, starts = bytes.Clone(b[len(b)-overlap:]), false
		} else if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// diffs checks what "git log --patch" says: the messages, indented, and every line
// that a commit adds, also if a later one takes it out again. It would still be
// there for all to see.
func (c *checker) diffs(r io.Reader) error {
	file, commit, header, inDiff := "", "", false, false // inDiff: after a commit's message
	return each(r, func(l []byte, starts bool) {
		s := func() string { return strings.TrimRight(string(l), "\r\n") }
		switch {
		case !starts:
			if !header && file != "" {
				c.text(file, l, commit)
			} else if !inDiff {
				c.text("a commit's message", l, commit)
			}
		case bytes.HasPrefix(l, []byte("commit ")):
			commit, file, inDiff = strings.TrimPrefix(s(), "commit "), "", false
		case bytes.HasPrefix(l, []byte("diff --git ")): // twice the same name, since renames aren't followed
			both := strings.TrimPrefix(s(), "diff --git ")
			file, header, inDiff = both[:max(0, len(both)-1)/2], true, true
			if plain, err := strconv.Unquote(file); err == nil { // it has odd characters
				file = plain
			}
			file = strings.TrimPrefix(file, "a/")
		case l[0] == ' ' && !header && commit != "" && !inDiff:
			c.text("a commit's message", l, commit)
		case header && bytes.HasPrefix(l, []byte("deleted file")):
			file = ""
		case header && (bytes.HasPrefix(l, []byte("@@")) || bytes.HasPrefix(l, []byte("Binary files"))):
			header = false
			if file != "" {
				c.name(file, commit)
			}
		case header && bytes.HasPrefix(l, []byte("index ")) && file != "": // also an empty file
			c.name(file, commit)
		case !header && file != "" && l[0] == '+':
			c.text(file, l[1:], commit)
		}
	})
}
