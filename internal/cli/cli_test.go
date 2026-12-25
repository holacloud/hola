package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/holacloud/hola/internal/credentials"
	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/fakeplatform"
	"github.com/holacloud/hola/internal/platform"
)

const projectID = "project-11111111-2222-3333-4444-555555555555"

type env struct {
	t    *testing.T
	fake *fakeplatform.Fake
	dir  string // project directory with hola.yaml
}

func setup(t *testing.T) *env {
	t.Helper()
	f := fakeplatform.New(projectID)
	t.Cleanup(f.Close)
	old := deploy.NewClient
	deploy.NewClient = f.NewClient
	t.Cleanup(func() { deploy.NewClient = old })
	t.Setenv("HOLA_CONFIG_DIR", t.TempDir())
	t.Setenv("HOLA_API_KEY", f.Key.APIKey)
	t.Setenv("HOLA_API_SECRET", f.Key.APISecret)
	t.Setenv("HOLA_DOMAIN", "")
	t.Setenv("HOLA_ENV", "")
	dir := t.TempDir()
	copyDir(t, examplesDir(t, "secuenciador"), dir)
	writeManifest(t, dir, strings.Replace(readFile(t, filepath.Join(dir, "hola.yaml")), "project-00000000-0000-0000-0000-000000000000, domain: fulldump.net", projectID, 1))
	return &env{t: t, fake: f, dir: dir}
}

func examplesDir(t *testing.T, name string) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "examples", name)
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeManifest(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "hola.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// run executes hola in the project dir.
func (e *env) run(args ...string) (string, string, int) {
	e.t.Helper()
	return runIn(e.t, e.dir, args...)
}

func runIn(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)
	var out, errOut bytes.Buffer
	a := &App{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut}
	code := a.Run(context.Background(), args)
	return out.String(), errOut.String(), code
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	return v
}

func TestDeploySecuenciadorIsIdempotent(t *testing.T) {
	e := setup(t)
	out, stderr, code := e.run("deploy", "--json")
	if code != 0 {
		t.Fatalf("deploy: exit %d\n%s\n%s", code, out, stderr)
	}
	res := decode(t, out)
	if res["ok"] != true || len(res["applied"].([]any)) == 0 {
		t.Fatalf("unexpected deploy output: %s", out)
	}

	f := e.fake
	if len(f.Databases) != 1 || f.Databases[0].Name != "main" {
		t.Fatalf("databases: %+v", f.Databases)
	}
	db := f.Databases[0]
	col := db.Collections["patterns"]
	if col == nil || col.Indexes["by-id"].Field != "id" || col.Indexes["by-id"].Type != "map" {
		t.Fatalf("collection/index not created: %+v", db.Collections)
	}
	if len(f.Buckets) != 1 || f.Buckets[0].Name != "site" || len(f.Buckets[0].Files) != 1 || f.Buckets[0].Files[0].Name != "index.html" {
		t.Fatalf("bucket: %+v", f.Buckets)
	}
	if !strings.HasPrefix(f.Buckets[0].Files[0].Mime, "text/html") {
		t.Fatalf("content type: %s", f.Buckets[0].Files[0].Mime)
	}
	if len(f.Lambdas) != 2 {
		t.Fatalf("lambdas: %+v", f.Lambdas)
	}
	for _, l := range f.Lambdas {
		if !strings.Contains(l.Code, `var DB = "`+db.ID+`";`) || strings.Contains(l.Code, "${db.") {
			t.Fatalf("lambda %s not templated:\n%.200s", l.Name, l.Code)
		}
	}
	routers := string(mustJSON(f.Routers))
	for _, want := range []string{`"type":"static"`, `"bucket":"` + f.Buckets[0].ID + `"`, `"paths":["/"]`, `"paths":["/api/patterns"]`, `"type":"lambda"`, `app-1.hola.test`} {
		if !strings.Contains(routers, want) {
			t.Fatalf("routers miss %s: %s", want, routers)
		}
	}

	// second deploy: nothing to do, not a single mutating call
	f.ResetCalls()
	out, stderr, code = e.run("deploy", "--json")
	if code != 0 {
		t.Fatalf("second deploy: exit %d\n%s%s", code, out, stderr)
	}
	if calls := f.MutatingCalls(); len(calls) != 0 {
		t.Fatalf("second deploy changed things: %v", calls)
	}
	if res := decode(t, out); len(res["applied"].([]any)) != 0 {
		t.Fatalf("second deploy applied: %s", out)
	}
	if _, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("plan --exit-code after deploy: %d", code)
	}
	out, _, _ = e.run("deploy")
	if !strings.Contains(out, "No changes") {
		t.Fatalf("text output: %s", out)
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func TestDeployUpdatesOnlyWhatChanged(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprintf("replace-on-put=%v", replace), func(t *testing.T) {
			e := setup(t)
			e.fake.ReplaceOnPut = replace
			testDeployUpdatesOnlyWhatChanged(t, e, replace)
		})
	}
}

