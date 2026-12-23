package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/holacloud/hola/internal/credentials"
)

// A project with another app: plan says it, and deploy needs the name of the
// replaced app, not just --yes.
func TestDeployOverAnotherApp(t *testing.T) {
	e := setup(t)
	if _, s, code := e.run("deploy", "--yes"); code != 0 {
		t.Fatal(s)
	}
	if e.fake.App != "secuenciador" {
		t.Fatalf("recorded app %q", e.fake.App)
	}
	out, _, _ := e.run("plan", "--json")
	if app := decode(t, out)["app"].(map[string]any); app["mismatch"] != false || app["deployed"] != "secuenciador" {
		t.Fatalf("same app: %v", app)
	}

	m := filepath.Join(e.dir, "hola.yaml")
	writeManifest(t, e.dir, strings.Replace(readFile(t, m), "project: secuenciador", "project: hello-world", 1))
	out, _, _ = e.run("plan", "--json")
	res := decode(t, out)
	if app := res["app"].(map[string]any); app["mismatch"] != true || app["manifest"] != "hello-world" || !strings.Contains(res["warnings"].([]any)[0].(string), "another app") {
		t.Fatalf("mismatch: %s", out)
	}
	out, _, _ = e.run("plan")
	if lines := strings.Split(out, "\n"); !strings.Contains(lines[2], `!! this project has another app: "secuenciador"`) {
		t.Fatalf("plan text: %s", out)
	}
	for _, args := range [][]string{{"deploy", "--yes"}, {"deploy", "--yes", "--json"}, {"deploy", "--yes", "--replace-app", "wrong"}, {"deploy", "--yes", "--skip-routers"}} {
		out, stderr, code := e.run(args...)
		if code != ExitConfirm || !strings.Contains(out+stderr, "--replace-app") {
			t.Fatalf("%v: exit %d\n%s%s", args, code, out, stderr)
		}
	}
	if e.fake.App != "secuenciador" {
		t.Fatal("the refused deploy changed the app")
	}
	if _, s, code := e.run("deploy", "--yes", "--replace-app", "secuenciador"); code != 0 || e.fake.App != "hello-world" {
		t.Fatalf("exit %d app %q %s", code, e.fake.App, s)
	}
	if _, s, code := e.run("deploy", "--yes"); code != 0 {
		t.Fatal(s)
	}
}

func TestReplaceAppOnTheTerminal(t *testing.T) {
	e := setup(t)
	e.fake.App = "blog"
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	os.Chdir(e.dir)
	for answer, want := range map[string]int{"y\n": ExitError, "blog\n": ExitOK} {
		var out, errOut bytes.Buffer
		a := &App{Stdin: strings.NewReader(answer), Stdout: &out, Stderr: &errOut, TTY: true}
		e.fake.App = "blog"
		if code := a.Run(context.Background(), []string{"deploy"}); code != want {
			t.Errorf("%q: exit %d %s", answer, code, errOut.String())
		}
	}
}

// Glue without the endpoint, or a project deployed before it existed.
func TestAppNotRecorded(t *testing.T) {
	e := setup(t)
	e.fake.NoAppAPI = true
	_, stderr, code := e.run("deploy", "--yes")
	if code != 0 || strings.Contains(stderr, "record") {
		t.Fatalf("exit %d %s", code, stderr)
	}
	for _, l := range e.fake.Lambdas {
		l.Name = "other-" + l.Name
	}
	if _, stderr, _ := e.run("plan"); !strings.Contains(stderr, "none of them is in this manifest") {
		t.Fatalf("no hint about unknown lambdas: %s", stderr)
	}
}

func TestValidateCompilesLambdas(t *testing.T) {
	e := setup(t)
	js := filepath.Join(e.dir, "api", "load.js")
	os.WriteFile(js, []byte("var DB = \"${db.main}\";\nlet a = ;\n"), 0o644)
	out, _, code := e.run("validate", "--json")
	if code != ExitUsage || !strings.Contains(out, "does not compile: api/load.js: Line 2:") {
		t.Fatalf("exit %d %s", code, out)
	}
	if out, _, code := e.run("deploy", "--json", "--yes"); code != ExitUsage || len(e.fake.Lambdas) != 0 {
		t.Fatalf("deploy: exit %d %s", code, out)
	}
	os.WriteFile(js, []byte("var DB = \"${db.main}\"; write(`${DB} ${env}`)"), 0o644)
	if out, _, code := e.run("validate", "--json"); code != 0 {
		t.Fatalf("valid code: %s", out)
	}
}

func TestSchedulesAreAVisibleWarning(t *testing.T) {
	e := setup(t)
	m := filepath.Join(e.dir, "hola.yaml")
	writeManifest(t, e.dir, readFile(t, m)+"\nschedules:\n  - { name: nightly, cron: \"0 3 * * *\", http: /api/x }\n")
	if out, stderr, code := e.run("validate"); code != 0 || !strings.Contains(out, "with 1 warning") || !strings.Contains(stderr, "not deployed") {
		t.Fatalf("validate: %d %s %s", code, out, stderr)
	}
	for _, cmd := range [][]string{{"plan", "--json"}, {"deploy", "--json", "--yes"}} {
		out, _, _ := e.run(cmd...)
		if w := decode(t, out)["warnings"].([]any); !strings.Contains(w[0].(string), "no cron") {
			t.Fatalf("%v: %v", cmd, w)
		}
	}
	os.WriteFile(filepath.Join(e.dir, "api", "load.js"), []byte("write(1)"), 0o644)
	if _, stderr, _ := e.run("deploy", "--yes"); !strings.Contains(stderr, "1 schedules of hola.yaml were NOT deployed") {
		t.Fatalf("deploy: %s", stderr)
	}
}

func TestHintNamesTheDomainWithAKey(t *testing.T) {
	setup(t)
	t.Setenv("HOLA_API_KEY", "")
	t.Setenv("HOLA_API_SECRET", "")
	f, _ := credentials.Load()
	f.Set("fulldump.net", credentials.Key{APIKey: "k", APISecret: "s", ProjectID: "project-x"})
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out, _, code := runIn(t, dir, "whoami", "--json")
	if hint, _ := decode(t, out)["hint"].(string); code != ExitAuth || !strings.Contains(hint, "there is a key stored for fulldump.net") || !strings.Contains(hint, "--domain fulldump.net") {
		t.Fatalf("exit %d %s", code, out)
	}
	if _, stderr, code := runIn(t, dir, "init"); code != 0 || !strings.Contains(stderr, "hola init --domain fulldump.net") {
		t.Fatalf("init: %d %s", code, stderr)
	}
}
