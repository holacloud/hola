package devcloud

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/holacloud/hola/internal/platform"
)

// LoopbackTransport sends every request for localhost, *.localhost or
// 127.0.0.1 to 127.0.0.1 (whatever the resolver says) and never through a
// proxy: the local cloud is only reachable on the loopback.
func LoopbackTransport() *http.Transport {
	d := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if !IsLoopbackHost(host) {
			return nil, fmt.Errorf("the local cloud only dials loopback hosts, not %s", host)
		}
		return d.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
	}
	return t
}

// IsLoopbackHost tells whether host is localhost, *.localhost or a
// loopback IP.
func IsLoopbackHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Platform services that keep their data in inceptiondb-saas (one database
// and API key each).
var serviceDBs = []string{"glue", "files", "lambdas", "logs"}

// DevUser is the user of the dev login (Glue's /auth/fake-login): it owns
// the dev project and the platform projects.
const DevUser = "local-admin"

// seeder creates what a fresh local cloud needs, idempotently: every step
// checks the platform (or the secrets) first and records what it created.
type seeder struct {
	http  *http.Client
	ports Ports
	sec   *Secrets
	save  func() error
	now   func() time.Time
}

func newSeeder(ports Ports, sec *Secrets, save func() error) *seeder {
	return &seeder{
		http:  &http.Client{Timeout: 30 * time.Second, Transport: LoopbackTransport()},
		ports: ports, sec: sec, save: save, now: time.Now,
	}
}

func (s *seeder) inception() string {
	return "http://127.0.0.1:" + strconv.Itoa(s.ports.InceptionDB) + "/v1"
}

func (s *seeder) glue(host string) string {
	return "http://" + host + "." + Domain + ":" + strconv.Itoa(s.ports.Glue)
}

// call sends a JSON request and decodes a 2xx JSON response into out.
func (s *seeder) call(ctx context.Context, method, u string, hdr http.Header, body, out any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, r)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, data, fmt.Errorf("%s %s: %d %s", method, redactURL(u), resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, data, fmt.Errorf("%s %s: decode: %v", method, redactURL(u), err)
		}
	}
	return resp.StatusCode, data, nil
}

func redactURL(u string) string {
	if p, err := url.Parse(u); err == nil {
		p.RawQuery = ""
		return p.String()
	}
	return u
}

// bootstrapDBs creates one inceptiondb database and API key per platform
// service, as the platform operator (a user token signed with the local
// Glue key, before Glue runs).
func (s *seeder) bootstrapDBs(ctx context.Context) error {
	for _, svc := range serviceDBs {
		if c, ok := s.sec.Services[svc]; ok && c.DB != "" && c.Key != "" {
			continue
		}
		token, err := signUserToken(s.sec.IdentityPrivate, "user-platform-ops", "inceptiondb."+Domain, s.now())
		if err != nil {
			return err
		}
		hdr := http.Header{"X-Hola-Identity": {token}}
		var db struct {
			ID string `json:"id"`
		}
		if _, _, err := s.call(ctx, http.MethodPost, s.inception()+"/databases", hdr, map[string]any{"name": "platform-" + svc}, &db); err != nil {
			return fmt.Errorf("create database platform-%s: %w", svc, err)
		}
		var key struct {
			Key    string `json:"key"`
			Secret string `json:"secret"`
		}
		if _, _, err := s.call(ctx, http.MethodPost, s.inception()+"/databases/"+url.PathEscape(db.ID)+":createApiKey", hdr, map[string]any{"name": "service"}, &key); err != nil {
			return fmt.Errorf("create API key of platform-%s: %w", svc, err)
		}
		s.sec.Services[svc] = ServiceCreds{DB: db.ID, Key: key.Key, Secret: key.Secret}
		if err := s.save(); err != nil {
			return err
		}
	}
	return nil
}

// glueDB calls a collection of Glue's database (where Glue keeps the
// projects and their routers).
func (s *seeder) glueDB(ctx context.Context, collection, action string, body any) ([]byte, error) {
	c := s.sec.Services["glue"]
	hdr := http.Header{"Api-Key": {c.Key}, "Api-Secret": {c.Secret}}
	u := s.inception() + "/databases/" + url.PathEscape(c.DB) + "/collections/" + url.PathEscape(collection) + ":" + action
	status, data, err := s.call(ctx, http.MethodPost, u, hdr, body, nil)
	if err != nil && action == "find" && status == http.StatusNotFound {
		return nil, nil // no collection yet: nothing found
	}
	return data, err
}