func testDeployUpdatesOnlyWhatChanged(t *testing.T, e *env, replace bool) {
	if _, s, code := e.run("deploy"); code != 0 {
		t.Fatal(s)
	}
	os.WriteFile(filepath.Join(e.dir, "public", "index.html"), []byte("<h1>v2</h1>"), 0o644)
	os.WriteFile(filepath.Join(e.dir, "public", "app.css"), []byte("body{}"), 0o644)
	code := readFile(t, filepath.Join(e.dir, "api", "load.js"))
	os.WriteFile(filepath.Join(e.dir, "api", "load.js"), []byte(code+"\n// v2\n"), 0o644)

	out, _, exit := e.run("plan", "--json", "--exit-code")
	if exit != ExitPlanChanges {
		t.Fatalf("plan --exit-code = %d", exit)
	}
	p := decode(t, out)
	got := map[string]string{}
	for _, c := range p["changes"].([]any) {
		c := c.(map[string]any)
		got[c["resource"].(string)+" "+c["name"].(string)] = c["action"].(string)
	}
	want := map[string]string{
		"file index.html": "update", "file app.css": "create", "lambda secuenciador-load": "update",
		"lambda secuenciador-save": "noop", "database main": "noop", "routers routers": "noop",
		"index main/patterns/by-id": "noop",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q want %q (%v)", k, got[k], v, got)
		}
	}
	e.fake.ResetCalls()
	if _, s, code := e.run("deploy"); code != 0 {
		t.Fatal(s)
	}
	calls := strings.Join(e.fake.MutatingCalls(), "\n")
	deletes := 1 // the old copy, on a files service that adds on PUT
	if replace {
		deletes = 0
	}
	if strings.Count(calls, "PATCH lambda") != 1 || strings.Count(calls, "PUT files") != 2 || strings.Count(calls, "DELETE files") != deletes {
		t.Fatalf("calls:\n%s", calls)
	}
	files := e.fake.Buckets[0].Files
	if len(files) != 2 {
		t.Fatalf("files: %d", len(files))
	}
	for _, fl := range files {
		if fl.Name == "index.html" && string(fl.Data) != "<h1>v2</h1>" {
			t.Fatalf("index.html not updated")
		}
		if fl.Name == "app.css" && !strings.HasPrefix(fl.Mime, "text/css") {
			t.Fatalf("css mime %s", fl.Mime)
		}
	}
}

func TestPruneNeedsYesWithoutTerminal(t *testing.T) {
	e := setup(t)
	if _, s, code := e.run("deploy"); code != 0 {
		t.Fatal(s)
	}
	e.fake.Lambdas = append(e.fake.Lambdas, &fakeplatform.Lambda{ID: "old-1", Name: "old", Method: "GET", Path: "/old"})

	out, _, _ := e.run("plan", "--json")
	if !strings.Contains(out, `"action": "orphan"`) {
		t.Fatalf("orphan not reported: %s", out)
	}
	out, _, code := e.run("deploy", "--prune", "--json")
	if code != ExitConfirm || decode(t, out)["code"] != "confirmation_required" {
		t.Fatalf("deploy --prune without --yes: %d %s", code, out)
	}
	if len(e.fake.Lambdas) != 3 {
		t.Fatal("deleted without confirmation")
	}
	if _, s, code := e.run("deploy", "--prune", "--yes"); code != 0 {
		t.Fatal(s)
	}
	for _, l := range e.fake.Lambdas {
		if l.Name == "old" {
			t.Fatal("orphan lambda not deleted")
		}
	}
}

