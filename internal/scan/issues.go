package scan

import (
	"fmt"
	"time"

	"github.com/abno525/abgen/internal/catalog"
)

// Issue is one thing about a project that needs a look.
type Issue struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

func Issues(p catalog.Project, s State, now time.Time) []Issue {
	var out []Issue
	add := func(kind, format string, a ...any) { out = append(out, Issue{kind, fmt.Sprintf(format, a...)}) }
	idea, live, archived := p.Status == "idea", p.Status == "live", p.Status == "archived"
	g := s.Git
	switch {
	case !s.Exists && !idea && !archived:
		add("gone", "The folder is gone")
	case s.Empty && !idea && !archived:
		add("empty", "The folder is empty")
	case !g.Repo && live:
		add("nogit", "Live, but has no git")
	case g.Repo && live && len(g.Unsafe) == 0 && g.Err == "" && g.LastCommit.IsZero():
		add("nogit", "Live, but nothing is committed yet")
	case len(g.Unsafe) > 0:
		add("unsafe", "Git not checked: %s", g.Unsafe[0])
	case g.Err != "":
		add("unsafe", "Git not checked: %s", g.Err)
	case archived:
	case g.Repo && g.Remotes == 0 && !g.LastCommit.IsZero():
		add("onlyhere", "Only on this PC")
	default:
		if g.Unpushed > 0 && now.Sub(g.OldestOut) > 24*time.Hour {
			add("unpushed", "%s not pushed since %s", count(g.Unpushed, "commit", "commits"), date(g.OldestOut, now))
		}
		old := 0
		for _, b := range g.Leftover {
			if now.Sub(b.Last) > 24*time.Hour { // younger ones are being worked on
				old++
			}
		}
		if old > 0 {
			add("leftover", "%s with commits that aren't in the main branch", count(old, "other branch", "other branches"))
		}
		if g.LeftoverErr != "" {
			add("unsafe", "Other branches not checked: %s", g.LeftoverErr)
		}
	}
	if s.Site != nil && !s.Site.Up {
		add("down", "The site doesn't answer")
	}
	return out
}

func date(t, now time.Time) string {
	if t = t.In(now.Location()); t.Year() != now.Year() {
		return t.Format("2 Jan 2006")
	}
	return t.Format("2 Jan")
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
