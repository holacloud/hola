package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/holacloud/hola/internal/devcloud"
	"github.com/holacloud/hola/internal/platform"
)

// devState writes the files of a running hola dev whose Glue is the fake
// platform (the fake answers every host, so <service>.localhost works).
func (e *env) devState() *devcloud.State {
	e.t.Helper()
	l := devcloud.LayoutFor(e.dir)
	if err := l.Ensure(); err != nil {
		e.t.Fatal(err)
	}
	port := e.fake.Server.Listener.Addr().(*net.TCPAddr).Port
	st := &devcloud.State{Version: 1, PID: os.Getpid(), Ports: devcloud.Ports{Base: port, Glue: port}, Project: "secuenciador",
		ProjectID: projectID, Host: "secuenciador.localhost", URL: "http://secuenciador.localhost:" + strconv.Itoa(port) + "/"}
	if err := l.SaveState(st); err != nil {
		e.t.Fatal(err)
	}
	key := e.fake.Key
	if err := l.SaveSecrets(&devcloud.Secrets{Version: 1, ProjectID: projectID, APIKey: &key}); err != nil {
		e.t.Fatal(err)
	}
	// the dev key comes from .hola/dev, never from the environment
	e.t.Setenv("HOLA_API_KEY", "wrong")
	e.t.Setenv("HOLA_API_SECRET", "wrong")
	return st
}

func TestEnvDevTargetsTheRunningLocalCloud(t *testing.T) {
	e := setup(t)
	// a manifest straight from `hola init`: no project id yet
	m := readFile(t, filepath.Join(e.dir, "hola.yaml"))
	writeManifest(t, e.dir, strings.Replace(m, projectID, `""`, 1))

	out, stderr, code := e.run("plan", "--env", "dev", "--json")
	if code != ExitNetwork || decode(t, out)["code"] != "dev_not_running" {
		t.Fatalf("not running: exit %d %s %s", code, out, stderr)
	}
	// the declared environment without project id is the project of the key
	if out, _, code := e.run("plan", "--json"); code != 0 || decode(t, out)["project_id"] != projectID {
		t.Fatalf("the declared environment without project id: exit %d %s", code, out)
	}

	e.devState()
	out, stderr, code = e.run("deploy", "--env", "dev", "--json")
	if code != 0 {
		t.Fatalf("deploy --env dev: exit %d\n%s\n%s", code, out, stderr)
	}
	res := decode(t, out)
	if res["env"] != "dev" || res["project_id"] != projectID || res["endpoint"].(map[string]any)["domain"] != "localhost" {
		t.Fatalf("deploy: %s", out)
	}
	if len(e.fake.Databases) != 1 || len(e.fake.Lambdas) != 2 {
		t.Fatalf("not deployed: %+v", e.fake.Lambdas)
	}
	// HOLA_ENV=dev works too; plan has no changes after deploy
	t.Setenv("HOLA_ENV", "dev")
	if out, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("plan after deploy: %d %s", code, out)
	}
	t.Setenv("HOLA_ENV", "")
	// open prefers the *.localhost host
	e.fake.Routers = []json.RawMessage{json.RawMessage(`{"type":"lambda","hosts":[{"name":"x.holacloud.app","verified":true},{"name":"secuenciador.localhost","verified":true}],"config":{}}`)}
	out, _, code = e.run("open", "--env", "dev", "--json")
	if code != 0 || !strings.HasPrefix(decode(t, out)["url"].(string), "http://secuenciador.localhost") {
		t.Fatalf("open: %d %s", code, out)
	}
}

func TestDeclaredDevEnvironmentWins(t *testing.T) {
	e := setup(t)
	m := readFile(t, filepath.Join(e.dir, "hola.yaml"))
	writeManifest(t, e.dir, strings.Replace(m, "  staging:", "  dev:", 1))
	// no local cloud running, but dev is a normal environment here
	out, stderr, code := e.run("plan", "--env", "dev", "--json")
	if code != 0 {
		t.Fatalf("declared dev: exit %d %s %s", code, out, stderr)
	}
	if decode(t, out)["endpoint"].(map[string]any)["domain"] == "localhost" {
		t.Fatalf("declared dev went to the local cloud: %s", out)
	}
}