func TestRoutersUnavailable(t *testing.T) {
	e := setup(t)
	e.fake.ProjectsAPI = false
	out, _, code := e.run("plan", "--json")
	if code != ExitError || decode(t, out)["code"] != "routers_unavailable" {
		t.Fatalf("plan: %d %s", code, out)
	}
	if !strings.Contains(decode(t, out)["hint"].(string), "--skip-routers") {
		t.Fatalf("hint: %s", out)
	}
	if out, s, code := e.run("deploy", "--skip-routers"); code != 0 {
		t.Fatalf("deploy --skip-routers: %s %s", out, s)
	}
	if len(e.fake.Lambdas) != 2 {
		t.Fatal("lambdas not deployed")
	}
}

func TestDeployKeepsUnmanagedRouters(t *testing.T) {
	e := setup(t)
	proxy := `{"type":"proxy","hosts":[{"name":"custom.example.com","verified":true,"creation_timestamp":2}],"HeadersIn":{"X-A":"1"},"HeadersOut":null,"config":{"destination":"https://example.org"}}`
	e.fake.Routers = append(e.fake.Routers, json.RawMessage(proxy))
	if _, s, code := e.run("deploy"); code != 0 {
		t.Fatal(s)
	}
	if string(e.fake.Routers[0]) != proxy {
		t.Fatalf("proxy router changed: %s", e.fake.Routers[0])
	}
	all := string(mustJSON(e.fake.Routers))
	// static "/" can not take the proxy host; the lambda prefixes can
	if !strings.Contains(all, `"type":"static","hosts":[{"name":"app-1.hola.test"`) {
		t.Fatalf("static hosts: %s", all)
	}
	if !strings.Contains(all, `"type":"lambda","hosts":[{"name":"app-1.hola.test","verified":true,"creation_timestamp":1},{"name":"custom.example.com"`) {
		t.Fatalf("lambda hosts: %s", all)
	}
	e.fake.ResetCalls()
	e.run("deploy")
	if calls := e.fake.MutatingCalls(); len(calls) != 0 {
		t.Fatalf("not idempotent with proxy routers: %v", calls)
	}
}

func TestOpenPrintsFirstVerifiedHost(t *testing.T) {
	e := setup(t)
	out, s, code := e.run("open")
	if code != 0 || out != "https://app-1.hola.test/\n" {
		t.Fatalf("open: %d %q %s", code, out, s)
	}
}

