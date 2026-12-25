package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, yaml string, files map[string]string) *Manifest {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(data), 0o644)
	}
	p := filepath.Join(dir, DefaultFile)
	os.WriteFile(p, []byte("project: x\nenvironments: { prod: { project_id: project-1 } }\n"+yaml), 0o644)
	m, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func wantErrs(t *testing.T, m *Manifest, wants ...string) {
	t.Helper()
	errs := m.Validate()
	if len(errs) != len(wants) {
		t.Fatalf("%d errors, want %d: %v", len(errs), len(wants), errs)
	}
	for i, w := range wants {
		if !strings.Contains(errs[i], w) {
			t.Fatalf("error %d: %q, want %q", i, errs[i], w)
		}
	}
}

func TestStaticHeadersValidation(t *testing.T) {
	files := map[string]string{"public/index.html": "x"}
	m := load(t, "static:\n  dir: public\n  headers:\n    X-Frame-Options: DENY\n    Cache-Control: no-cache\n", files)
	wantErrs(t, m)
	m = load(t, "static:\n  dir: public\n  headers:\n    Bad Name: x\n    Set-Cookie: a=b\n    X-A: \"\"\n    X-B: \"a\\r\\nX-C: d\"\n    X-Hola-Id: x\n    x-frame-options: DENY\n    X-Frame-Options: DENY\n", files)
	wantErrs(t, m, "static.headers.Bad Name", "static.headers.Set-Cookie", "static.headers.X-A", "static.headers.X-B", "static.headers.X-Hola-Id", "static.headers.x-frame-options: repeated")
}

func TestQueuesAndKVValidation(t *testing.T) {
	wantErrs(t, load(t, "queues: [jobs, mail.out]\nkv: [sessions]\n", nil))
	wantErrs(t, load(t, "queues: [a/b, jobs, jobs]\nkv: [\"\", "+strings.Repeat("x", 84)+"]\n", nil),
		`invalid queue name "a/b"`, `duplicated queue "jobs"`, `invalid collection name ""`, "at most 83")
}

func TestContainerEnvPlaceholders(t *testing.T) {
	base := "databases: { main: {} }\nconfig: { URL: \"https://x\" }\ncontainers:\n  - name: web\n    image: \"nginx:1\"\n    env:\n"
	m := load(t, base+"      DB: \"${db.main}\"\n      MIX: \"${env}-${config.URL}-${other}-$${db.main}\"\n", nil)
	wantErrs(t, m)
	env, pending, err := m.RenderContainerEnv(m.Containers[0], Values{Env: "prod", DBs: map[string]string{"main": "id-1"}, Config: m.Config})
	if err != nil || len(pending) != 0 || env["DB"] != "id-1" || env["MIX"] != "prod-https://x-${other}-${db.main}" || env["URL"] != "https://x" {
		t.Fatalf("env: %v %v %v", env, pending, err)
	}
	m = load(t, base+"      DB: \"${db.nope}\"\n", nil)
	errs := m.Validate()
	if len(errs) != 1 || !strings.Contains(errs[0], "containers[0].env.DB") || !strings.Contains(errs[0], "nope") {
		t.Fatalf("unknown name: %v", errs)
	}
}

func TestIncludeBundle(t *testing.T) {
	files := map[string]string{"lib/a.js": "var a = 1;", "lib/b.js": "var b = 2;\n", "api/x.js": "write(a + b);\n", "page.html": "x"}
	m := load(t, "lambdas:\n  - { name: x, method: GET, path: /x, file: api/x.js, include: [./lib/a.js, lib/b.js] }\n  - { name: y, method: GET, path: /y, file: api/x.js }\n", files)
	wantErrs(t, m)
	src, err := m.Source(m.Lambdas[0])
	want := "// hola:include lib/a.js\nvar a = 1;\n// hola:include lib/b.js\nvar b = 2;\n// hola:lambda\nwrite(a + b);\n"
	if err != nil || src != want {
		t.Fatalf("bundle: %v\n%s", err, src)
	}
	if plain, _ := m.Source(m.Lambdas[1]); plain != files["api/x.js"] {
		t.Fatalf("a lambda without include changed: %q", plain)
	}
	paths, contents, main, ok := SplitBundle(src)
	if !ok || strings.Join(paths, ",") != "lib/a.js,lib/b.js" || contents[0] != "var a = 1;\n" || main != files["api/x.js"] {
		t.Fatalf("split: %v %q %q %v", paths, contents, main, ok)
	}
	if _, _, _, ok := SplitBundle("write(1)"); ok {
		t.Fatal("plain code is not a bundle")
	}
	for msg, at := range map[string]string{"x: Line 4:3 boom": "lib/b.js:1:3", "declared at f.js:6:1": "api/x.js:1:1", "no position": ""} {
		if got := LocateError(m.Lambdas[0], src, msg); got != at {
			t.Fatalf("%s: %q, want %q", msg, got, at)
		}
	}
	m = load(t, "lambdas:\n  - { name: x, method: GET, path: /x, file: api/x.js, include: [api/x.js, lib/a.js, lib/a.js, lib/none.js, /etc/passwd] }\n  - { name: p, method: GET, path: /p, file: page.html, language: static-html, include: [lib/a.js] }\n", files)
	wantErrs(t, m, "api/x.js is repeated", "lib/a.js is repeated", "none.js", "must be a path relative", "only for language javascript")
}