func TestDevOnce(t *testing.T) {
	e := setup(t)
	old := devcloud.RouterReload
	devcloud.RouterReload = 0
	t.Cleanup(func() { devcloud.RouterReload = old })
	out, _, code := e.run("dev", "--once", "--json")
	ev := decode(t, strings.TrimSpace(out))
	if code != ExitNetwork || ev["event"] != "error" || ev["error"].(map[string]any)["code"] != "dev_not_running" {
		t.Fatalf("once without a local cloud: %d %s", code, out)
	}
	st := e.devState()
	out, stderr, code := e.run("dev", "--once", "--json")
	if code != 0 {
		t.Fatalf("once: %d %s %s", code, out, stderr)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 events, got:\n%s", out)
	}
	dep, url := decode(t, lines[0]), decode(t, lines[1])
	if dep["event"] != "deployed" || len(dep["applied"].([]any)) == 0 || url["event"] != "url" || url["url"] != st.URL {
		t.Fatalf("events:\n%s", out)
	}
	if out, _, _ := e.run("dev", "--once"); !strings.Contains(out, "deployed: no changes") || !strings.Contains(out, st.URL) {
		t.Fatalf("text once: %s", out)
	}
	if _, stderr, code := e.run("dev", "--env", "staging"); code != ExitUsage {
		t.Fatalf("--env staging: %d %s", code, stderr)
	}
}

// fakeCloud is a local cloud whose Glue is the fake platform.
type fakeCloud struct {
	e       *env
	exited  chan devcloud.Exit
	stopped chan struct{}
	st      *devcloud.State
}

func (c *fakeCloud) Start(ctx context.Context) (*devcloud.State, error) {
	c.st = c.e.devState()
	return c.st, nil
}
func (c *fakeCloud) Stop() {
	devcloud.LayoutFor(c.e.dir).RemoveState()
	close(c.stopped)
}
func (c *fakeCloud) Exited() <-chan devcloud.Exit { return c.exited }
func (c *fakeCloud) APIKey() platform.Credentials { return c.e.fake.Key }

func useFakeCloud(t *testing.T, e *env) *fakeCloud {
	fc := &fakeCloud{e: e, exited: make(chan devcloud.Exit, 1), stopped: make(chan struct{})}
	old, oldPoll, oldDebounce, oldReload := newDevCloud, devPollInterval, devDebounce, devcloud.RouterReload
	newDevCloud = func(o devcloud.Options) (devCloud, error) { return fc, nil }
	devPollInterval, devDebounce, devcloud.RouterReload = 10*time.Millisecond, 50*time.Millisecond, 0
	t.Cleanup(func() {
		newDevCloud, devPollInterval, devDebounce, devcloud.RouterReload = old, oldPoll, oldDebounce, oldReload
	})
	return fc
}

// startDev runs `hola dev --json` in e.dir and returns its events.
func startDev(t *testing.T, e *env, ctx context.Context) (<-chan map[string]any, <-chan int) {
	return startDevIn(t, e.dir, ctx)
}

func startDevIn(t *testing.T, dir string, ctx context.Context, extra ...string) (<-chan map[string]any, <-chan int) {
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(wd) })
	r, w := io.Pipe()
	a := &App{Stdin: strings.NewReader(""), Stdout: w, Stderr: io.Discard}
	events := make(chan map[string]any, 100)
	done := make(chan int, 1)
	go func() {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var ev map[string]any
			if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
				t.Errorf("not one JSON per line: %q", sc.Text())
				continue
			}
			events <- ev
		}
		close(events)
	}()
	go func() {
		done <- a.Run(ctx, append([]string{"dev", "--json"}, extra...))
		w.Close()
	}()
	return events, done
}

func waitEvent(t *testing.T, events <-chan map[string]any, name string) map[string]any {
	t.Helper()
	return waitEventFor(t, events, name, 10*time.Second)
}

func waitEventFor(t *testing.T, events <-chan map[string]any, name string, d time.Duration) map[string]any {
	t.Helper()
	timeout := time.After(d)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("no %s event: output closed", name)
			}
			if ev["event"] == name {
				return ev
			}
			if ev["event"] == "error" && name != "error" {
				t.Fatalf("error event while waiting for %s: %v", name, ev)
			}
		case <-timeout:
			t.Fatalf("timeout waiting for %s", name)
		}
	}
}