func TestPullRoundTrip(t *testing.T) {
	e := setup(t)
	if _, s, code := e.run("deploy"); code != 0 {
		t.Fatal(s)
	}
	dir := t.TempDir()
	out, s, code := runIn(t, dir, "pull", "--json", "--env", "staging")
	if code != 0 {
		t.Fatalf("pull: %d %s %s", code, out, s)
	}
	res := decode(t, out)
	if res["manifest"].(map[string]any)["action"] != "create" {
		t.Fatalf("manifest: %s", out)
	}
	m := readFile(t, filepath.Join(dir, "hola.yaml"))
	for _, want := range []string{"staging:", "project_id: " + projectID, "bucket: site", "name: secuenciador-load", "path: /api/patterns/{id}", "file: api/secuenciador-load.js", "by-id", "patterns:"} {
		if !strings.Contains(m, want) {
			t.Fatalf("pulled manifest misses %q:\n%s", want, m)
		}
	}
	if got, want := readFile(t, filepath.Join(dir, "api", "secuenciador-save.js")), readFile(t, filepath.Join(e.dir, "api", "save.js")); got != want {
		t.Fatalf("lambda code not un-templated:\n%s", got)
	}
	if got, want := readFile(t, filepath.Join(dir, "public", "index.html")), readFile(t, filepath.Join(e.dir, "public", "index.html")); got != want {
		t.Fatal("static file differs")
	}
	// the pulled project deploys as a no-op
	if _, s, code := runIn(t, dir, "validate"); code != 0 {
		t.Fatalf("pulled manifest invalid: %s", s)
	}
	e.fake.ResetCalls()
	if _, s, code := runIn(t, dir, "deploy"); code != 0 {
		t.Fatal(s)
	}
	if calls := e.fake.MutatingCalls(); len(calls) != 0 {
		t.Fatalf("deploy of the pulled project changed things: %v", calls)
	}
	// pulling again changes nothing
	out, _, code = runIn(t, dir, "pull", "--json")
	if code != 0 || strings.Contains(out, `"create"`) || strings.Contains(out, `"update"`) {
		t.Fatalf("second pull: %d %s", code, out)
	}
	// local edits are kept unless --force
	os.WriteFile(filepath.Join(dir, "api", "secuenciador-save.js"), []byte("// mine"), 0o644)
	out, _, code = runIn(t, dir, "pull", "--json")
	if code == 0 || !strings.Contains(out, `"conflict"`) || readFile(t, filepath.Join(dir, "api", "secuenciador-save.js")) != "// mine" {
		t.Fatalf("pull overwrote a local file: %d %s", code, out)
	}
	if _, _, code = runIn(t, dir, "pull", "--force"); code != 0 || readFile(t, filepath.Join(dir, "api", "secuenciador-save.js")) == "// mine" {
		t.Fatal("pull --force did not overwrite")
	}
}

func TestPullMergesIntoExistingManifest(t *testing.T) {
	e := setup(t)
	if _, s, code := e.run("deploy"); code != 0 {
		t.Fatal(s)
	}
	e.fake.Lambdas = append(e.fake.Lambdas, &fakeplatform.Lambda{ID: "x", Name: "extra", Method: "GET", Path: "/api/extra", Code: "write('x')", Language: "javascript"})
	before := readFile(t, filepath.Join(e.dir, "hola.yaml"))
	out, s, code := e.run("pull", "--json")
	if code != 0 {
		t.Fatalf("pull: %s %s", out, s)
	}
	after := readFile(t, filepath.Join(e.dir, "hola.yaml"))
	if !strings.Contains(after, "# Secuenciador de ritmos") || !strings.Contains(after, "name: extra") || !strings.Contains(after, "file: api/extra.js") {
		t.Fatalf("merge lost comments or missed the lambda:\n%s", after)
	}
	if strings.Count(after, "secuenciador-save") != 1 || before == after {
		t.Fatalf("merge duplicated entries:\n%s", after)
	}
	if readFile(t, filepath.Join(e.dir, "api", "extra.js")) != "write('x')" {
		t.Fatal("extra lambda not exported")
	}
}

func TestErrorsAreJSON(t *testing.T) {
	e := setup(t)
	t.Setenv("HOLA_API_SECRET", "wrong")
	out, _, code := e.run("whoami", "--json")
	if code != ExitAuth {
		t.Fatalf("exit %d", code)
	}
	got := decode(t, out)
	if got["code"] != "unauthenticated" || got["message"] == "" || got["hint"] == "" {
		t.Fatalf("error JSON: %s", out)
	}
	_, stderr, code := e.run("plan")
	if code != ExitAuth || !strings.Contains(stderr, "error: ") || !strings.Contains(stderr, "hint: ") {
		t.Fatalf("text error: %d %s", code, stderr)
	}
	out, _, code = e.run("nope", "--json")
	if code != ExitUsage || decode(t, out)["code"] != "usage" {
		t.Fatalf("unknown command: %d %s", code, out)
	}
}

