// Package hindsight gives a project's agents the memory that the owner's own
// Claude Code has of that project. Hindsight's server stays on the PC. Each open
// project gets a relay to it that leads to the project's own memory, and to none
// of the others.
package hindsight

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Memory is the Hindsight that the owner has, if they have it.
type Memory struct {
	Home string // the owner's home folder

	mu     sync.Mutex
	relays map[string]*relay // by project
	woken  time.Time
	wake   func() // starts Hindsight's own server, if it isn't the one here: for tests
}

// Plugin is the folder with Hindsight's plugin for agents.
func (m *Memory) Plugin() string { return filepath.Join(m.Home, ".hindsight/coding-agents") }

// There says whether the owner's own Claude Code remembers with it.
func (m *Memory) There() bool {
	set, _ := os.ReadFile(filepath.Join(m.Home, ".claude/settings.json"))
	_, err := os.Stat(filepath.Join(m.Plugin(), "dist/mcp-server.js"))
	return err == nil && bytes.Contains(set, []byte("claude-sessionstart-hook.js"))
}

// Hooks are what Hindsight's installer adds to Claude Code, for the plugin in the
// folder at. They do nothing in a container without a memory.
func Hooks(at string) map[string][]map[string]any {
	out := map[string][]map[string]any{}
	for event, h := range map[string]struct {
		file    string
		timeout int
	}{"SessionStart": {"claude-sessionstart-hook.js", 30}, "UserPromptSubmit": {"claude-hook.js", 30}, "Stop": {"claude-stop-hook.js", 60}} {
		out[event] = []map[string]any{{"hooks": []map[string]any{{
			"type": "command", "timeout": h.timeout, "command": fmt.Sprintf(`[ -z "$HINDSIGHT_CONFIG" ] || exec node %s/dist/%s`, at, h.file),
		}}}}
	}
	return out
}

// Server is the settings with Hindsight's tools for Claude Code.
func Server(at string) []byte {
	b, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"hindsight": map[string]any{
		"type": "stdio", "command": "node", "args": []string{at + "/dist/mcp-server.js"}, "env": map[string]string{"HINDSIGHT_MCP_HARNESS": "claude-code"},
	}}})
	return b
}

// taste is what counts inside too of the owner's settings for Hindsight. The
// others say where its server is and what it asks for, or are about other
// projects. What a page or a memory is made from has to be the same as outside,
// or each side would have all of them made anew.
var taste = []string{
	"disabled", "optInOnly", "optInPaths", "requireGitRepo",
	"autoInject", "autoInjectEveryTurns", "injectTimeoutMs", "injectQueryMaxChars", "reflectBudget", "reflectTimeoutMs", "reflectToolTimeoutMs", "recallOptions",
	"autoSeed", "seedLimit", "gitIngest", "retainSessions", "retainActions", "retainExtractionMode", "retainContext", "sessionsApi", "observationScopes",
	"manageBankConfig", "defaultBankConfig", "pages", "customPages", "pageScope", "pageTrigger", "pageTriggerType", "pageTriggerCron", "pageRefreshEveryTurns", "pageSearchLimit",
	"sessionContext", "toolGuideExtra", "toolGuideMoments", "showHookNotices", "writeTools", "logLevel",
}

// settings reads the owner's file, and lays the parts over it that count for
// Claude Code in this project, as Hindsight does.
func (m *Memory) settings(project string) (map[string]any, error) {
	b, err := os.ReadFile(filepath.Join(m.Home, ".hindsight/coding-agent.json"))
	all := map[string]any{}
	if errors.Is(err, fs.ErrNotExist) {
		return all, nil
	} else if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, fmt.Errorf("Hindsight's settings can't be read: %w", err)
	}
	part := func(of, name string) map[string]any {
		parts, _ := all[of].(map[string]any)
		p, _ := parts[name].(map[string]any)
		return p
	}
	over := []map[string]any{part("harnesses", "claude-code")}
	paths, _ := all["paths"].(map[string]any)
	for _, at := range slices.SortedFunc(maps.Keys(paths), func(a, b string) int { return cmp.Compare(len(a), len(b)) }) {
		dir := at
		if rest, ok := strings.CutPrefix(at, "~"); ok {
			dir = m.Home + rest
		}
		if in, err := filepath.Rel(dir, project); err == nil && filepath.IsLocal(in) {
			over = append(over, part("paths", at))
		}
	}
	for _, p := range append(over, part("banks", bank(project))) {
		maps.Copy(all, p)
	}
	return all, nil
}

// bank is the name of a project's memory, the same that Hindsight gives it when
// the owner works on the project outside. project is its folder.
func bank(project string) string { return "coding-agent::" + filepath.Base(project) }

// Config is what the plugin gets inside, for a relay on this port. Without one,
// the project has no memory: the owner may have switched it off.
func (m *Memory) Config(project string, port int) ([]byte, error) {
	all, err := m.settings(project)
	if err != nil || !m.There() || all["disabled"] == true {
		return nil, err
	}
	in := map[string]any{
		"serverMode": "self-hosted", "apiUrl": fmt.Sprintf("http://127.0.0.1:%d", port),
		"autoUpdate":     false, // the owner's does that
		"codebaseSurvey": false, // it would start a Claude of its own, and that needs a login
	}
	for _, k := range taste {
		if v, ok := all[k]; ok {
			in[k] = v
		}
	}
	return json.MarshalIndent(in, "", "  ")
}

const cloud = "https://api.hindsight.ai"

// server is where Hindsight's server is, and what to say to it. local: the plugin
// starts it on this PC when it is needed.
func (m *Memory) server(project string) (url string, headers map[string]string, local bool, err error) {
	all, err := m.settings(project)
	if err != nil {
		return "", nil, false, err
	}
	text := func(k string) string { s, _ := all[k].(string); return s }
	headers = map[string]string{}
	more, _ := all["apiHeaders"].(map[string]any)
	for k, v := range more {
		if s, ok := v.(string); ok {
			headers[k] = s
		}
	}
	if token := cmp.Or(text("apiToken"), os.Getenv(text("apiTokenEnv"))); token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	if text("serverMode") != "daemon" {
		return strings.TrimRight(cmp.Or(text("apiUrl"), cloud), "/"), headers, false, nil
	}
	port, _ := all["apiPort"].(float64)
	return fmt.Sprintf("http://127.0.0.1:%d", cmp.Or(int(port), 9077)), headers, true, nil
}

// start wakes Hindsight's server on this PC. Its plugin does that when the owner's
// own Claude starts, but there may be none today. It goes on when the panel ends.
func (m *Memory) start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Since(m.woken) < time.Minute {
		return
	}
	m.woken = time.Now()
	if m.wake != nil {
		m.wake()
		return
	}
	cmd := exec.Command("node", filepath.Join(m.Plugin(), "dist/daemon-start.js"), "--harness", "claude-code")
	cmd.Dir, cmd.SysProcAttr = m.Home, &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}

// limited reads a short body, and puts it back.
func limited(r *http.Request, most int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, most+1))
	if err == nil && int64(len(b)) > most {
		err = errors.New("too long")
	}
	r.Body = io.NopCloser(bytes.NewReader(b))
	return b, err
}
