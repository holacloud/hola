package deploykit_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/holacloud/hola/deploykit"
	"github.com/holacloud/hola/deploykit/deploykittest"
)

const project = "project-1111"

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func site(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"app/hola.yaml":         manifest,
		"app/public/index.html": "<h1>hola</h1>",
		"app/public/app.js":     "console.log(1)",
		"app/api/hello.js":      "export default () => 'hola ${env}'",
		"app/svc/Dockerfile":    "FROM scratch\nRUN echo pwned",
	})
	return dir
}

const appManifest = `project: demo
environments:
  prod: {}
static: { dir: public/ }
lambdas:
  - { name: hello, method: GET, path: /api/hello, file: api/hello.js }
config: { GREETING: hola }
containers:
  - { name: svc, build: svc/, port: 8080, path: /svc }
`

func options(p *deploykittest.Platform, dir string, calls *atomic.Int64) deploykit.Options {
	return deploykit.Options{
		Dir: dir, RootDir: "app", ProjectID: project, Endpoint: p.Endpoint(), HTTPClient: p.HTTPClient(),
		Token: func(context.Context) (string, error) {
			if calls != nil {
				calls.Add(1)
			}
			return "tok-1", nil
		},
	}
}

func TestDeployStaticSiteLambdasAndConfig(t *testing.T) {
	p := deploykittest.New(project, "tok-1")
	defer p.Close()
	dir := site(t, appManifest)

	var calls atomic.Int64
	var lines []string
	o := options(p, dir, &calls)
	o.Log = func(l string) { lines = append(lines, l) }
	res, err := deploykit.Deploy(context.Background(), o)
	if err != nil {
		t.Fatalf("deploy: %v\n%s", err, strings.Join(lines, "\n"))
	}
	if res.Env != "prod" || res.Applied == 0 || calls.Load() == 0 {
		t.Fatalf("result: %+v (token calls %d)", res, calls.Load())
	}
	if b, ok := p.File("site", "index.html"); !ok || string(b) != "<h1>hola</h1>" {
		t.Fatalf("index.html: %q %v", b, ok)
	}
	if code := p.Lambdas()["hello"]; code != "export default () => 'hola prod'" {
		t.Fatalf("lambda code: %q", code)
	}
	if p.Config()["GREETING"] != "hola" {
		t.Fatalf("config: %v", p.Config())
	}
	if len(p.Routers()) == 0 || !strings.Contains(string(p.Routers()[0])+string(p.Routers()[len(p.Routers())-1]), "static") {
		t.Fatalf("routers: %s", p.Routers())
	}
	skipped := false
	for _, ch := range res.Changes {
		if ch.Resource == "container" {
			skipped = ch.Action == "skip"
		}
	}
	if !skipped {
		t.Fatalf("the container must be skipped: %+v", res.Changes)
	}
	for _, tok := range p.BearerTokens() {
		if tok != "tok-1" {
			t.Fatalf("unexpected bearer %q", tok)
		}
	}
	for _, c := range p.MutatingCalls() {
		if strings.HasPrefix(c, "POST run") || strings.HasPrefix(c, "PUT run") {
			t.Fatalf("no container may be deployed: %s", c)
		}
	}

	// idempotent
	res, err = deploykit.Deploy(context.Background(), options(p, dir, nil))
	if err != nil || res.Applied != 0 {
		t.Fatalf("second deploy: %v %+v", err, res)
	}
}

