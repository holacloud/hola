package devcloud

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePlatform plays inceptiondb-saas (databases, API keys and the
// projects collection of Glue) and Glue (dev login, projects and API keys)
// for the seed.
type fakePlatform struct {
	t      *testing.T
	pub    ed25519.PublicKey
	mu     sync.Mutex
	seq    int
	dbs    map[string]string // id -> name
	keys   map[string]string // key -> db id
	docs   []map[string]any  // projects collection of Glue's database
	calls  map[string]int
	hosts  []string // Host headers seen by Glue
	inc    *httptest.Server
	glue   *httptest.Server
	cookie string
}

func newFakePlatform(t *testing.T, publicKey string) *fakePlatform {
	_, b64, _ := strings.Cut(publicKey, ":")
	raw, _ := base64.StdEncoding.DecodeString(b64)
	f := &fakePlatform{t: t, pub: raw, dbs: map[string]string{}, keys: map[string]string{}, calls: map[string]int{}, cookie: "dev-cookie"}
	f.inc = httptest.NewServer(http.HandlerFunc(f.serveInception))
	f.glue = httptest.NewServer(http.HandlerFunc(f.serveGlue))
	t.Cleanup(f.inc.Close)
	t.Cleanup(f.glue.Close)
	return f
}

func port(s *httptest.Server) int { return s.Listener.Addr().(*net.TCPAddr).Port }

func (f *fakePlatform) ports() Ports {
	return Ports{Base: port(f.glue), Glue: port(f.glue), InceptionDB: port(f.inc), Files: 1, Lambdas: 2, LambdasSvc: 3, Logs: 4}
}

func (f *fakePlatform) id(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s%d", prefix, f.seq)
}

func (f *fakePlatform) verify(token string) bool {
	i := strings.LastIndex(token, ".")
	if !strings.HasPrefix(token, "hola1.") || i < 0 {
		return false
	}
	sig, _ := b64url.DecodeString(token[i+1:])
	return ed25519.Verify(f.pub, []byte(token[:i]), sig)
}

func writeJSONResp(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakePlatform) serveInception(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	var in map[string]any
	_ = json.Unmarshal(body, &in)
	path := strings.TrimPrefix(r.URL.Path, "/v1")
	switch {
	case path == "/databases" && r.Method == http.MethodPost:
		if !f.verify(r.Header.Get("X-Hola-Identity")) {
			writeJSONResp(w, 401, map[string]any{"error": "bad identity"})
			return
		}
		f.calls["create_db"]++
		id := f.id("db-")
		f.dbs[id] = fmt.Sprint(in["name"])
		writeJSONResp(w, 201, map[string]any{"id": id})
	case strings.HasSuffix(path, ":createApiKey"):
		f.calls["create_db_key"]++
		db := strings.TrimSuffix(strings.TrimPrefix(path, "/databases/"), ":createApiKey")
		k := f.id("key-")
		f.keys[k] = db
		writeJSONResp(w, 201, map[string]any{"key": k, "secret": "s-" + k})
	case strings.Contains(path, "/collections/projects:"):
		db := strings.Split(strings.TrimPrefix(path, "/databases/"), "/")[0]
		if f.keys[r.Header.Get("Api-Key")] != db || f.dbs[db] != "platform-glue" || r.Header.Get("Api-Secret") != "s-"+r.Header.Get("Api-Key") {
			writeJSONResp(w, 403, map[string]any{"error": "forbidden"})
			return
		}
		action := path[strings.LastIndex(path, ":")+1:]
		f.calls["projects_"+action]++
		switch action {
		case "find":
			filter, _ := in["filter"].(map[string]any)
			for _, d := range f.docs {
				if d["id"] == filter["id"] {
					b, _ := json.Marshal(d)
					w.Write(append(b, '\n'))
				}
			}
		case "insert":
			f.docs = append(f.docs, in)
			writeJSONResp(w, 201, in)
		case "patch":
			filter, _ := in["filter"].(map[string]any)
			patch, _ := in["patch"].(map[string]any)
			for _, d := range f.docs {
				if d["id"] == filter["id"] {
					for k, v := range patch {
						// as JSON, like the real database
						b, _ := json.Marshal(v)
						var vv any
						_ = json.Unmarshal(b, &vv)
						d[k] = vv
					}
				}
			}
			writeJSONResp(w, 200, map[string]any{})
		}
	default:
		writeJSONResp(w, 404, map[string]any{"error": "not found " + path})
	}
}

func (f *fakePlatform) serveGlue(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hosts = append(f.hosts, r.Host)
	body, _ := io.ReadAll(r.Body)
	var in map[string]any
	_ = json.Unmarshal(body, &in)
	if r.URL.Path == "/auth/fake-login" {
		f.calls["login"]++
		http.SetCookie(w, &http.Cookie{Name: "SESSION", Value: f.cookie, Path: "/"})
		writeJSONResp(w, 200, map[string]any{})
		return
	}
	if r.Header.Get("Cookie") != "SESSION="+f.cookie {
		writeJSONResp(w, 401, map[string]any{"error": "no session"})
		return
	}
	switch r.URL.Path {
	case "/v0/projects":
		f.calls["create_project"]++
		id := f.id("project-")
		// Glue gives new projects a default host of the apps domain
		f.docs = append(f.docs, map[string]any{"id": id, "name": in["name"], "owners": []any{DevUser},
			"routers": []any{map[string]any{"type": "", "hosts": []any{map[string]any{"name": "fixed-shrimp.holacloud.app", "verified": true}}, "config": nil}}})
		writeJSONResp(w, 201, map[string]any{"id": id})
	case "/v0/apikeys":
		f.calls["create_key"]++
		scopes, _ := in["scopes"].([]any)
		s0, _ := scopes[0].(map[string]any)
		projects, _ := s0["projects"].([]any)
		f.calls["key_for_"+fmt.Sprint(projects[0])]++
		k := f.id("ak-")
		writeJSONResp(w, 201, map[string]any{"key": k, "secret": "secret-" + k})
	default:
		writeJSONResp(w, 404, nil)
	}
}

func (f *fakePlatform) doc(id string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.docs {
		if d["id"] == id {
			return d
		}
	}
	return nil
}

func (f *fakePlatform) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func runSeed(t *testing.T, s *seeder, project string) bool {
	t.Helper()
	ctx := context.Background()
	if err := s.bootstrapDBs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.platformRoutes(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.tenant(ctx, project); err != nil {
		t.Fatal(err)
	}
	changed, err := s.appHost(ctx, AppHost(project))
	if err != nil {
		t.Fatal(err)
	}
	return changed
}

func TestSeedIsIdempotent(t *testing.T) {
	priv, pub, err := GenerateIdentityKey()
	if err != nil {
		t.Fatal(err)
	}
	f := newFakePlatform(t, pub)
	sec := &Secrets{Version: 1, IdentityPrivate: priv, IdentityPublic: pub, Services: map[string]ServiceCreds{}}
	saves := 0
	s := newSeeder(f.ports(), sec, func() error { saves++; return nil })
	s.now = func() time.Time { return time.Unix(1700000000, 0) }

	if !runSeed(t, s, "shop") {
		t.Fatal("first seed must add the app host")
	}
	if f.count("create_db") != 4 || f.count("create_db_key") != 4 || len(sec.Services) != 4 {
		t.Fatalf("databases: %v %v", f.calls, sec.Services)
	}
	if f.count("create_project") != 1 || f.count("create_key") != 2 || f.count("key_for_platform-services") != 1 || f.count("key_for_"+sec.ProjectID) != 1 {
		t.Fatalf("tenant: %v", f.calls)
	}
	if sec.APIKey == nil || sec.ServiceKey == nil || sec.ProjectID == "" || sec.Project != "shop" || saves == 0 {
		t.Fatalf("secrets: %+v", sec)
	}
	for _, id := range []string{"platform-inceptiondb", "platform-files", "platform-lambdas", "platform-logs", "platform-services"} {
		if f.doc(id) == nil {
			t.Fatalf("no %s", id)
		}
	}
	if !routesTo(f.doc("platform-lambdas"), "lambda.localhost", "http://127.0.0.1:2") {
		t.Fatalf("lambda route: %v", f.doc("platform-lambdas"))
	}
	// the app host replaces the apps domain host Glue gave the project
	b, _ := json.Marshal(f.doc(sec.ProjectID)["routers"])
	if !strings.Contains(string(b), `"name":"shop.localhost","verified":true`) || strings.Contains(string(b), "holacloud.app") {
		t.Fatalf("app host: %s", b)
	}
	// every Glue call is on a *.localhost host
	for _, h := range f.hosts {
		if !strings.HasPrefix(h, "projects.localhost:") {
			t.Fatalf("glue host %q", h)
		}
	}

	// second run (restart of hola dev): nothing is created or changed
	before := map[string]int{}
	for k, v := range f.calls {
		before[k] = v
	}
	s2 := newSeeder(f.ports(), sec, func() error { return nil })
	if runSeed(t, s2, "shop") {
		t.Fatal("second seed changed the app host")
	}
	for _, k := range []string{"create_db", "create_db_key", "create_project", "create_key", "login", "projects_insert", "projects_patch"} {
		if f.calls[k] != before[k] {
			t.Fatalf("second seed: %s %d -> %d", k, before[k], f.calls[k])
		}
	}

	// another port base: the platform routes are re-pointed, nothing else
	p := f.ports()
	p.Lambdas = 99
	s3 := newSeeder(p, sec, func() error { return nil })
	runSeed(t, s3, "shop")
	if f.count("projects_patch") != before["projects_patch"]+1 || f.count("create_project") != 1 {
		t.Fatalf("new ports: %v", f.calls)
	}
	if !routesTo(f.doc("platform-lambdas"), "lambda.localhost", "http://127.0.0.1:99") {
		t.Fatalf("lambda route not re-pointed: %v", f.doc("platform-lambdas"))
	}

	// a lost project (data reset by hand) is created again with a new key
	f.mu.Lock()
	for _, d := range f.docs {
		if d["id"] == sec.ProjectID {
			d["id"] = "gone"
		}
	}
	f.mu.Unlock()
	oldKey := sec.APIKey.APIKey
	runSeed(t, newSeeder(p, sec, func() error { return nil }), "shop")
	if f.count("create_project") != 2 || sec.APIKey.APIKey == oldKey || f.count("key_for_platform-services") != 1 {
		t.Fatalf("recreate: %v %+v", f.calls, sec)
	}
}

func TestSeedPartialResume(t *testing.T) {
	priv, pub, _ := GenerateIdentityKey()
	f := newFakePlatform(t, pub)
	sec := &Secrets{Version: 1, IdentityPrivate: priv, IdentityPublic: pub, Services: map[string]ServiceCreds{}}
	s := newSeeder(f.ports(), sec, func() error { return nil })
	runSeed(t, s, "shop")
	// an interrupted first run: the service key was never created
	sec.ServiceKey = nil
	delete(sec.Services, "logs")
	runSeed(t, newSeeder(f.ports(), sec, func() error { return nil }), "shop")
	if f.count("create_db") != 5 || f.count("create_project") != 1 || f.count("key_for_platform-services") != 2 || f.count("key_for_"+sec.ProjectID) != 1 {
		t.Fatalf("resume: %v", f.calls)
	}
	// a wrong identity key is rejected by inceptiondb: the seed reports it
	other, _, _ := GenerateIdentityKey()
	sec.IdentityPrivate = other
	delete(sec.Services, "files")
	if err := newSeeder(f.ports(), sec, func() error { return nil }).bootstrapDBs(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("bad identity: %v", err)
	}
}
