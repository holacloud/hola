// Package fakeplatform is an in-memory hola.cloud for tests: one httptest
// server answering every service by host (lambda.<domain>, inceptiondb...,
// files..., projects..., instantlogs...) with the error formats of the real
// services.
package fakeplatform

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"crypto/sha256"
	"encoding/hex"

	"github.com/holacloud/hola/internal/platform"
)

// Domain of the fake platform.
const Domain = "hola.test"

type Lambda struct {
	ID, Name, Method, Path, Code, Language string
}

type Index = platform.Index

type Collection struct {
	Name    string
	Indexes map[string]Index
	Docs    []map[string]any
}

type Database struct {
	ID, Name    string
	Collections map[string]*Collection
}

type File struct {
	ID, Name, Mime string
	Data           []byte
}

type Bucket struct {
	ID, Name string
	Files    []*File // in insertion order, duplicates allowed (like files)
}

// Fake is the in-memory platform of one project.
type Fake struct {
	Server    *httptest.Server
	ProjectID string
	Key       platform.Credentials
	// Token, when set, is also accepted as "Authorization: Bearer <Token>"
	// (a workload credential of the project, like the deployer's).
	Token string
	// Bearer records the bearer tokens received, in order.
	Bearer []string

	// Auth answers auth.<domain>; nil is a Glue without the device login.
	Auth http.Handler

	// ReplaceOnPut makes PUT replace an existing file (newer files service);
	// when false every PUT adds a copy (older files service).
	ReplaceOnPut bool

	// ProjectsAPI enables GET project / PATCH routers with API keys (the
	// F4 contract). When false they answer 401 like Glue before F4.
	ProjectsAPI bool
	// RunAPI enables run's /api with API keys; FailDeploys makes every run
	// deployment fail.
	RunAPI      bool
	FailDeploys bool
	// ConfigAPI enables the project config and secrets endpoints of the
	// Projects API (Glue with project config). When false they answer 404.
	ConfigAPI bool
	// LegacyLoggerIDs makes instantlogs behave as before the short logger
	// ids: only logger-project-<project id> exists, and unknown loggers
	// answer 500 "... not found". When false the project logger is
	// logger-<uuid> and the legacy id is an alias of it.
	LegacyLoggerIDs bool

	mu        sync.Mutex
	seq       int
	Lambdas   []*Lambda
	Databases []*Database
	Buckets   []*Bucket
	Routers   []json.RawMessage
	App       string // app recorded in the project
	NoAppAPI  bool   // Glue before PUT /v0/projects/{id}/app
	// Project config and secrets (Glue). Secret values are kept so tests
	// can check what was stored; the fake never returns them.
	Config        map[string]string
	Secrets       map[string]string
	ConfigUpdated map[string]time.Time // "config/K" or "secrets/N" -> updated_at
	// run: services, registry blobs (by digest) and manifests (repo:ref)
	RunServices []*RunService
	Blobs       map[string][]byte
	Manifests   map[string]storedManifest
	Logs        []string // frames
	// Queues (name -> messages) and KV (collection -> keys); with
	// NoQueueLen the queues do not say how many messages they have.
	Queues     map[string]int
	KV         map[string][]string
	NoQueueLen bool
	// RunPlan is the answer of GET /api/plan of run (nil: an older run
	// without it); RunPlanStatus, when set, makes it fail.
	RunPlan       map[string]any
	RunPlanStatus int
	// LoggerRequests records the logger ids requested from instantlogs.
	LoggerRequests []string
	logCh          chan struct{}
	// Calls records the mutating requests: "METHOD host path".
	Calls []string
}