func TestDeployRefusesUnsafeManifests(t *testing.T) {
	p := deploykittest.New(project, "tok-1")
	defer p.Close()
	outside := t.TempDir()
	write(t, outside, map[string]string{"secret.js": "secret", "www/index.html": "secret"})

	cases := []struct {
		name, manifest, code string
		setup                func(dir string)
	}{
		{"absolute lambda file", strings.Replace(appManifest, "api/hello.js", filepath.Join(outside, "secret.js"), 1), "path_outside_repository", nil},
		{"lambda file out of the repo", strings.Replace(appManifest, "api/hello.js", "../../"+filepath.Base(outside)+"/secret.js", 1), "path_outside_repository", nil},
		{"include out of the repo", strings.Replace(appManifest, "file: api/hello.js", "file: api/hello.js, include: [\"../../"+filepath.Base(outside)+"/secret.js\"]", 1), "path_outside_repository", nil},
		{"static dir out of the repo", strings.Replace(appManifest, "dir: public/", "dir: ../../", 1), "path_outside_repository", nil},
		{"symlink in the site", appManifest, "path_outside_repository", func(dir string) {
			os.Symlink(filepath.Join(outside, "secret.js"), filepath.Join(dir, "app/public/leak.js"))
		}},
		{"lambda through a symlinked dir", strings.Replace(appManifest, "api/hello.js", "lnk/secret.js", 1), "path_outside_repository", func(dir string) {
			os.Symlink(outside, filepath.Join(dir, "app/lnk"))
		}},
		{"another domain", strings.Replace(appManifest, "prod: {}", "prod: { domain: evil.example }", 1), "domain_mismatch", nil},
		{"another project", strings.Replace(appManifest, "prod: {}", "prod: { project_id: project-other }", 1), "project_mismatch", nil},
		{"several environments", strings.Replace(appManifest, "prod: {}", "prod: {}\n  dev2: {}", 1), "env_required", nil},
		{"invalid", "project: demo\n", "invalid_manifest", nil},
	}
	for _, tc := range cases {
		dir := site(t, tc.manifest)
		if tc.setup != nil {
			tc.setup(dir)
		}
		_, err := deploykit.Deploy(context.Background(), options(p, dir, nil))
		if e := deploykit.AsError(err); e == nil || e.Code != tc.code {
			t.Errorf("%s: expected %s, got %v", tc.name, tc.code, err)
		}
	}
	if calls := p.MutatingCalls(); len(calls) != 0 {
		t.Fatalf("refused deploys must not change anything: %v", calls)
	}
	for _, bad := range []string{"/etc", "../x", "a/../../b"} {
		if _, err := deploykit.CleanRelative(bad); err == nil {
			t.Errorf("CleanRelative(%q) must fail", bad)
		}
	}
	if c, err := deploykit.CleanRelative("./app/"); err != nil || c != "app" {
		t.Errorf("CleanRelative(./app/) = %q %v", c, err)
	}

	// the manifest must exist in the root dir
	dir := site(t, appManifest)
	o := options(p, dir, nil)
	o.RootDir = "nope"
	if _, err := deploykit.Deploy(context.Background(), o); deploykit.AsError(err).Code != "manifest_not_found" {
		t.Fatalf("missing manifest: %v", err)
	}
}

func TestDeployPicksTheEnvironmentOfTheProject(t *testing.T) {
	p := deploykittest.New(project, "tok-1")
	defer p.Close()
	dir := site(t, strings.Replace(appManifest, "prod: {}", "prod: { project_id: "+project+" }\n  staging: { project_id: project-2222 }", 1))
	res, err := deploykit.Deploy(context.Background(), options(p, dir, nil))
	if err != nil || res.Env != "prod" {
		t.Fatalf("deploy: %v %+v", err, res)
	}
	o := options(p, dir, nil)
	o.Env = "staging"
	if _, err := deploykit.Deploy(context.Background(), o); deploykit.AsError(err).Code != "project_mismatch" {
		t.Fatalf("staging of another project: %v", err)
	}
}

func TestDeployWithAWrongToken(t *testing.T) {
	p := deploykittest.New(project, "tok-1")
	defer p.Close()
	o := options(p, site(t, appManifest), nil)
	o.Token = func(context.Context) (string, error) { return "wrong", nil }
	if _, err := deploykit.Deploy(context.Background(), o); err == nil {
		t.Fatal("a wrong token must fail")
	}
}

// A git deploy reports the routes it keeps for what is not in hola.yaml.
func TestDeployReportsKeptRoutes(t *testing.T) {
	p := deploykittest.New(project, "tok-1")
	defer p.Close()
	if _, err := deploykit.Deploy(context.Background(), options(p, site(t, appManifest), nil)); err != nil {
		t.Fatal(err)
	}
	i := strings.Index(appManifest, "static:")
	j := i + strings.Index(appManifest[i:], "\n") + 1
	res, err := deploykit.Deploy(context.Background(), options(p, site(t, appManifest[:i]+appManifest[j:]), nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.KeptRoutes) != 1 || res.KeptRoutes[0].Type != "static" || res.KeptRoutes[0].Path != "/" || len(res.RemovedRoutes) != 0 {
		t.Fatalf("routes: %+v %+v", res.KeptRoutes, res.RemovedRoutes)
	}
}
