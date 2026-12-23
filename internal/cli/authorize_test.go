package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/holacloud/hola/internal/credentials"
	"github.com/holacloud/hola/internal/platform"
)

const testDeviceCode = "device-code-secret"

// fakeDevice is the device login of Glue. poll answers each poll (n from 1).
type fakeDevice struct {
	mu     sync.Mutex
	starts []map[string]any
	calls  []string
	n      int
	start  func(w http.ResponseWriter) bool
	key    func(w http.ResponseWriter) // creates the key
	revoke func(w http.ResponseWriter, r *http.Request)
	reused int
	poll   func(n int, w http.ResponseWriter)
}

func (d *fakeDevice) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	d.mu.Lock()
	d.calls = append(d.calls, r.URL.Path)
	if r.URL.Path == "/auth/device" {
		d.starts = append(d.starts, in)
	}
	if r.URL.Path == "/auth/device/token" {
		d.n++
	}
	n := d.n
	d.mu.Unlock()
	if r.URL.Path == "/auth/device/revoke" {
		if len(in) != 0 { // nothing but the key itself can be named
			w.WriteHeader(500)
			return
		}
		d.mu.Lock()
		f := d.revoke
		d.mu.Unlock()
		f(w, r)
		return
	}
	if in["reuse"] == true {
		d.mu.Lock()
		d.reused++
		d.mu.Unlock()
	}
	if r.Header.Get("Api-Key") != "" || r.URL.RawQuery != "" || (r.URL.Path != "/auth/device" && in["device_code"] != testDeviceCode) {
		w.WriteHeader(500)
		return
	}
	switch r.URL.Path {
	case "/auth/device":
		if d.start != nil && d.start(w) {
			return
		}
		reply(w, 200, map[string]any{"device_code": testDeviceCode, "user_code": "BCDF-GHJK", "expires_in": 600, "interval": 5,
			"verification_url": "http://auth.hola.test/device", "verification_url_complete": "http://auth.hola.test/device#code=BCDF-GHJK"})
	case "/auth/device/token":
		d.poll(n, w)
	case "/auth/device/key":
		d.key(w)
	default:
		reply(w, 200, map[string]any{"status": "ok"})
	}
}

func (d *fakeDevice) onRevoke(f func(w http.ResponseWriter, r *http.Request)) {
	d.mu.Lock()
	d.revoke = f
	d.mu.Unlock()
}

func (d *fakeDevice) called(path string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if c == path {
			n++
		}
	}
	return n
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func replyError(w http.ResponseWriter, status int, code string) {
	reply(w, status, map[string]any{"error": map[string]string{"code": code, "message": "message of " + code}})
}

type deviceEnv struct {
	*env
	dev     *fakeDevice
	opened  []string
	out     bytes.Buffer
	err     bytes.Buffer
	stdin   string
	tty     bool
	browser bool
}

func setupDevice(t *testing.T) *deviceEnv {
	t.Helper()
	e := &deviceEnv{env: setup(t), dev: &fakeDevice{}, browser: true}
	e.fake.Key = platform.Credentials{APIKey: "key-of-the-test", APISecret: "secret-of-the-test"}
	e.fake.Auth = e.dev
	e.dev.key = e.giveKey
	e.dev.poll = func(n int, w http.ResponseWriter) {
		if n < 3 {
			reply(w, 200, map[string]any{"status": "pending"})
			return
		}
		e.approve(w)
	}
	for _, k := range []string{"HOLA_API_KEY", "HOLA_API_SECRET", "CI"} {
		t.Setenv(k, "")
	}
	t.Chdir(t.TempDir())
	unit, grace, farewell, pause, settle, open := devicePollUnit, deviceGrace, deviceFarewell, deviceMaxPause, deviceKeySettle, openBrowser
	t.Cleanup(func() {
		devicePollUnit, deviceGrace, deviceFarewell, deviceMaxPause, deviceKeySettle, openBrowser = unit, grace, farewell, pause, settle, open
	})
	devicePollUnit, deviceGrace, deviceFarewell, deviceMaxPause, deviceKeySettle = time.Millisecond, 100*time.Millisecond, time.Second, 20*time.Millisecond, time.Millisecond
	openBrowser = func(u string) bool { e.opened = append(e.opened, u); return e.browser }
	return e
}

func (e *deviceEnv) approve(w http.ResponseWriter) {
	reply(w, 200, map[string]any{"status": "approved", "project": map[string]any{"id": projectID, "name": "Mi tienda\x1b[2J", "host": "red-fox.hola.test"}})
}

