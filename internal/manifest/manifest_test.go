package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoutePrefix(t *testing.T) {
	for in, want := range map[string]string{
		"/api/patterns/{id}":      "/api/patterns/",
		"/api/patterns":           "/api/patterns",
		"/whoami":                 "/whoami",
		"/":                       "/",
		"/{page}":                 "/",
		"/a/{x}/b/{y}":            "/a/",
		"/files/*":                "/files/",
		"/api/":                   "/api/",
		"/v1/users/{id}/settings": "/v1/users/",
	} {
		if got := RoutePrefix(in); got != want {
			t.Errorf("RoutePrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderAndUnrender(t *testing.T) {
	code := "var DB = \"${db.main}\"; var B = '${bucket.site}'; var E = '${env}';\n" +
		"var tpl = `hello ${name} ${db}x`; var lit = '$${db.main}';"
	v := Values{Env: "staging", DBs: map[string]string{"main": "db-123"}, Buckets: map[string]string{"site": "bucket-9"}}
	out, pending, err := Render(code, v)
	if err == nil {
		t.Fatalf("${db} without name must fail, got %q", out)
	}
	code = strings.Replace(code, " ${db}x", "", 1)
	out, pending, err = Render(code, v)
	if err != nil || len(pending) != 0 {
		t.Fatal(err, pending)
	}
	want := "var DB = \"db-123\"; var B = 'bucket-9'; var E = 'staging';\nvar tpl = `hello ${name}`; var lit = '${db.main}';"
	if out != want {
		t.Fatalf("Render:\n%s\nwant\n%s", out, want)
	}
	// unknown names fail, pending ids are reported
	if _, _, err := Render("${db.other}", v); err == nil || !strings.Contains(err.Error(), `unknown db "other"`) {
		t.Fatalf("unknown db: %v", err)
	}
	if _, _, err := Render("${env.x}", v); err == nil {
		t.Fatal("${env.x} must fail")
	}
	out, pending, _ = Render("${db.new}", Values{DBs: map[string]string{"new": ""}})
	if len(pending) != 1 || out != "<pending:db.new>" {
		t.Fatalf("pending: %q %v", out, pending)
	}
	// Unrender gives back code that renders to the same thing
	back := Unrender(out0(t, code, v), v)
	again, _, err := Render(back, v)
	if err != nil || again != out0(t, code, v) {
		t.Fatalf("round trip:\n%s\n%s", back, again)
	}
	if !strings.Contains(back, `"${db.main}"`) || !strings.Contains(back, `'$${db.main}'`) {
		t.Fatalf("Unrender: %s", back)
	}
}

func out0(t *testing.T, code string, v Values) string {
	out, _, err := Render(code, v)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestParseUnknownKeys(t *testing.T) {
	m, err := Parse([]byte("project: x\nenvironments: {prod: {project_id: project-1}}\nqueues: {jobs: {}}\nworkflows: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Warnings) != 2 || !strings.Contains(m.Warnings[0], `"queues"`) {
		t.Fatalf("warnings: %v", m.Warnings)
	}
	_, err = Parse([]byte("project: x\nlambdas:\n  - {name: a, methd: GET}\n"))
	if err == nil || !strings.Contains(err.Error(), `line 3: unknown key "methd" in lambdas[0]`) {
		t.Fatalf("typo inside a section must fail: %v", err)
	}
	_, err = Parse([]byte("project: x\ndatabases:\n  main:\n    collections:\n      c: {indexs: []}\n"))
	if err == nil || !strings.Contains(err.Error(), `unknown key "indexs" in databases.main.collections.c`) {
		t.Fatalf("nested typo: %v", err)
	}
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestValidate(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "public/index.html", "hi")
	write(t, dir, "api/a.js", "var d = '${db.main}'; var b = '${bucket.site}';")
	write(t, dir, "api/b.js", "var d = '${db.missing}'; var b = '${bucket.other}';")
	write(t, dir, "hola.yaml", `
project: demo
environments:
  prod: { project_id: project-1 }
  Bad: { project_id: nope }
static: { dir: public/, bucket: site }
lambdas:
  - { name: a, method: GET, path: "/api/a/{id}", file: api/a.js }
  - { name: a, method: FETCH, path: api, file: api/b.js }
  - { name: root, method: GET, path: "/{page}", file: api/a.js }
databases:
  main:
    collections:
      c: { indexes: [ { name: i1, field: id }, { name: i2, type: btree }, { name: i3, type: hash, field: x } ] }
`)
	m, err := Load(filepath.Join(dir, "hola.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	errs := strings.Join(m.Validate(), "\n")
	for _, want := range []string{
		"environments.Bad: invalid name",
		"environments.Bad.project_id: the id of a hola.cloud project",
		"lambdas[a]: duplicated lambda name",
		`lambdas[a].method: "FETCH"`,
		"lambdas[a].path: must start with /",
		`database "missing" is not in the manifest`,
		`bucket "other" is not in the manifest`,
		"lambdas[root].path: /{page} routes to /, which is served by static",
		"indexes[1].fields: required for btree",
		`indexes[2].type: "hash"`,
	} {
		if !strings.Contains(errs, want) {
			t.Errorf("missing error %q in:\n%s", want, errs)
		}
	}
	if strings.Contains(errs, "indexes[0]") || strings.Contains(errs, "environments.prod") {
		t.Errorf("unexpected errors:\n%s", errs)
	}
}

func TestResolveEnv(t *testing.T) {
	t.Setenv("HOLA_ENV", "")
	one := &Manifest{Environments: map[string]Environment{"prod": {ProjectID: "project-1"}}}
	if name, _, err := one.ResolveEnv(""); err != nil || name != "prod" {
		t.Fatal(name, err)
	}
	two := &Manifest{Environments: map[string]Environment{"prod": {}, "staging": {}}}
	if _, _, err := two.ResolveEnv(""); err == nil {
		t.Fatal("two environments need --env")
	}
	t.Setenv("HOLA_ENV", "staging")
	if name, _, err := two.ResolveEnv(""); err != nil || name != "staging" {
		t.Fatal(name, err)
	}
	if name, _, _ := two.ResolveEnv("prod"); name != "prod" {
		t.Fatal("the flag wins over HOLA_ENV")
	}
	if _, _, err := two.ResolveEnv("dev"); err == nil {
		t.Fatal("unknown env")
	}
}

func TestValidateProjectConfigNames(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "hola.yaml", `
project: demo
environments:
  prod: { project_id: project-1 }
config: { API_URL: x, lower: y, `+strings.Repeat("A", 65)+`: z, BIG: `+strings.Repeat("v", MaxProjectValue+1)+` }
secrets: [DB_PASSWORD, token]
`)
	m, err := Load(filepath.Join(dir, "hola.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	errs := strings.Join(m.Validate(), "\n")
	for _, want := range []string{"config.lower: invalid name", "config." + strings.Repeat("A", 65) + ": invalid name", "config.BIG: the value is larger", `invalid secret name "token"`} {
		if !strings.Contains(errs, want) {
			t.Errorf("missing error %q in:\n%s", want, errs)
		}
	}
	if strings.Contains(errs, "API_URL") || strings.Contains(errs, "DB_PASSWORD") || strings.Contains(strings.Join(m.Warnings, "\n"), "containers") {
		t.Errorf("unexpected errors:\n%s\n%v", errs, m.Warnings)
	}
}