func TestDevWatchesAndRedeploys(t *testing.T) {
	e := setup(t)
	fc := useFakeCloud(t, e)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, done := startDev(t, e, ctx)

	waitEvent(t, events, "starting")
	waitEvent(t, events, "started")
	dep := waitEvent(t, events, "deployed")
	if len(dep["applied"].([]any)) == 0 || dep["trigger"] != nil {
		t.Fatalf("first deploy: %v", dep)
	}
	if url := waitEvent(t, events, "url"); url["url"] != fc.st.URL {
		t.Fatalf("url: %v", url)
	}
	w := waitEvent(t, events, "watching")
	if !strings.Contains(strings.Join(toStrings(w["paths"]), ","), "api/save.js") {
		t.Fatalf("watching: %v", w)
	}

	// edit a lambda: one debounced redeploy of that lambda
	save := filepath.Join(e.dir, "api", "save.js")
	if err := os.WriteFile(save, []byte(readFile(t, save)+"\n// v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ch := waitEvent(t, events, "changed")
	if strings.Join(toStrings(ch["paths"]), ",") != "api/save.js" {
		t.Fatalf("changed: %v", ch)
	}
	dep = waitEvent(t, events, "deployed")
	applied := dep["applied"].([]any)
	if len(applied) != 1 || applied[0].(map[string]any)["name"] != "secuenciador-save" {
		t.Fatalf("redeploy: %v", dep)
	}
	if !strings.Contains(e.fake.Lambdas[0].Code+e.fake.Lambdas[1].Code, "// v2") {
		t.Fatal("new code not deployed")
	}

	// a broken manifest is an error event; hola dev keeps running
	mpath := filepath.Join(e.dir, "hola.yaml")
	good := readFile(t, mpath)
	writeManifest(t, e.dir, good+"\nlambdas: [ { name: x, methd: GET } ]\n")
	er := waitEvent(t, events, "error")
	if er["phase"] != "deploy" || er["error"].(map[string]any)["code"] != "invalid_manifest" {
		t.Fatalf("error event: %v", er)
	}
	// a new lambda in the manifest: its file is watched after the deploy
	_ = os.WriteFile(filepath.Join(e.dir, "api", "hello.js"), []byte("write('hi')"), 0o644)
	writeManifest(t, e.dir, strings.Replace(good, "lambdas:\n", "lambdas:\n  - { name: hello, method: GET, path: /api/hello, file: api/hello.js }\n", 1))
	dep = waitEvent(t, events, "deployed")
	if !strings.Contains(toJSON(dep["applied"]), `"hello"`) {
		t.Fatalf("new lambda: %v", dep)
	}
	time.Sleep(100 * time.Millisecond) // the watcher adopts the new file after the deploy
	_ = os.WriteFile(filepath.Join(e.dir, "api", "hello.js"), []byte("write('hello')"), 0o644)
	if ch := waitEvent(t, events, "changed"); strings.Join(toStrings(ch["paths"]), ",") != "api/hello.js" {
		t.Fatalf("new file not watched: %v", ch)
	}
	waitEvent(t, events, "deployed")

	// Ctrl+C: the services stop and the state file goes
	cancel()
	waitEvent(t, events, "stopped")
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	<-fc.stopped
	if _, err := os.Stat(devcloud.LayoutFor(e.dir).StateFile()); !os.IsNotExist(err) {
		t.Fatal("state file left behind")
	}
}

func TestDevStopsWhenAServiceDies(t *testing.T) {
	e := setup(t)
	fc := useFakeCloud(t, e)
	events, done := startDev(t, e, context.Background())
	waitEvent(t, events, "watching")
	fc.exited <- devcloud.Exit{Name: "lambdas", Log: "/x/lambdas.log", LogTail: "panic: boom"}
	er := waitEvent(t, events, "error")
	pe := er["error"].(map[string]any)
	if er["phase"] != "service" || pe["code"] != "service_exited" || !strings.Contains(pe["message"].(string), "panic: boom") {
		t.Fatalf("error: %v", er)
	}
	waitEvent(t, events, "stopped")
	if code := <-done; code != ExitError {
		t.Fatalf("exit %d", code)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// hola dev does not run containers: they are listed as skipped and the rest
// of the manifest is deployed.
func TestDevSkipsContainers(t *testing.T) {
	e := setup(t)
	m := readFile(t, filepath.Join(e.dir, "hola.yaml"))
	writeManifest(t, e.dir, m+"\ncontainers:\n  - { name: api, image: nginx:1.27, path: /svc }\n")
	e.devState()
	out, stderr, code := e.run("deploy", "--env", "dev", "--json")
	if code != 0 {
		t.Fatalf("deploy --env dev with containers: exit %d\n%s\n%s", code, out, stderr)
	}
	res := decode(t, out)
	plan := res["plan"].(map[string]any)
	found := false
	for _, ch := range plan["changes"].([]any) {
		c := ch.(map[string]any)
		if c["resource"] == "container" {
			found = c["action"] == "skip" && c["name"] == "api"
		}
	}
	if !found || len(e.fake.Lambdas) != 2 || !strings.Contains(out, "hola dev does not run containers") {
		t.Fatalf("containers not skipped: %s", out)
	}
	for _, r := range e.fake.Routers {
		if strings.Contains(string(r), `"type":"container"`) {
			t.Fatalf("container router created in dev: %s", r)
		}
	}
	if out, _, code := e.run("plan", "--env", "dev", "--json", "--exit-code"); code != 0 {
		t.Fatalf("second plan: %d %s", code, out)
	}
}