func (e *deviceEnv) giveKey(w http.ResponseWriter) {
	reply(w, 200, map[string]any{"status": "approved", "api_key": e.fake.Key.APIKey, "api_secret": e.fake.Key.APISecret, "key_name": "hola CLI · laptop",
		"project": map[string]any{"id": projectID, "name": "Mi tienda\x1b[2J", "host": "red-fox.hola.test"}})
}

func (e *deviceEnv) exec(ctx context.Context, args ...string) int {
	e.out.Reset()
	e.err.Reset()
	a := &App{Stdin: strings.NewReader(e.stdin), Stdout: &e.out, Stderr: &e.err, TTY: e.tty}
	code := a.Run(ctx, args)
	all := e.out.String() + e.err.String()
	for _, secret := range []string{e.fake.Key.APISecret, e.fake.Key.APIKey, testDeviceCode, "\x1b"} {
		if secret == e.fake.Key.APIKey && args[0] == "whoami" {
			continue // its id is apikey:<API key>, never the secret
		}
		if strings.Contains(all, secret) {
			e.t.Errorf("the output has %q: %s", secret, all)
		}
	}
	return code
}

func (e *deviceEnv) events() []map[string]any {
	e.t.Helper()
	var l []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(e.out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			e.t.Fatalf("not one JSON per line: %v: %s", err, e.out.String())
		}
		l = append(l, m)
	}
	return l
}

func stored(t *testing.T) *credentials.Key {
	t.Helper()
	f, err := credentials.Load()
	if err != nil {
		t.Fatal(err)
	}
	if d := f.Domains["hola.test"]; d != nil {
		return d.Default
	}
	return nil
}

func TestLoginWithTheBrowser(t *testing.T) {
	e := setupDevice(t)
	if code := e.exec(context.Background(), "login", "--domain", "hola.test"); code != 0 {
		t.Fatalf("login: %d %s %s", code, e.out.String(), e.err.String())
	}
	if s := e.err.String(); !strings.Contains(s, "http://auth.hola.test/device#code=BCDF-GHJK") || !strings.Contains(s, "  BCDF-GHJK\n") {
		t.Fatal("instructions:", s)
	}
	if !strings.Contains(e.out.String(), "Mi tienda") || len(e.opened) != 1 {
		t.Fatal(e.out.String(), e.opened)
	}
	if k := stored(t); k == nil || k.ProjectID != projectID || k.APISecret != e.fake.Key.APISecret {
		t.Fatal("not stored")
	}
	p, _ := credentials.Path()
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal("mode", st.Mode(), err)
	}
	if e.dev.called("/auth/device/ack") != 1 || e.dev.called("/auth/device/cancel") != 0 {
		t.Fatal(e.dev.calls)
	}
	if s := e.dev.starts[0]; s["action"] != "login" || s["os"] == "" || s["version"] == "" {
		t.Fatal(s)
	}

	// Agents: one event per line; the project of hola.yaml goes preselected
	if err := os.WriteFile("hola.yaml", []byte("project: x\nenvironments:\n  app: { project_id: project-other, domain: hola.test }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.dev.n = 0
	if err := os.Remove(p); err != nil { // another machine
		t.Fatal(err)
	}
	if code := e.exec(context.Background(), "login", "--json", "--no-browser"); code != 0 {
		t.Fatal(e.out.String())
	}
	ev := e.events()
	if len(ev) != 2 || ev[0]["event"] != "authorize" || ev[0]["user_code"] != "BCDF-GHJK" || ev[0]["browser_opened"] != false ||
		ev[1]["event"] != "logged_in" || ev[1]["project_id"] != projectID || len(e.opened) != 1 {
		t.Fatal(e.out.String())
	}
	if e.dev.starts[1]["project_id"] != "project-other" || !strings.Contains(e.err.String(), "not the project you chose") {
		t.Fatal(e.dev.starts[1], e.err.String())
	}
}

func TestProjectsCreate(t *testing.T) {
	e := setupDevice(t)
	if code := e.exec(context.Background(), "projects", "create", "Mi tienda", "--domain", "hola.test", "--json"); code != 0 {
		t.Fatal(e.out.String(), e.err.String())
	}
	ev := e.events()
	if ev[1]["event"] != "created" || ev[1]["project_id"] != projectID || ev[1]["host"] != "red-fox.hola.test" {
		t.Fatal(ev)
	}
	if s := e.dev.starts[0]; s["action"] != "create_project" || s["project_name"] != "Mi tienda" || stored(t) == nil {
		t.Fatal(s)
	}
	for _, args := range [][]string{{"projects"}, {"projects", "create"}, {"projects", "create", "a", "b"}, {"projects", "list"}} {
		if code := e.exec(context.Background(), args...); code != ExitUsage {
			t.Errorf("%v: %d", args, code)
		}
	}
	t.Setenv("CI", "true")
	if code := e.exec(context.Background(), "projects", "create", "x", "--json"); code != ExitAuth || e.events()[0]["code"] != "person_required" {
		t.Fatal(code, e.out.String())
	}
}

func TestLoginWithoutAPerson(t *testing.T) {
	e := setupDevice(t)
	// CI without a key fails at once, as always; with a key nothing changes
	t.Setenv("CI", "true")
	if code := e.exec(context.Background(), "login", "--domain", "hola.test", "--json"); code != ExitAuth || decode(t, e.out.String())["code"] != "missing_credentials" {
		t.Fatal(code, e.out.String())
	}
	t.Setenv("CI", "")
	t.Setenv("HOLA_API_KEY", e.fake.Key.APIKey)
	t.Setenv("HOLA_API_SECRET", e.fake.Key.APISecret)
	if code := e.exec(context.Background(), "login", "--domain", "hola.test"); code != 0 || len(e.dev.calls) != 0 {
		t.Fatal(code, e.err.String(), e.dev.calls)
	}
	if code := e.exec(context.Background(), "login", "--domain", "hola.test", "--browser", "--api-key", "x"); code != ExitUsage {
		t.Fatal(code)
	}
	if code := e.exec(context.Background(), "login", "--domain", "hola.test", "--browser"); code != 0 || len(e.dev.starts) != 1 || !strings.Contains(e.err.String(), "win over") {
		t.Fatal(code, e.err.String())
	}
}

func TestLoginOldPlatform(t *testing.T) {
	e := setupDevice(t)
	e.fake.Auth = nil
	if code := e.exec(context.Background(), "login", "--domain", "hola.test", "--json"); code != ExitAuth || e.events()[0]["code"] != "device_login_unavailable" ||
		!strings.Contains(e.events()[0]["hint"].(string), "--api-key") {
		t.Fatal(code, e.out.String())
	}
	// In a terminal it asks for the key
	e.tty = true
	e.stdin = e.fake.Key.APIKey + "\n" + e.fake.Key.APISecret + "\n"
	if code := e.exec(context.Background(), "login", "--domain", "hola.test"); code != 0 || stored(t) == nil || len(e.opened) != 0 {
		t.Fatal(code, e.err.String())
	}
	for _, status := range []int{404, 405, 302} {
		e.fake.Auth = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "http://evil.test/")
			w.WriteHeader(status)
		})
		if code := e.exec(context.Background(), "projects", "create", "x", "--domain", "hola.test", "--json"); code != ExitAuth || e.events()[0]["code"] != "device_login_unavailable" {
			t.Fatal(status, code, e.out.String())
		}
	}
}