// New starts a fake platform for a project with one host.
func New(projectID string) *Fake {
	f := &Fake{
		ProjectID:     projectID,
		Key:           platform.Credentials{APIKey: "key-" + projectID, APISecret: "secret"},
		ProjectsAPI:   true,
		RunAPI:        true,
		ConfigAPI:     true,
		Config:        map[string]string{},
		Secrets:       map[string]string{},
		ConfigUpdated: map[string]time.Time{},
		Queues:        map[string]int{},
		KV:            map[string][]string{},
		Blobs:         map[string][]byte{},
		Manifests:     map[string]storedManifest{},
		logCh:         make(chan struct{}, 1),
	}
	f.Routers = []json.RawMessage{json.RawMessage(`{"type":"","hosts":[{"name":"app-1.` + Domain + `","verified":true,"creation_timestamp":1}],"config":null}`)}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// Close stops the server.
func (f *Fake) Close() { f.Server.Close() }

// Endpoint of the fake.
func (f *Fake) Endpoint() platform.Endpoint {
	return platform.Endpoint{Domain: Domain, Scheme: "http"}
}

// NewClient returns a platform client that reaches the fake whatever the
// endpoint (signature of platform.New).
func (f *Fake) NewClient(e platform.Endpoint, c platform.Credentials) *platform.Client {
	e.Scheme, e.Port = "http", ""
	cl := platform.New(e, c)
	addr := f.Server.Listener.Addr().String()
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	cl.HTTP = &http.Client{Transport: tr}
	cl.StreamHTTP = &http.Client{Transport: tr}
	return cl
}

// Client returns a client with the project key.
func (f *Fake) Client() *platform.Client { return f.NewClient(f.Endpoint(), f.Key) }

// ResetCalls forgets the recorded calls.
func (f *Fake) ResetCalls() {
	f.mu.Lock()
	f.Calls = nil
	f.mu.Unlock()
}

// MutatingCalls returns the recorded mutating calls.
func (f *Fake) MutatingCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.Calls...)
}

func (f *Fake) id(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s%04d", prefix, f.seq)
}