func TestKeyOfAnotherProjectIsRefused(t *testing.T) {
	e := setup(t)
	writeManifest(t, e.dir, strings.Replace(readFile(t, filepath.Join(e.dir, "hola.yaml")), projectID, "project-other", 1))
	out, _, code := e.run("deploy", "--json")
	if code != ExitAuth || decode(t, out)["code"] != "project_mismatch" {
		t.Fatalf("deploy with a key of another project: %d %s", code, out)
	}
	if len(e.fake.Lambdas) != 0 {
		t.Fatal("deployed anyway")
	}
}

func TestUnknownPlaceholder(t *testing.T) {
	e := setup(t)
	os.WriteFile(filepath.Join(e.dir, "api", "load.js"), []byte("var x = '${db.nope}'; var y = `${name}`;"), 0o644)
	out, _, code := e.run("validate", "--json")
	if code != ExitUsage || !strings.Contains(out, "database \\\"nope\\\" is not in the manifest") {
		t.Fatalf("validate: %d %s", code, out)
	}
	out, _, code = e.run("deploy", "--json")
	if code != ExitUsage || decode(t, out)["code"] != "invalid_manifest" {
		t.Fatalf("deploy: %d %s", code, out)
	}
}

func TestLoginStoresKeyAndWhoamiUsesIt(t *testing.T) {
	e := setup(t)
	key, secret := e.fake.Key.APIKey, e.fake.Key.APISecret
	t.Setenv("HOLA_API_KEY", "")
	t.Setenv("HOLA_API_SECRET", "")
	var out, errOut bytes.Buffer
	a := &App{Stdin: strings.NewReader(secret + "\n"), Stdout: &out, Stderr: &errOut}
	if code := a.Run(context.Background(), []string{"login", "--domain", "hola.test", "--api-key", key, "--api-secret-stdin", "--json"}); code != 0 {
		t.Fatalf("login: %s %s", out.String(), errOut.String())
	}
	p := decode(t, out.String())["path"].(string)
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file mode: %v %v", st.Mode(), err)
	}
	if !strings.Contains(readFile(t, p), projectID) {
		t.Fatal("project not stored")
	}
	// manifest without domain -> hola.cloud; use HOLA_DOMAIN to reach the stored domain
	t.Setenv("HOLA_DOMAIN", "hola.test")
	o, s, code := e.run("whoami", "--json")
	if code != 0 {
		t.Fatalf("whoami: %s %s", o, s)
	}
	w := decode(t, o)
	if w["project_id"] != projectID || w["kind"] != "apikey" || w["key_source"] != "file" || w["matches_env"] != true {
		t.Fatalf("whoami: %s", o)
	}
}

func TestLogs(t *testing.T) {
	e := setup(t)
	e.fake.AddLog(map[string]any{"source": "glue", "level": "info", "ts": "2026-12-19T10:00:00Z"}, "GET / 200")
	e.fake.AddLog(map[string]any{"source": "lambda", "level": "info", "ts": "2026-12-19T10:00:01Z", "resource_id": "abcdef123456"}, "pattern saved")
	e.fake.AddLog(map[string]any{"source": "lambda", "level": "error", "ts": "2026-12-19T10:00:02Z"}, "line 1\nline 2")
	out, s, code := e.run("logs", "--source", "lambda", "--json")
	if code != 0 {
		t.Fatalf("logs: %s %s", out, s)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	// the filter of instantlogs is line based: with --source only the first
	// line of a multi-line message matches
	if len(lines) != 2 || !strings.Contains(lines[0], `"message":"pattern saved"`) || !strings.Contains(lines[1], `"message":"line 1"`) {
		t.Fatalf("logs --json:\n%s", out)
	}
	out, _, _ = e.run("logs", "--tail", "1")
	if strings.TrimSpace(out) != "2026-12-19T10:00:02.000Z error lambda line 1\nline 2" {
		t.Fatalf("logs text: %q", out)
	}
	out, _, _ = e.run("logs")
	if !strings.Contains(out, "info  lambda [abcdef12] pattern saved") {
		t.Fatalf("logs text: %q", out)
	}
}

// The project logger is logger-<uuid>; against an instantlogs that predates
// it (only logger-project-<id>, unknown loggers are a 500) the CLI retries
// with the legacy id.
func TestLogsLoggerID(t *testing.T) {
	short := "logger-" + strings.TrimPrefix(projectID, "project-")
	legacy := "logger-project-" + projectID
	for _, c := range []struct {
		name     string
		old      bool
		requests string
	}{
		{"new instantlogs", false, short},
		{"old instantlogs", true, short + " " + legacy},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.fake.LegacyLoggerIDs = c.old
			e.fake.AddLog(map[string]any{"source": "lambda", "ts": "2026-12-19T10:00:00Z"}, "hello")
			out, s, code := e.run("logs")
			if code != 0 || !strings.HasSuffix(strings.TrimSpace(out), " hello") {
				t.Fatalf("logs: %d %q %s", code, out, s)
			}
			if got := strings.Join(e.fake.LoggerRequests, " "); got != c.requests {
				t.Fatalf("requested %q, want %q", got, c.requests)
			}
		})
	}
}