func TestLoginRefusedOrExpired(t *testing.T) {
	for _, c := range []struct {
		status int
		code   string
	}{{403, "access_denied"}, {410, "expired_token"}, {410, "already_used"}} {
		e := setupDevice(t)
		e.dev.poll = func(n int, w http.ResponseWriter) { replyError(w, c.status, c.code) }
		if code := e.exec(context.Background(), "login", "--domain", "hola.test", "--json"); code != ExitAuth {
			t.Fatal(c.code, code)
		}
		ev := e.events()
		if last := ev[len(ev)-1]; last["event"] != "error" || last["code"] != c.code || stored(t) != nil {
			t.Fatal(e.out.String())
		}
	}
	// The platform never says it: the CLI gives up by itself
	e := setupDevice(t)
	e.dev.start = func(w http.ResponseWriter) bool {
		reply(w, 200, map[string]any{"device_code": testDeviceCode, "user_code": "BCDF-GHJK", "expires_in": 1, "interval": 1})
		return true
	}
	e.dev.poll = func(n int, w http.ResponseWriter) { reply(w, 200, map[string]any{"status": "pending"}) }
	if code := e.exec(context.Background(), "login", "--domain", "hola.test"); code != ExitAuth || !strings.Contains(e.err.String(), "in time") {
		t.Fatal(code, e.err.String())
	}
	// Limits of the platform are told as such
	e.dev.start = func(w http.ResponseWriter) bool { replyError(w, 429, "rate_limited"); return true }
	if code := e.exec(context.Background(), "login", "--domain", "hola.test", "--json"); code != ExitError || e.events()[0]["code"] != "rate_limited" {
		t.Fatal(code, e.out.String())
	}
}