// findProject returns the project document stored by Glue (nil when
// missing).
func (s *seeder) findProject(ctx context.Context, id string) (map[string]any, error) {
	data, err := s.glueDB(ctx, "projects", "find", map[string]any{"filter": map[string]any{"id": id}, "limit": 1})
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(line, &doc); err != nil {
			return nil, fmt.Errorf("decode project %s: %w", id, err)
		}
		if doc["id"] == id {
			return doc, nil
		}
	}
	return nil, nil
}

func (s *seeder) patchProject(ctx context.Context, id string, patch map[string]any) error {
	patch["update_timestamp"] = s.now().UnixNano() // Glue reloads a project when it changes
	_, err := s.glueDB(ctx, "projects", "patch", map[string]any{"filter": map[string]any{"id": id}, "patch": patch})
	return err
}

func hostEntry(name string, now int64) map[string]any {
	return map[string]any{"name": name, "verified": true, "creation_timestamp": now}
}

// platformRoutes registers the services in Glue as system proxy projects
// (like e2e/seed-platform.sh). Existing routes are re-pointed when the ports
// changed (another --port-base).
func (s *seeder) platformRoutes(ctx context.Context) error {
	routes := []struct {
		id, host string
		port     int
	}{
		{"platform-inceptiondb", "inceptiondb." + Domain, s.ports.InceptionDB},
		{"platform-files", "files." + Domain, s.ports.Files},
		{"platform-lambdas", "lambda." + Domain, s.ports.Lambdas},
		{"platform-logs", "instantlogs." + Domain, s.ports.Logs},
	}
	for _, r := range routes {
		now := s.now().UnixNano()
		dest := "http://" + addr(r.port)
		routers := []any{map[string]any{"type": "proxy", "hosts": []any{hostEntry(r.host, now)}, "config": map[string]any{"destination": dest}}}
		doc, err := s.findProject(ctx, r.id)
		if err != nil {
			return err
		}
		if doc == nil {
			_, err = s.glueDB(ctx, "projects", "insert", map[string]any{
				"id": r.id, "name": r.id, "owners": []string{DevUser}, "system": true,
				"auth": map[string]any{"enabled": true}, "apikeys": map[string]any{"enabled": true},
				"create_timestamp": now, "update_timestamp": now, "routers": routers,
			})
		} else if !routesTo(doc, r.host, dest) {
			err = s.patchProject(ctx, r.id, map[string]any{"routers": routers})
		}
		if err != nil {
			return fmt.Errorf("platform route %s: %w", r.host, err)
		}
	}
	// the project that owns the platform service keys (no routes)
	doc, err := s.findProject(ctx, "platform-services")
	if err != nil {
		return err
	}
	if doc == nil {
		now := s.now().UnixNano()
		if _, err := s.glueDB(ctx, "projects", "insert", map[string]any{
			"id": "platform-services", "name": "platform services", "owners": []string{DevUser}, "system": true,
			"routers": []any{}, "create_timestamp": now, "update_timestamp": now,
		}); err != nil {
			return fmt.Errorf("platform-services project: %w", err)
		}
	}
	return nil
}

// routesTo tells whether the first router of doc is a proxy of host to dest.
func routesTo(doc map[string]any, host, dest string) bool {
	routers, _ := doc["routers"].([]any)
	if len(routers) != 1 {
		return false
	}
	r, _ := routers[0].(map[string]any)
	cfg, _ := r["config"].(map[string]any)
	hosts, _ := r["hosts"].([]any)
	if cfg["destination"] != dest || len(hosts) != 1 {
		return false
	}
	h, _ := hosts[0].(map[string]any)
	return h["name"] == host && h["verified"] == true
}

// session logs in as the dev user (Glue's /auth/fake-login, only served in
// -devmode on local hosts) and returns the session cookie.
func (s *seeder) session(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.glue("projects")+"/auth/fake-login", nil)
	if err != nil {
		return "", err
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	for _, c := range resp.Cookies() {
		if c.Name == "SESSION" && c.Value != "" {
			return c.Name + "=" + c.Value, nil
		}
	}
	return "", fmt.Errorf("dev login: no session cookie (status %d): Glue must run with -devmode", resp.StatusCode)
}

type apiKeyOut struct {
	Key    string `json:"key"`
	Secret string `json:"secret"`
}