func TestLogsFollow(t *testing.T) {
	e := setup(t)
	e.fake.AddLog(map[string]any{"source": "lambda", "ts": "2026-12-19T10:00:00Z"}, "old")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := ioPipe()
	done := make(chan int)
	go func() {
		wd, _ := os.Getwd()
		os.Chdir(e.dir)
		defer os.Chdir(wd)
		a := &App{Stdin: strings.NewReader(""), Stdout: pw, Stderr: &bytes.Buffer{}}
		done <- a.Run(ctx, []string{"logs", "-f"})
		pw.Close()
	}()
	if got := pr.line(t); !strings.HasSuffix(got, " old") {
		t.Fatalf("history: %q", got)
	}
	e.fake.AddLog(map[string]any{"source": "lambda", "ts": "2026-12-19T10:00:01Z"}, "new")
	if got := pr.line(t); !strings.HasSuffix(got, " new") {
		t.Fatalf("followed: %q", got)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
}

func TestInitAndValidate(t *testing.T) {
	e := setup(t)
	dir := t.TempDir()
	out, s, code := runIn(t, dir, "init", "--project", "demo", "--env", "staging", "--json")
	if code != 0 {
		t.Fatalf("init: %s %s", out, s)
	}
	if decode(t, out)["project_id"] != e.fake.ProjectID {
		t.Fatalf("init did not take the project of the key: %s", out)
	}
	if _, _, code := runIn(t, dir, "validate"); code != 0 {
		t.Fatal("init manifest invalid")
	}
	if _, _, code := runIn(t, dir, "init"); code != ExitUsage {
		t.Fatal("init overwrote the manifest")
	}
	os.WriteFile(filepath.Join(dir, "hola.yaml"), []byte(readFile(t, filepath.Join(dir, "hola.yaml"))+"topics:\n  web: {}\n"), 0o644)
	out, _, code = runIn(t, dir, "validate", "--json")
	if code != 0 || !strings.Contains(out, `unknown key \"topics\"`) {
		t.Fatalf("unknown top level key must be a warning: %d %s", code, out)
	}
	// the default environment is the only one
	if out, _, code := runIn(t, dir, "plan", "--json"); code != 0 || decode(t, out)["env"] != "staging" {
		t.Fatalf("plan: %d %s", code, out)
	}
}

func TestPlatformErrorDuringApplyIsReported(t *testing.T) {
	e := setup(t)
	if _, s, code := e.run("deploy"); code != 0 {
		t.Fatal(s)
	}
	os.WriteFile(filepath.Join(e.dir, "api", "load.js"), []byte("// SYNTAX ERROR"), 0o644) // valid JS that the fake refuses
	out, _, code := e.run("deploy", "--json")
	if code != ExitError {
		t.Fatalf("exit %d", code)
	}
	res := decode(t, out)
	errObj := res["error"].(map[string]any)
	if res["ok"] != false || errObj["code"] != "bad_request" || !strings.Contains(errObj["message"].(string), "SyntaxError") {
		t.Fatalf("apply error: %s", out)
	}
	_ = platform.Error{}
}

// One repository, many projects: an environment without project_id deploys
// to the project of the API key, or to $HOLA_PROJECT_ID (checked against
// the key).
func TestEnvironmentWithoutProjectID(t *testing.T) {
	e := setup(t)
	writeManifest(t, e.dir, strings.Replace(readFile(t, filepath.Join(e.dir, "hola.yaml")), "{ project_id: "+projectID+" }", "{}", 1))
	if strings.Contains(readFile(t, filepath.Join(e.dir, "hola.yaml")), projectID) {
		t.Fatal("the manifest still has the project id")
	}
	if out, _, code := e.run("validate", "--json"); code != 0 {
		t.Fatalf("validate: %d %s", code, out)
	}
	t.Setenv("HOLA_PROJECT_ID", "project-other")
	out, _, code := e.run("plan", "--json")
	if code != ExitAuth || decode(t, out)["code"] != "project_mismatch" {
		t.Fatalf("plan with HOLA_PROJECT_ID of another project: %d %s", code, out)
	}
	t.Setenv("HOLA_PROJECT_ID", "")
	if o, _, code := e.run("whoami", "--json"); code != 0 || decode(t, o)["matches_env"] != true || decode(t, o)["env_project_id"] != projectID {
		t.Fatalf("whoami without project id: %d %s", code, o)
	}
	out, stderr, code := e.run("deploy", "--json")
	if code != 0 {
		t.Fatalf("deploy: %d %s %s", code, out, stderr)
	}
	if d := decode(t, out); d["project_id"] != projectID || len(e.fake.Lambdas) != 2 {
		t.Fatalf("deploy went to %v (%d lambdas)", d["project_id"], len(e.fake.Lambdas))
	}
	t.Setenv("HOLA_PROJECT_ID", projectID)
	out, _, code = e.run("plan", "--json", "--exit-code")
	if code != 0 || decode(t, out)["project_id"] != projectID {
		t.Fatalf("second plan: %d %s", code, out)
	}
	o, _, code := e.run("whoami", "--json")
	if code != 0 || decode(t, o)["matches_env"] != true {
		t.Fatalf("whoami: %d %s", code, o)
	}
	// pull into the same directory keeps the environment without project_id
	o, s, code := e.run("pull", "--json")
	if code != 0 || strings.Contains(readFile(t, filepath.Join(e.dir, "hola.yaml")), projectID) {
		t.Fatalf("pull: %d %s %s\n%s", code, o, s, readFile(t, filepath.Join(e.dir, "hola.yaml")))
	}
}

// HOLA_PROJECT_ID picks the stored key of that project (hola login of
// several projects).
func TestProjectIDPicksStoredKey(t *testing.T) {
	e := setup(t)
	writeManifest(t, e.dir, strings.Replace(readFile(t, filepath.Join(e.dir, "hola.yaml")), "{ project_id: "+projectID+" }", "{}", 1))
	key, secret := e.fake.Key.APIKey, e.fake.Key.APISecret
	t.Setenv("HOLA_API_KEY", "")
	t.Setenv("HOLA_API_SECRET", "")
	f, err := credentials.Load()
	if err != nil {
		t.Fatal(err)
	}
	f.Set(platform.DefaultDomain, credentials.Key{APIKey: key, APISecret: secret, ProjectID: projectID})
	// a later login of another project becomes the default
	f.Set(platform.DefaultDomain, credentials.Key{APIKey: "k2", APISecret: "s2", ProjectID: "project-two"})
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	if out, _, code := e.run("plan", "--json"); code == 0 {
		t.Fatalf("the default key (another project) should not work with the fake: %s", out)
	}
	t.Setenv("HOLA_PROJECT_ID", projectID)
	out, s, code := e.run("plan", "--json")
	if code != 0 || decode(t, out)["project_id"] != projectID {
		t.Fatalf("plan with HOLA_PROJECT_ID: %d %s %s", code, out, s)
	}
}