// AddLog appends an event to the project logger.
func (f *Fake) AddLog(meta map[string]any, message string) {
	meta["project_id"] = f.ProjectID
	b, _ := json.Marshal(meta)
	f.mu.Lock()
	f.Logs = append(f.Logs, fmt.Sprintf("%d:%d:%s:%s\n", len(b), len(message), b, message))
	f.mu.Unlock()
	select {
	case f.logCh <- struct{}{}:
	default:
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// error formats of the services
func identityError(w http.ResponseWriter, status int, code, msg, hint string) {
	writeJSON(w, status, map[string]string{"code": code, "message": msg, "hint": hint})
}

func boxError(w http.ResponseWriter, status int, name, msg string) {
	e := map[string]string{"message": msg}
	if name != "" {
		e["name"] = name
	} else {
		e["description"] = "Unexpected error"
	}
	writeJSON(w, status, map[string]any{"error": e})
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	service, _, _ := strings.Cut(host, ".")
	if service == "auth" {
		if f.Auth != nil {
			f.Auth.ServeHTTP(w, r)
			return
		}
		writeJSON(w, 200, map[string]any{"error": "Method Not Allowed"}) // what Glue answered before
		return
	}

	key, secret := r.Header.Get("Api-Key"), r.Header.Get("Api-Secret")
	if u, p, ok := r.BasicAuth(); ok && service == "run" && strings.HasPrefix(r.URL.Path, "/v2/") {
		key, secret = u, p
	}
	bearer, isBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if isBearer {
		f.mu.Lock()
		f.Bearer = append(f.Bearer, bearer)
		f.mu.Unlock()
	}
	if f.Token != "" && isBearer && bearer == f.Token {
		key, secret = f.Key.APIKey, f.Key.APISecret
	}
	if key != f.Key.APIKey || secret != f.Key.APISecret {
		if service == "projects" {
			writeJSON(w, 401, map[string]any{"error": map[string]string{"message": "unauthorized", "description": "user is not authenticated"}})
			return
		}
		identityError(w, 401, "unauthenticated", "authentication required", "send a session, an API key or a workload token")
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !(r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, ":listIndexes") || strings.HasSuffix(r.URL.Path, ":find"))) {
		f.Calls = append(f.Calls, r.Method+" "+service+" "+r.URL.Path)
	}
	f.mu.Unlock()

	switch service {
	case "lambda":
		f.serveLambda(w, r, body)
	case "inceptiondb":
		f.serveDB(w, r, body)
	case "files":
		f.serveFiles(w, r, body)
	case "projects":
		f.serveProjects(w, r, body)
	case "instantlogs":
		f.serveLogs(w, r)
	case "run":
		f.serveRun(w, r, body)
	case "queues":
		f.serveQueues(w, r, body)
	case "kvnode":
		f.serveKV(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *Fake) serveLambda(w http.ResponseWriter, r *http.Request, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch {
	case p == "/me" && r.Method == "GET":
		writeJSON(w, 200, map[string]string{"id": "apikey:" + f.Key.APIKey, "kind": "apikey", "project_id": f.ProjectID})
	case p == "/api/v0/lambdas" && r.Method == "GET":
		out := []map[string]string{}
		for _, l := range f.Lambdas {
			out = append(out, map[string]string{"id": l.ID, "name": l.Name, "method": l.Method, "path": l.Path})
		}
		writeJSON(w, 200, out)
	case p == "/api/v0/lambdas" && r.Method == "POST":
		var in platform.Lambda
		json.Unmarshal(body, &in)
		if in.Language == "" {
			in.Language = "javascript"
		}
		l := &Lambda{ID: f.id("lambda-"), Name: in.Name, Method: in.Method, Path: in.Path, Code: in.Code, Language: in.Language}
		f.Lambdas = append(f.Lambdas, l)
		writeJSON(w, 200, l.json())
	case strings.HasPrefix(p, "/api/v0/lambdas/"):
		id := strings.TrimPrefix(p, "/api/v0/lambdas/")
		idx := -1
		for i, l := range f.Lambdas {
			if l.ID == id {
				idx = i
			}
		}
		if idx < 0 {
			writeJSON(w, 404, map[string]string{"error": fmt.Sprintf("Lambda '%s' not found", id)})
			return
		}
		l := f.Lambdas[idx]
		switch r.Method {
		case "GET":
			writeJSON(w, 200, l.json())
		case "DELETE":
			f.Lambdas = append(f.Lambdas[:idx], f.Lambdas[idx+1:]...)
			writeJSON(w, 200, l.json())
		case "PATCH":
			var in platform.LambdaInput
			json.Unmarshal(body, &in)
			if in.Code != nil && strings.Contains(*in.Code, "SYNTAX ERROR") {
				writeJSON(w, 400, map[string]string{"error": "SyntaxError: Unexpected identifier"})
				return
			}
			if in.Name != nil {
				l.Name = *in.Name
			}
			if in.Method != nil {
				l.Method = *in.Method
			}
			if in.Path != nil {
				l.Path = *in.Path
			}
			if in.Code != nil {
				l.Code = *in.Code
			}
			if in.Language != nil {
				l.Language = *in.Language
			}
			writeJSON(w, 200, l.json())
		}
	default:
		http.NotFound(w, r)
	}
}

func (l *Lambda) json() map[string]string {
	return map[string]string{"id": l.ID, "name": l.Name, "method": l.Method, "path": l.Path, "code": l.Code, "language": l.Language}
}

var colAction = regexp.MustCompile(`^/v1/databases/([^/]+)/collections/([^/:]+):(\w+)$`)

func (f *Fake) findDB(id string) *Database {
	for _, d := range f.Databases {
		if d.ID == id {
			return d
		}
	}
	return nil
}

func (f *Fake) serveDB(w http.ResponseWriter, r *http.Request, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	if p == "/v1/databases" {
		switch r.Method {
		case "GET":
			out := []map[string]any{}
			for _, d := range f.Databases {
				out = append(out, map[string]any{"id": d.ID, "name": d.Name, "owners_length": 0})
			}
			writeJSON(w, 200, out)
		case "POST":
			var in struct{ Name string }
			json.Unmarshal(body, &in)
			d := &Database{ID: f.id("db-"), Name: in.Name, Collections: map[string]*Collection{}}
			f.Databases = append(f.Databases, d)
			writeJSON(w, 201, map[string]any{"id": d.ID, "name": d.Name})
		}
		return
	}
	if m := colAction.FindStringSubmatch(p); m != nil && r.Method == "POST" {
		d := f.findDB(m[1])
		if d == nil {
			identityError(w, 404, "database_not_found", "database not found", "")
			return
		}
		col := d.Collections[m[2]]
		switch m[3] {
		case "listIndexes":
			if col == nil {
				boxError(w, 500, "", "collection not found")
				return
			}
			out := []Index{}
			for _, ix := range col.Indexes {
				out = append(out, ix)
			}
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			writeJSON(w, 200, out)
		case "createIndex":
			if col == nil { // like inceptiondb: created on the fly
				col = &Collection{Name: m[2], Indexes: map[string]Index{}}
				d.Collections[m[2]] = col
			}
			var ix Index
			json.Unmarshal(body, &ix)
			if _, ok := col.Indexes[ix.Name]; ok {
				boxError(w, 500, "", "index '"+ix.Name+"' already exists")
				return
			}
			switch ix.Type {
			case "map", "btree", "fts", "pk":
			default:
				boxError(w, 500, "", fmt.Sprintf("unexpected type '%s' instead of [map|btree|fts|pk]", ix.Type))
				return
			}
			col.Indexes[ix.Name] = ix
			writeJSON(w, 201, ix)
		case "dropIndex":
			var in struct{ Name string }
			json.Unmarshal(body, &in)
			if col == nil || col.Indexes[in.Name].Name == "" {
				boxError(w, 400, "", "index '"+in.Name+"' not found")
				return
			}
			delete(col.Indexes, in.Name)
			w.WriteHeader(204)
		case "find":
			if col == nil {
				boxError(w, 500, "", "collection not found")
				return
			}
			in := struct {
				Filter map[string]any `json:"filter"`
				Skip   int            `json:"skip"`
				Limit  int            `json:"limit"`
			}{Limit: 1}
			json.Unmarshal(body, &in)
			w.Header().Set("Content-Type", "application/json")
			for _, doc := range col.Docs {
				if in.Limit == 0 {
					break
				}
				if !matches(doc, in.Filter) {
					continue
				}
				if in.Skip > 0 {
					in.Skip--
					continue
				}
				b, _ := json.Marshal(doc)
				w.Write(append(b, '\n'))
				in.Limit--
			}
		case "dropCollection":
			delete(d.Collections, m[2])
			w.WriteHeader(200)
		default:
			http.NotFound(w, r)
		}
		return
	}
	parts := strings.Split(strings.TrimPrefix(p, "/v1/databases/"), "/")
	d := f.findDB(parts[0])
	if d == nil {
		identityError(w, 404, "database_not_found", "database not found", "")
		return
	}
	switch {
	case len(parts) == 1 && r.Method == "DELETE":
		for i, x := range f.Databases {
			if x == d {
				f.Databases = append(f.Databases[:i], f.Databases[i+1:]...)
				break
			}
		}
		w.WriteHeader(200)
	case len(parts) == 2 && parts[1] == "collections" && r.Method == "GET":
		out := []map[string]any{}
		for _, name := range sortedCols(d) {
			out = append(out, map[string]any{"name": name, "total": 0, "indexes": len(d.Collections[name].Indexes), "defaults": map[string]string{"id": "uuid()"}})
		}
		writeJSON(w, 200, out)
	case len(parts) == 2 && parts[1] == "collections" && r.Method == "POST":
		var in struct{ Name string }
		json.Unmarshal(body, &in)
		if _, ok := d.Collections[in.Name]; ok {
			boxError(w, 409, "", "collection already exists")
			return
		}
		d.Collections[in.Name] = &Collection{Name: in.Name, Indexes: map[string]Index{}}
		writeJSON(w, 201, map[string]any{"name": in.Name})
	default:
		http.NotFound(w, r)
	}
}

// matches is the equality filter of inceptiondb (top level fields only).
func matches(doc, filter map[string]any) bool {
	for k, v := range filter {
		a, _ := json.Marshal(doc[k])
		b, _ := json.Marshal(v)
		if string(a) != string(b) {
			return false
		}
	}
	return true
}

// InsertDocument adds a document to a collection of the database with that
// name (created if missing).
func (f *Fake) InsertDocument(dbName, collection string, doc map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.Databases {
		if d.Name != dbName {
			continue
		}
		col := d.Collections[collection]
		if col == nil {
			col = &Collection{Name: collection, Indexes: map[string]Index{}}
			d.Collections[collection] = col
		}
		col.Docs = append(col.Docs, doc)
		return
	}
	panic("fakeplatform: no database " + dbName)
}

func sortedCols(d *Database) []string {
	var names []string
	for n := range d.Collections {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (f *Fake) findBucket(id string) *Bucket {
	for _, b := range f.Buckets {
		if b.ID == id {
			return b
		}
	}
	return nil
}

var fileRe = regexp.MustCompile(`^/v1/buckets/([^/]+)/(files|list)/(.*)$`)

func (f *Fake) serveFiles(w http.ResponseWriter, r *http.Request, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	if p == "/v1/buckets" {
		switch r.Method {
		case "GET":
			out := []map[string]any{}
			for _, b := range f.Buckets {
				out = append(out, map[string]any{"id": b.ID, "name": b.Name, "project_id": f.ProjectID})
			}
			writeJSON(w, 200, out)
		case "POST":
			var in struct{ Name string }
			json.Unmarshal(body, &in)
			b := &Bucket{ID: f.id("bucket-"), Name: in.Name}
			f.Buckets = append(f.Buckets, b)
			writeJSON(w, 200, map[string]any{"id": b.ID, "name": b.Name})
		}
		return
	}
	if id, ok := strings.CutPrefix(p, "/v1/buckets/"); ok && !strings.Contains(id, "/") && r.Method == "DELETE" {
		for i, b := range f.Buckets {
			if b.ID == id {
				f.Buckets = append(f.Buckets[:i], f.Buckets[i+1:]...)
				writeJSON(w, 200, map[string]any{"id": b.ID, "name": b.Name})
				return
			}
		}
		boxError(w, 404, "BucketNotFound", "bucket not found")
		return
	}
	m := fileRe.FindStringSubmatch(r.URL.EscapedPath())
	if m == nil {
		http.NotFound(w, r)
		return
	}
	b := f.findBucket(m[1])
	if b == nil {
		boxError(w, 404, "BucketNotFound", "bucket not found")
		return
	}
	name, _ := url.PathUnescape(m[3])
	if m[2] == "list" {
		out := []map[string]any{}
		for _, fl := range b.Files {
			if strings.HasPrefix(fl.Name, name) {
				sum := sha256.Sum256(fl.Data)
				out = append(out, map[string]any{"id": fl.ID, "name": fl.Name, "size": len(fl.Data), "hash_sha256": hex.EncodeToString(sum[:]), "mime_type": fl.Mime, "status": "available"})
			}
		}
		writeJSON(w, 200, out)
		return
	}
	switch r.Method {
	case "PUT":
		fl := &File{ID: f.id("file-"), Name: name, Mime: r.Header.Get("Content-Type"), Data: body}
		if f.ReplaceOnPut {
			for _, old := range b.Files {
				if old.Name == name {
					old.Data, old.Mime = body, fl.Mime
					writeJSON(w, 200, map[string]any{"id": old.ID, "name": old.Name})
					return
				}
			}
		}
		b.Files = append(b.Files, fl)
		writeJSON(w, 200, map[string]any{"id": fl.ID, "name": fl.Name})
	case "GET", "DELETE":
		for i, fl := range b.Files {
			if fl.Name == name {
				if r.Method == "GET" {
					w.Write(fl.Data)
				} else {
					b.Files = append(b.Files[:i], b.Files[i+1:]...)
				}
				return
			}
		}
		boxError(w, 404, "FileNotFound", "file not found")
	}
}

// Router as stored (subset used by the fake to validate hosts).
type routerHosts struct {
	Type  string   `json:"type"`
	Paths []string `json:"paths"`
	Hosts []struct {
		Name string `json:"name"`
	} `json:"hosts"`
}

func (f *Fake) serveProjects(w http.ResponseWriter, r *http.Request, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ProjectsAPI {
		writeJSON(w, 401, map[string]any{"error": map[string]string{"message": "unauthorized", "description": "user is not authenticated"}})
		return
	}
	base := "/v0/projects/" + f.ProjectID
	switch {
	case r.URL.Path == base && r.Method == "GET":
		writeJSON(w, 200, map[string]any{"id": f.ProjectID, "name": "fake", "routers": f.Routers, "app": f.App})
	case r.URL.Path == base+"/app" && r.Method == "PUT" && !f.NoAppAPI:
		var in struct{ Name string }
		if json.Unmarshal(body, &in) != nil || in.Name == "" {
			glueError(w, 400, "invalid_app_name", "bad name", "")
			return
		}
		f.App = in.Name
		writeJSON(w, 200, map[string]any{"id": f.ProjectID, "app": f.App})
	case r.URL.Path == base+"/routers" && r.Method == "PATCH":
		var in struct {
			Routers []json.RawMessage `json:"routers"`
		}
		if err := json.Unmarshal(body, &in); err != nil || in.Routers == nil {
			boxError(w, 400, "RoutersRequired", "routers are required")
			return
		}
		owned := map[string]bool{}
		for _, raw := range f.Routers {
			var rh routerHosts
			json.Unmarshal(raw, &rh)
			for _, h := range rh.Hosts {
				owned[h.Name] = true
			}
		}
		routes := map[string]bool{}
		for _, raw := range in.Routers {
			var rh routerHosts
			json.Unmarshal(raw, &rh)
			if len(rh.Paths) > 20 {
				boxError(w, 400, "InvalidRouterPath", "a router can declare at most 20 paths")
				return
			}
			if len(rh.Paths) == 0 {
				rh.Paths = []string{"/"}
			}
			switch strings.ToLower(rh.Type) {
			case "", "lambda", "proxy", "static", "container":
			default:
				boxError(w, 400, "InvalidRouterType", "router type '"+rh.Type+"' is not supported")
				return
			}
			for _, h := range rh.Hosts {
				if !owned[h.Name] {
					boxError(w, 400, "UnknownHost", "host '"+h.Name+"' does not belong to this project; add it with the domain validation flow")
					return
				}
				for _, p := range rh.Paths {
					if routes[h.Name+" "+p] {
						boxError(w, 400, "DuplicatedRoute", "path '"+p+"' of host '"+h.Name+"' is served by more than one router")
						return
					}
					routes[h.Name+" "+p] = true
				}
			}
		}
		f.Routers = in.Routers
		writeJSON(w, 200, map[string]any{"id": f.ProjectID, "routers": f.Routers})
	case r.URL.Path == base+"/config" || strings.HasPrefix(r.URL.Path, base+"/config/") || strings.HasPrefix(r.URL.Path, base+"/secrets/"):
		f.serveProjectConfig(w, r, body, strings.TrimPrefix(r.URL.Path, base+"/"))
	case strings.HasPrefix(r.URL.Path, "/v0/projects/"):
		writeJSON(w, 403, map[string]any{"error": map[string]string{"name": "Forbidden", "message": "not owner"}})
	default:
		http.NotFound(w, r)
	}
}

// glueError is the error body of Glue's Projects API for holaidentity
// errors: {"error": {"code", "message", "hint"}}.
func glueError(w http.ResponseWriter, status int, code, msg, hint string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg, "hint": hint}})
}

var projectNameRe = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)

// serveProjectConfig answers /v0/projects/{id}/config[/K] and /secrets/N
// like Glue (f.mu held). rest is "config", "config/K" or "secrets/N".
func (f *Fake) serveProjectConfig(w http.ResponseWriter, r *http.Request, body []byte, rest string) {
	if !f.ConfigAPI {
		boxError(w, 404, "", "resource not found")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if rest == "config" {
		if r.Method != "GET" {
			boxError(w, 405, "", "method not allowed")
			return
		}
		cfg := map[string]any{}
		for k, v := range f.Config {
			cfg[k] = map[string]any{"value": v, "updated_at": f.ConfigUpdated["config/"+k]}
		}
		sec := map[string]any{}
		for k := range f.Secrets {
			sec[k] = map[string]any{"updated_at": f.ConfigUpdated["secrets/"+k]}
		}
		writeJSON(w, 200, map[string]any{"config": cfg, "secrets": sec})
		return
	}
	kind, name, _ := strings.Cut(rest, "/")
	store, label := f.Config, "config"
	if kind == "secrets" {
		store, label = f.Secrets, "secret"
	}
	if !projectNameRe.MatchString(name) {
		glueError(w, 400, "invalid_"+label+"_name", "invalid "+label+" name", "names match ^[A-Z_][A-Z0-9_]{0,63}$")
		return
	}
	switch r.Method {
	case "PUT":
		var in struct {
			Value *string `json:"value"`
		}
		if err := json.Unmarshal(body, &in); err != nil || in.Value == nil {
			glueError(w, 400, "value_required", `the body must be {"value": "<string>"}`, "")
			return
		}
		store[name] = *in.Value
		now := time.Now().UTC()
		f.ConfigUpdated[kind+"/"+name] = now
		out := map[string]any{"name": name, "updated_at": now}
		if kind == "config" {
			out["value"] = *in.Value
		}
		writeJSON(w, 200, out)
	case "DELETE":
		if _, ok := store[name]; !ok {
			glueError(w, 404, label+"_not_found", label+" "+name+" is not set", "")
			return
		}
		delete(store, name)
		delete(f.ConfigUpdated, kind+"/"+name)
		w.WriteHeader(204)
	default:
		boxError(w, 405, "", "method not allowed")
	}
}

func (f *Fake) serveLogs(w http.ResponseWriter, r *http.Request) {
	loggerID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/loggers/"), "/filter")
	f.mu.Lock()
	f.LoggerRequests = append(f.LoggerRequests, loggerID)
	legacy := f.LegacyLoggerIDs
	f.mu.Unlock()
	ids := []string{"logger-project-" + f.ProjectID}
	if !legacy {
		ids = append(ids, "logger-"+strings.TrimPrefix(f.ProjectID, "project-"))
	}
	if !strings.HasSuffix(r.URL.Path, "/filter") || !contains(ids, loggerID) {
		if legacy {
			boxError(w, 500, "", "INTERCEPTOR SAYS: logger '"+loggerID+"' not found")
		} else {
			identityError(w, 404, "logger_not_found", "logger '"+loggerID+"' not found", "")
		}
		return
	}
	var res []*regexp.Regexp
	for _, e := range r.URL.Query()["regex"] {
		re, err := regexp.Compile(e)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		res = append(res, re)
	}
	follow := r.URL.Query().Get("follow") != ""
	sent := 0
	flusher, _ := w.(http.Flusher)
	for {
		f.mu.Lock()
		lines := append([]string(nil), f.Logs[sent:]...)
		sent = len(f.Logs)
		f.mu.Unlock()
		for _, frame := range lines {
			for _, line := range strings.SplitAfter(frame, "\n") {
				if line == "" {
					continue
				}
				ok := true
				for _, re := range res {
					if !re.MatchString(line) {
						ok = false
					}
				}
				if ok {
					io.WriteString(w, line)
				}
			}
		}
		if flusher != nil {
			flusher.Flush()
		}
		if !follow {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-f.logCh:
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Locked runs fn with the state of the fake locked (to read it while the
// server may be serving).
func (f *Fake) Locked(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}