func (s *seeder) createAPIKey(ctx context.Context, cookie, name, projectID string) (*platform.Credentials, error) {
	var out apiKeyOut
	body := map[string]any{"name": name, "scopes": []any{map[string]any{"projects": []string{projectID}, "host_rules": map[string]string{"*": "{}"}}}}
	if _, _, err := s.call(ctx, http.MethodPost, s.glue("projects")+"/v0/apikeys", http.Header{"Cookie": {cookie}}, body, &out); err != nil {
		return nil, fmt.Errorf("create API key %s: %w", name, err)
	}
	if out.Key == "" || out.Secret == "" {
		return nil, fmt.Errorf("create API key %s: empty key", name)
	}
	return &platform.Credentials{APIKey: out.Key, APISecret: out.Secret}, nil
}

// tenant makes sure the dev project, its API key and the platform service
// key exist (as the dev user, through Glue's projects API).
func (s *seeder) tenant(ctx context.Context, project string) error {
	var doc map[string]any
	if s.sec.ProjectID != "" {
		var err error
		if doc, err = s.findProject(ctx, s.sec.ProjectID); err != nil {
			return err
		}
		if doc == nil { // gone: create it again with a new key
			s.sec.ProjectID, s.sec.APIKey = "", nil
		}
	}
	if doc != nil && s.sec.APIKey != nil && s.sec.ServiceKey != nil {
		return nil
	}
	cookie, err := s.session(ctx)
	if err != nil {
		return err
	}
	if s.sec.ProjectID == "" {
		var out struct {
			ID string `json:"id"`
		}
		if _, _, err := s.call(ctx, http.MethodPost, s.glue("projects")+"/v0/projects", http.Header{"Cookie": {cookie}}, map[string]any{"name": project}, &out); err != nil {
			return fmt.Errorf("create project %s: %w", project, err)
		}
		if out.ID == "" {
			return fmt.Errorf("create project %s: no id", project)
		}
		s.sec.ProjectID, s.sec.Project, s.sec.APIKey = out.ID, project, nil
		if err := s.save(); err != nil {
			return err
		}
	}
	if s.sec.APIKey == nil {
		k, err := s.createAPIKey(ctx, cookie, "hola dev", s.sec.ProjectID)
		if err != nil {
			return err
		}
		s.sec.APIKey = k
		if err := s.save(); err != nil {
			return err
		}
	}
	if s.sec.ServiceKey == nil {
		k, err := s.createAPIKey(ctx, cookie, "lambdas", "platform-services")
		if err != nil {
			return err
		}
		s.sec.ServiceKey = k
		if err := s.save(); err != nil {
			return err
		}
	}
	return nil
}

// appHost makes sure the dev project has host as a verified host. Hosts are
// verified by DNS on the real platform; locally the router is written
// directly (like e2e/seed-app.sh). hola deploy then puts its routers on it.
// Hosts outside *.localhost (Glue gives every new project a
// <name>.holacloud.app host) are dropped: they do not resolve locally.
func (s *seeder) appHost(ctx context.Context, host string) (changed bool, err error) {
	doc, err := s.findProject(ctx, s.sec.ProjectID)
	if err != nil {
		return false, err
	}
	if doc == nil {
		return false, fmt.Errorf("project %s not found", s.sec.ProjectID)
	}
	routers, _ := doc["routers"].([]any)
	found := false
	for _, r := range routers {
		rm, _ := r.(map[string]any)
		if rm == nil {
			continue
		}
		hosts, _ := rm["hosts"].([]any)
		kept := []any{}
		for _, h := range hosts {
			hm, _ := h.(map[string]any)
			name := strings.ToLower(fmt.Sprint(hm["name"]))
			if !strings.HasSuffix(name, "."+Domain) {
				changed = true
				continue
			}
			if name == host && hm["verified"] == true {
				found = true
			}
			kept = append(kept, h)
		}
		rm["hosts"] = kept
	}
	now := s.now().UnixNano()
	if !found {
		changed = true
		if len(routers) == 0 {
			routers = []any{map[string]any{"type": "lambda", "hosts": []any{}, "config": map[string]any{}}}
		}
		r0, _ := routers[0].(map[string]any)
		if r0 == nil {
			return false, fmt.Errorf("project %s: unexpected router", s.sec.ProjectID)
		}
		hosts, _ := r0["hosts"].([]any)
		r0["hosts"] = append(hosts, hostEntry(host, now))
	}
	if !changed {
		return false, nil
	}
	return true, s.patchProject(ctx, s.sec.ProjectID, map[string]any{"routers": routers})
}