func TestLoginSurvivesErrorsAndCuts(t *testing.T) {
	e := setupDevice(t)
	e.dev.poll = func(n int, w http.ResponseWriter) {
		switch n {
		case 1:
			replyError(w, 429, "slow_down")
		case 2:
			replyError(w, 503, "unavailable")
		case 3, 4:
			hangUp(w)
		default:
			e.approve(w)
		}
	}
	lost := false
	e.dev.key = func(w http.ResponseWriter) {
		if !lost { // the answer with the key gets lost
			lost = true
			hangUp(w)
			return
		}
		e.giveKey(w)
	}
	if code := e.exec(context.Background(), "login", "--domain", "hola.test", "--json"); code != 0 || stored(t) == nil {
		t.Fatal(code, e.out.String())
	}
	notices := 0
	for _, ev := range e.events() {
		if ev["event"] == "notice" {
			notices++
		}
	}
	if notices != 4 { // it does not answer, it answers again; twice
		t.Fatal(e.out.String())
	}
}

func hangUp(w http.ResponseWriter) {
	if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
		c.Close()
	}
}

func TestLoginInterrupted(t *testing.T) {
	e := setupDevice(t)
	ctx, cancel := context.WithCancel(context.Background())
	e.dev.poll = func(n int, w http.ResponseWriter) {
		if n == 2 {
			cancel()
			time.Sleep(20 * time.Millisecond)
		}
		reply(w, 200, map[string]any{"status": "pending"})
	}
	if code := e.exec(ctx, "login", "--domain", "hola.test", "--json"); code != ExitCanceled {
		t.Fatal(code, e.out.String())
	}
	if ev := e.events(); ev[len(ev)-1]["code"] != "interrupted" || e.dev.called("/auth/device/cancel") != 1 || stored(t) != nil {
		t.Fatal(e.out.String(), e.dev.calls)
	}
}

func TestLoginThatCanNotStoreTheKeyDeletesIt(t *testing.T) {
	e := setupDevice(t)
	dir := t.TempDir()
	t.Setenv("HOLA_CONFIG_DIR", filepath.Join(dir, "conf"))
	e.dev.key = func(w http.ResponseWriter) {
		_ = os.WriteFile(filepath.Join(dir, "conf"), nil, 0o600) // a file where the directory goes
		e.giveKey(w)
	}
	if code := e.exec(context.Background(), "login", "--domain", "hola.test"); code != ExitError {
		t.Fatal(code)
	}
	if !strings.Contains(e.err.String(), "so it was deleted") || e.dev.called("/auth/device/cancel") != 1 || e.dev.called("/auth/device/ack") != 0 {
		t.Fatal(e.err.String(), e.dev.calls)
	}
}

// The browser and the person are only sent to the auth host.
func TestVerificationURLIsOfThePlatform(t *testing.T) {
	e := setupDevice(t)
	for _, bad := range []string{"https://evil.test/device", "file:///etc/passwd", "http://auth.hola.test@evil.test/", "http://auth.hola.test/\x1b[2J", "-x"} {
		t.Setenv("HOLA_CONFIG_DIR", t.TempDir())
		e.dev.start = func(w http.ResponseWriter) bool {
			reply(w, 200, map[string]any{"device_code": testDeviceCode, "user_code": "BCDF-GHJK", "expires_in": 600, "interval": 5, "verification_url": bad, "verification_url_complete": bad})
			return true
		}
		e.opened, e.dev.n = nil, 0
		if code := e.exec(context.Background(), "login", "--domain", "hola.test"); code != 0 || len(e.opened) != 1 || e.opened[0] != "http://auth.hola.test/device#code=BCDF-GHJK" {
			t.Errorf("%q: %d %v", bad, code, e.opened)
		}
	}
}

func TestBrowserCommand(t *testing.T) {
	has := func(names ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			for _, x := range names {
				if x == n {
					return "/bin/" + n, nil
				}
			}
			return "", errors.New("not found")
		}
	}
	for _, c := range []struct {
		goos string
		env  map[string]string
		look func(string) (string, error)
		want string
	}{
		{"linux", map[string]string{"DISPLAY": ":0"}, has("xdg-open"), "/bin/xdg-open u"},
		{"linux", map[string]string{"WAYLAND_DISPLAY": "w"}, has("wslview"), "/bin/wslview u"},
		{"linux", map[string]string{"DISPLAY": ":0"}, has(), ""},
		{"linux", nil, has("xdg-open"), ""},
		{"linux", map[string]string{"DISPLAY": ":0", "SSH_CONNECTION": "x"}, has("xdg-open"), ""},
		{"darwin", nil, has(), "open u"},
		{"darwin", map[string]string{"SSH_TTY": "x"}, has(), ""},
		{"windows", nil, has(), "rundll32 url.dll,FileProtocolHandler u"},
	} {
		got := strings.Join(browserCommand(c.goos, func(k string) string { return c.env[k] }, c.look, "u"), " ")
		if got != c.want {
			t.Errorf("%s %v: %q, want %q", c.goos, c.env, got, c.want)
		}
	}
}
