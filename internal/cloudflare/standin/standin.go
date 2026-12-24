// Package standin is a small stand-in for Cloudflare, for tests and trials. It
// knows what abgen and wrangler ask when a site goes online, and keeps it.
package standin

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Account is the only one there is.
const Account = "0123456789abcdef0123456789abcdef"

type Worker struct {
	Modified time.Time
	From     string            // how it was changed last: "wrangler", "dash" or "api"
	Message  string            // of the last deployment
	Files    map[string]string // the static ones, by path
	Vars     map[string]string // plain settings, as at Cloudflare
}

type Cloudflare struct {
	Token string

	mu      sync.Mutex
	workers map[string]*Worker
	domains map[string]string // the Worker that a host name leads to
	kv      map[string]string // "namespace/key"
	asked   []string
	files   map[string]string // sent, by hash
	wants   map[string]string // the files that a Worker's next version has, by path
	broken  string
}

func New(token string) *Cloudflare {
	return &Cloudflare{Token: token, workers: map[string]*Worker{}, domains: map[string]string{}, kv: map[string]string{}, files: map[string]string{}}
}

// Put adds a Worker that is there already, with the host names that lead to it.
func (c *Cloudflare) Put(name string, w Worker, hosts ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workers[name] = &w
	for _, h := range hosts {
		c.domains[h] = name
	}
}

func (c *Cloudflare) Worker(name string) (Worker, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.workers[name]; w != nil {
		return *w, true
	}
	return Worker{}, false
}

func (c *Cloudflare) Domains() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.domains)
}

func (c *Cloudflare) Set(namespace, key, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kv[namespace+"/"+key] = value
}

func (c *Cloudflare) Get(namespace, key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.kv[namespace+"/"+key]
}

// Asked returns every request so far, as "GET /path", and forgets them.
func (c *Cloudflare) Asked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	was := c.asked
	c.asked = nil
	return was
}

// Break makes every request whose "GET /path" holds s fail. "" ends that.
func (c *Cloudflare) Break(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.broken = s
}

func (c *Cloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/client/v4")
	what := r.Method + " " + path
	c.asked = append(c.asked, what)
	no := func(status, code int, format string, a ...any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "result": nil, "messages": []any{}, "errors": []any{map[string]any{"code": code, "message": fmt.Sprintf(format, a...)}}})
	}
	ok := func(result any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result, "messages": []any{}, "errors": []any{}, "result_info": map[string]int{"page": 1, "per_page": 100, "count": 1, "total_count": 1, "total_pages": 1}})
	}
	if key := r.Header.Get("Authorization"); key != "Bearer "+c.Token && key != "Bearer upload" {
		no(403, 9109, "Invalid access token")
		return
	}
	if c.broken != "" && strings.Contains(what, c.broken) {
		no(403, 10000, "Authentication error")
		return
	}
	if path == "/accounts" {
		ok([]any{map[string]string{"id": Account, "name": "The owner's account"}})
		return
	}
	rest, mine := strings.CutPrefix(path, "/accounts/"+Account+"/")
	if !mine {
		no(404, 7003, "Could not route to %s", path)
		return
	}
	if at, isKV := strings.CutPrefix(rest, "storage/kv/namespaces/"); isKV {
		at = strings.Replace(at, "/values/", "/", 1)
		switch v, there := c.kv[at]; {
		case r.Method == "PUT":
			b, _ := io.ReadAll(r.Body)
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
				no(400, 10001, "the stand-in takes only the value itself")
				return
			}
			c.kv[at] = string(b)
			ok(struct{}{})
		case !there:
			no(404, 10009, "get: 'key not found'")
		default:
			io.WriteString(w, v)
		}
		return
	}
	if rest == "workers/subdomain" {
		ok(map[string]string{"subdomain": "owner"})
		return
	}
	parts := strings.Split(strings.TrimPrefix(rest, "workers/"), "/")
	name, sub := "", ""
	if len(parts) > 1 {
		name = parts[1]
	}
	if len(parts) > 2 {
		sub = strings.Join(parts[2:], "/")
	}
	worker := c.workers[name]
	switch {
	case what == "GET /accounts/"+Account+"/workers/scripts":
		all := []any{}
		for _, n := range slices.Sorted(maps.Keys(c.workers)) {
			all = append(all, map[string]any{"id": n, "modified_on": c.workers[n].Modified, "last_deployed_from": c.workers[n].From})
		}
		ok(all)
	case parts[0] == "domains":
		all := []any{}
		for _, h := range slices.Sorted(maps.Keys(c.domains)) {
			if of := r.URL.Query().Get("service"); of == "" || of == c.domains[h] {
				all = append(all, map[string]any{"id": "id-" + h, "hostname": h, "service": c.domains[h], "zone_name": "example.org", "zone_id": "z", "environment": "production"})
			}
		}
		ok(all)
	case parts[0] == "services":
		if worker == nil {
			no(404, 10090, "This service does not exist on your account.")
			return
		}
		ok(map[string]any{"id": name, "default_environment": map[string]any{"environment": "production", "script": map[string]any{"id": name, "tag": "tag-" + name, "tags": []string{}, "last_deployed_from": worker.From}}})
	case parts[0] == "assets":
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		form, err := multipart.NewReader(r.Body, params["boundary"]).ReadForm(32 << 20)
		if err != nil {
			no(400, 1, "%v", err)
			return
		}
		for hash, files := range form.File {
			f, _ := files[0].Open()
			b, _ := io.ReadAll(base64.NewDecoder(base64.StdEncoding, f))
			c.files[hash] = string(b)
		}
		w.WriteHeader(http.StatusCreated)
		ok(map[string]string{"jwt": "uploaded"})
	case sub == "assets-upload-session":
		var in struct {
			Manifest map[string]struct{ Hash string }
		}
		json.NewDecoder(r.Body).Decode(&in)
		c.wants, name = map[string]string{}, ""
		missing := []string{}
		for p, f := range in.Manifest {
			c.wants[p] = f.Hash
			if _, there := c.files[f.Hash]; !there && !slices.Contains(missing, f.Hash) {
				missing = append(missing, f.Hash)
			}
		}
		buckets := [][]string{}
		if len(missing) > 0 {
			buckets = append(buckets, missing)
		}
		ok(map[string]any{"jwt": "upload", "buckets": buckets})
	case r.Method == "PUT" && sub == "", r.Method == "POST" && sub == "versions":
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		form, err := multipart.NewReader(r.Body, params["boundary"]).ReadForm(32 << 20)
		if err != nil {
			no(400, 1, "%v", err)
			return
		}
		var meta struct{ Annotations map[string]string }
		json.Unmarshal([]byte(strings.Join(form.Value["metadata"], "")), &meta)
		if worker == nil {
			worker = &Worker{}
			c.workers[name] = worker
		}
		worker.Message = meta.Annotations["workers/message"]
		worker.Modified, worker.From, worker.Files = time.Now(), "wrangler", map[string]string{}
		for p, hash := range c.wants {
			worker.Files[p] = c.files[hash]
		}
		c.wants = nil
		ok(map[string]any{"id": "version-1", "number": 1, "tag": "tag-" + name, "etag": "e", "deployment_id": "version-1", "startup_time_ms": 1,
			"resources": map[string]any{"script": map[string]string{"etag": "e"}}})
	case parts[0] == "workers" && worker != nil:
		ok(map[string]any{"id": "tag-" + name, "name": name, "subdomain": map[string]bool{"enabled": false, "previews_enabled": false}})
	case worker == nil && sub != "subdomain":
		no(404, 10007, "This Worker does not exist on your account.")
	case sub == "deployments" && r.Method == "POST":
		var in struct{ Annotations map[string]string }
		json.NewDecoder(r.Body).Decode(&in)
		worker.Message = in.Annotations["workers/message"]
		ok(map[string]any{"id": "deployment-1"})
	case sub == "deployments":
		ok(map[string]any{"deployments": []any{map[string]any{"id": "deployment-1", "source": worker.From, "strategy": "percentage", "created_on": worker.Modified, "versions": []any{map[string]any{"version_id": "version-0", "percentage": 100}}, "annotations": map[string]string{"workers/message": worker.Message}}}})
	case sub == "versions":
		ok(map[string]any{"items": []any{}})
	case strings.HasPrefix(sub, "versions/"):
		ok(map[string]any{"id": "version-0", "number": 1, "resources": map[string]any{"bindings": []any{}, "script": map[string]any{}, "script_runtime": map[string]any{}}})
	case sub == "subdomain":
		ok(map[string]any{"enabled": false, "previews_enabled": false})
	case sub == "domains/changeset":
		changes := map[string]any{"added": []any{}, "removed": []any{}, "updated": []any{}, "conflicting": []any{}}
		ok(changes)
	case sub == "domains/records":
		var in struct {
			Over    bool `json:"override_existing_origin"`
			Origins []struct{ Hostname string }
		}
		json.NewDecoder(r.Body).Decode(&in)
		for _, o := range in.Origins {
			if of := c.domains[o.Hostname]; of != "" && of != name && !in.Over {
				no(409, 100116, "%s belongs to %s", o.Hostname, of)
				return
			}
			c.domains[o.Hostname] = name
		}
		ok(struct{}{})
	case sub == "bindings":
		all := []any{}
		for k, v := range worker.Vars {
			all = append(all, map[string]string{"type": "plain_text", "name": k, "text": v})
		}
		ok(all)
	case sub == "routes":
		ok([]any{})
	case sub == "schedules":
		ok(map[string]any{"schedules": []any{}})
	case sub == "secrets":
		ok([]any{})
	default:
		if r.Method == "GET" {
			no(404, 7003, "The stand-in doesn't know %s", what)
			return
		}
		ok(struct{}{})
	}
}
