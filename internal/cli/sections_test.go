package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/fakeplatform"
	"github.com/holacloud/hola/internal/image"
	"github.com/holacloud/hola/internal/plan"
)

const secretValue = "s3cr3t-v4lue-never-printed"

const sectionsManifest = `project: shop
environments:
  prod: { project_id: ` + projectID + ` }
lambdas:
  - { name: hello, method: GET, path: /api/hello, file: api/hello.js }
buckets: [uploads]
config:
  GREETING: hola
  MODE: prod
secrets: [API_TOKEN]
containers:
  - name: api
    build: svc
    port: 3000
    path: /svc
    memory: 256Mi
    env: { MODE: dev }
  - { name: worker, image: "alpine:3.25" }
schedules:
  - { name: nightly, cron: "0 3 * * *", call: "lambda:hello" }
`

const helloJS = `var GREETING = "${config.GREETING}";
var UPLOADS = "${bucket.uploads}";
write(GREETING + " " + UPLOADS);
`

// setupSections writes a project with every section and a fake docker.
func setupSections(t *testing.T) (*env, *fakeplatform.Docker) {
	t.Helper()
	e := setup(t)
	dir := t.TempDir()
	e.dir = dir
	writeManifest(t, dir, sectionsManifest)
	os.MkdirAll(filepath.Join(dir, "api"), 0o755)
	os.WriteFile(filepath.Join(dir, "api", "hello.js"), []byte(helloJS), 0o644)
	os.MkdirAll(filepath.Join(dir, "svc"), 0o755)
	os.WriteFile(filepath.Join(dir, "svc", "Dockerfile"), []byte("FROM scratch\nCOPY app /app\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "svc", "app"), []byte("v1"), 0o644)
	fd := &fakeplatform.Docker{}
	old := deploy.NewDocker
	deploy.NewDocker = func(io.Writer) image.Docker { return fd }
	t.Cleanup(func() { deploy.NewDocker = old })
	old2 := plan.DeployPoll
	plan.DeployPoll = 0
	t.Cleanup(func() { plan.DeployPoll = old2 })
	return e, fd
}

// runStdin runs hola with stdin.
func (e *env) runStdin(stdin string, args ...string) (string, string, int) {
	e.t.Helper()
	wd, _ := os.Getwd()
	os.Chdir(e.dir)
	defer os.Chdir(wd)
	var out, errOut bytes.Buffer
	a := &App{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut}
	code := a.Run(context.Background(), args)
	return out.String(), errOut.String(), code
}

func noSecret(t *testing.T, outputs ...string) {
	t.Helper()
	for _, o := range outputs {
		if strings.Contains(o, secretValue) {
			t.Fatalf("the secret value was printed:\n%s", o)
		}
	}
}

func changesOf(t *testing.T, out string) map[string]string {
	t.Helper()
	var p struct {
		Changes []struct{ Resource, Name, Action, Detail string }
	}
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatalf("plan json: %v\n%s", err, out)
	}
	m := map[string]string{}
	for _, c := range p.Changes {
		m[c.Resource+" "+c.Name] = c.Action
	}
	return m
}

func TestSectionsDeploy(t *testing.T) {
	e, fd := setupSections(t)
	f := e.fake

	out, stderr, code := e.run("plan", "--json")
	if code != 0 {
		t.Fatalf("plan: %d %s %s", code, out, stderr)
	}
	ch := changesOf(t, out)
	for k, want := range map[string]string{
		"bucket uploads": "create", "container api": "create", "container worker": "create",
		"secret API_TOKEN": "missing", "config GREETING": "create", "config MODE": "create", "schedule nightly": "skip", "lambda hello": "create", "routers routers": "update",
	} {
		if ch[k] != want {
			t.Fatalf("%s: %q, want %q\n%s", k, ch[k], want, out)
		}
	}
	if s := decode(t, out)["summary"].(map[string]any); s["missing"] != 1.0 {
		t.Fatalf("summary: %v", s)
	}

	// deploy refuses to run without the secrets, before any change
	f.ResetCalls()
	out, _, code = e.run("deploy", "--json")
	if code != ExitUsage || !strings.Contains(out, "missing_secrets") || !strings.Contains(out, "API_TOKEN") {
		t.Fatalf("deploy without secrets: %d %s", code, out)
	}
	if calls := f.MutatingCalls(); len(calls) != 0 {
		t.Fatalf("deploy without secrets changed things: %v", calls)
	}

	// the value comes from stdin and is never printed
	o1, e1, code := e.runStdin(secretValue+"\n", "secrets", "set", "API_TOKEN", "--json")
	if code != 0 {
		t.Fatalf("secrets set: %d %s %s", code, o1, e1)
	}
	if got := f.Secrets["API_TOKEN"]; got != secretValue {
		t.Fatalf("stored project secret: %q", got)
	}
	if calls := f.MutatingCalls(); len(calls) != 1 || !strings.Contains(calls[0], "PUT projects /v0/projects/"+projectID+"/secrets/API_TOKEN") {
		t.Fatalf("secrets set calls: %v", calls)
	}
	t.Setenv("MY_TOKEN", "other")
	if _, s, code := e.run("secrets", "set", "NOPE", "--from-env", "MY_TOKEN"); code != ExitUsage || !strings.Contains(s, "unknown_secret") && !strings.Contains(s, "not in secrets") {
		t.Fatalf("unknown secret: %d %s", code, s)
	}
	o2, _, _ := e.run("secrets", "list", "--json")
	if l := decode(t, o2)["secrets"].([]any); len(l) != 1 || l[0].(map[string]any)["status"] != "present" || l[0].(map[string]any)["name"] != "API_TOKEN" {
		t.Fatalf("secrets list: %s", o2)
	}

	o3, e3, code := e.run("deploy", "--json")
	if code != 0 {
		t.Fatalf("deploy: %d %s %s", code, o3, e3)
	}
	o4, e4, _ := e.run("deploy", "--verbose")
	o5, e5, _ := e.run("plan", "--verbose")
	noSecret(t, o1, e1, o2, o3, e3, o4, e4, o5, e5)

	// buckets, config and bucket placeholders in the lambda
	var uploads string
	for _, b := range f.Buckets {
		if b.Name == "uploads" {
			uploads = b.ID
		}
	}
	if uploads == "" || len(f.Lambdas) != 1 || f.Lambdas[0].Code != strings.NewReplacer("${config.GREETING}", "hola", "${bucket.uploads}", uploads).Replace(helloJS) {
		t.Fatalf("bucket %q, lambdas %+v", uploads, f.Lambdas)
	}
	// project config in Glue
	if f.Config["GREETING"] != "hola" || f.Config["MODE"] != "prod" || len(f.Config) != 2 {
		t.Fatalf("project config: %v", f.Config)
	}
	// containers: config, env, image
	api := f.RunServiceByName("api")
	env := api.Desired["env"].(map[string]any)
	if env["GREETING"] != "hola" || env["MODE"] != "dev" || api.Desired["internal_port"] != 3000.0 || api.Desired["memory_bytes"] != float64(256<<20) || api.Desired["drain_seconds"] != 30.0 {
		t.Fatalf("api config: %v", api.Desired)
	}
	if len(api.Deployments) != 1 || !strings.HasPrefix(api.Deployments[0].Reference, "build-") || api.Deployments[0].Status != "running" {
		t.Fatalf("api deployments: %+v", api.Deployments)
	}
	if w := f.RunServiceByName("worker"); len(w.Deployments) != 1 || w.Deployments[0].Reference != image.ImageTag("alpine:3.25") {
		t.Fatalf("worker deployments: %+v", w.Deployments)
	}
	if len(fd.Exports) != 2 || fd.Exports[1].Image != "alpine:3.25" {
		t.Fatalf("docker exports: %+v", fd.Exports)
	}
	routers := string(mustJSON(f.Routers))
	if !strings.Contains(routers, `"type":"container"`) || !strings.Contains(routers, `"paths":["/svc"]`) || !strings.Contains(routers, `"service":"api"`) || strings.Contains(routers, `"service":"worker"`) {
		t.Fatalf("routers: %s", routers)
	}

	// second deploy: nothing to do
	f.ResetCalls()
	out, stderr, code = e.run("deploy", "--json")
	if code != 0 || len(decode(t, out)["applied"].([]any)) != 0 {
		t.Fatalf("second deploy: %d %s %s", code, out, stderr)
	}
	if calls := f.MutatingCalls(); len(calls) != 0 {
		t.Fatalf("second deploy changed things: %v", calls)
	}
	if _, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("plan --exit-code: %d", code)
	}

	// a config change redeploys the containers (no new image) and the lambda
	writeManifest(t, e.dir, strings.Replace(sectionsManifest, "GREETING: hola", "GREETING: hello", 1))
	out, _, _ = e.run("plan", "--json")
	ch = changesOf(t, out)
	if ch["config GREETING"] != "update" || ch["container api"] != "update" || ch["container worker"] != "update" || ch["lambda hello"] != "update" || !strings.Contains(out, "env ~GREETING") {
		t.Fatalf("config change plan: %s", out)
	}
	f.ResetCalls()
	if out, s, code := e.run("deploy", "--json"); code != 0 {
		t.Fatalf("deploy config: %s %s", out, s)
	}
	for _, c := range f.MutatingCalls() {
		if strings.Contains(c, "/v2/") {
			t.Fatalf("config change pushed an image: %v", f.MutatingCalls())
		}
	}
	if len(api.Deployments) != 2 || api.Deployments[1].Config["env"].(map[string]any)["GREETING"] != "hello" || api.Deployments[0].Status != "retired" {
		t.Fatalf("api redeploy: %+v", api.Deployments)
	}

	if f.Config["GREETING"] != "hello" {
		t.Fatalf("project config after the change: %v", f.Config)
	}

	// a secret changed in Glue after the deployment redeploys the containers
	// (run reads it at deploy), not the lambdas (hola.secret reads it live)
	if _, s, code := e.runStdin("new-"+secretValue, "secrets", "set", "API_TOKEN"); code != 0 {
		t.Fatal(s)
	}
	out, _, _ = e.run("plan", "--json")
	ch = changesOf(t, out)
	if ch["container api"] != "update" || ch["container worker"] != "update" || ch["lambda hello"] != "noop" || ch["secret API_TOKEN"] != "noop" || !strings.Contains(out, "project config or secrets changed") {
		t.Fatalf("secret change plan: %s", out)
	}
	noSecret(t, out)
	if out, s, code := e.run("deploy", "--json"); code != 0 {
		t.Fatalf("deploy secret change: %s %s", out, s)
	}
	if len(api.Deployments) != 3 {
		t.Fatalf("secret change redeploy: %+v", api.Deployments)
	}
	if _, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("plan after the secret redeploy: %d", code)
	}

	// a change in the build directory builds and pushes a new image
	os.WriteFile(filepath.Join(e.dir, "svc", "app"), []byte("v2"), 0o644)
	out, _, _ = e.run("plan", "--json")
	if changesOf(t, out)["container api"] != "update" || !strings.Contains(out, "image build-") {
		t.Fatalf("build change plan: %s", out)
	}
	if out, s, code := e.run("deploy", "--json"); code != 0 {
		t.Fatalf("deploy build: %s %s", out, s)
	}
	if len(api.Deployments) != 4 || api.Deployments[3].Reference == api.Deployments[2].Reference || len(fd.Exports) != 3 {
		t.Fatalf("new image: %+v %d", api.Deployments, len(fd.Exports))
	}
	if _, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("plan --exit-code after image change: %d", code)
	}
	// ignored files do not change the image
	os.WriteFile(filepath.Join(e.dir, "svc", ".dockerignore"), []byte("*.log\n"), 0o644)
	if out, _, code := e.run("plan", "--exit-code"); code != ExitPlanChanges {
		t.Fatalf(".dockerignore itself is part of the context: %d %s", code, out)
	}
	e.run("deploy")
	os.WriteFile(filepath.Join(e.dir, "svc", "debug.log"), []byte("x"), 0o644)
	if out, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("an ignored file changed the image: %d %s", code, out)
	}
}

func TestSectionsPrune(t *testing.T) {
	e, _ := setupSections(t)
	f := e.fake
	if _, s, code := e.runStdin(secretValue, "secrets", "set", "API_TOKEN"); code != 0 {
		t.Fatal(s)
	}
	if out, s, code := e.run("deploy", "--json"); code != 0 {
		t.Fatalf("%s %s", out, s)
	}
	// things that are not in the manifest
	c := f.Client()
	ctx := context.Background()
	empty, _ := c.CreateBucket(ctx, "old-empty")
	full, _ := c.CreateBucket(ctx, "old-full")
	c.PutFile(ctx, full.ID, "a.txt", "text/plain", []byte("data"))
	layout, _ := image.Extract(bytes.NewReader(fakeplatform.OCITar("legacy")))
	defer layout.Close()
	if _, err := image.Upload(ctx, c, projectID+"/legacy", "v1", layout, nil); err != nil {
		t.Fatal(err)
	}
	c.SetRunSecrets(ctx, projectID+"/api", map[string]string{"OLD_TOKEN": "x"})
	c.SetProjectConfig(ctx, projectID, "OLD_KEY", "x")
	c.SetProjectSecret(ctx, projectID, "OLD_SECRET", "x")
	proj, _ := c.GetProject(ctx, projectID)
	legacyRouter := json.RawMessage(`{"type":"container","hosts":[{"name":"app-1.hola.test","verified":true}],"paths":["/legacy"],"config":{"service":"legacy"}}`)
	if _, err := c.PatchRouters(ctx, projectID, append(proj.Routers, legacyRouter)); err != nil {
		t.Fatal(err)
	}

	out, _, _ := e.run("plan", "--json")
	ch := changesOf(t, out)
	for k, want := range map[string]string{"bucket old-empty": "orphan", "bucket old-full": "orphan", "container legacy": "orphan", "secret api/OLD_TOKEN": "orphan", "config OLD_KEY": "orphan", "secret OLD_SECRET": "orphan", "container api": "update"} {
		if ch[k] != want {
			t.Fatalf("%s: %q want %q\n%s", k, ch[k], want, out)
		}
	}
	if _, _, code := e.run("deploy", "--prune", "--json"); code != ExitConfirm {
		t.Fatalf("prune without --yes: %d", code)
	}
	out, s, code := e.run("deploy", "--prune", "--yes", "--json")
	if code != 0 {
		t.Fatalf("prune: %s %s", out, s)
	}
	for _, b := range f.Buckets {
		if b.ID == empty.ID {
			t.Fatal("empty orphan bucket not deleted")
		}
	}
	found := false
	for _, b := range f.Buckets {
		found = found || b.ID == full.ID
	}
	if !found {
		t.Fatal("a bucket with files was deleted")
	}
	if !f.RunServiceByName("legacy").Suspended {
		t.Fatal("orphan container not stopped")
	}
	if routers := string(mustJSON(f.Routers)); strings.Contains(routers, "legacy") || !strings.Contains(routers, `"service":"api"`) {
		t.Fatalf("the router of the stopped orphan must go: %s", routers)
	}
	if _, ok := f.RunServiceByName("api").Secrets["OLD_TOKEN"]; ok {
		t.Fatal("orphan secret not deleted")
	}
	if _, ok := f.Config["OLD_KEY"]; ok || f.Secrets["OLD_SECRET"] != "" || f.Secrets["API_TOKEN"] == "" || f.Config["GREETING"] == "" {
		t.Fatalf("project config after prune: %v %v", f.Config, len(f.Secrets))
	}
	out, _, _ = e.run("plan", "--prune", "--json")
	ch = changesOf(t, out)
	if ch["bucket old-full"] != "orphan" || !strings.Contains(out, `"no_prune": true`) || ch["container legacy"] != "" || ch["container api"] != "noop" {
		t.Fatalf("after prune: %s", out)
	}
	if p := decode(t, out); p["summary"].(map[string]any)["delete"] != 0.0 {
		t.Fatalf("second prune deletes: %s", out)
	}
	// manifests without buckets/containers keys never report those orphans
	writeManifest(t, e.dir, "project: shop\nenvironments:\n  prod: { project_id: "+projectID+" }\n")
	out, _, _ = e.run("plan", "--json")
	if strings.Contains(out, "old-full") || strings.Contains(out, "legacy") || strings.Contains(out, "GREETING") {
		t.Fatalf("undeclared sections reported orphans: %s", out)
	}
}

func TestSectionsPullRoundTrip(t *testing.T) {
	e, _ := setupSections(t)
	e.runStdin(secretValue, "secrets", "set", "API_TOKEN")
	if out, s, code := e.run("deploy", "--json"); code != 0 {
		t.Fatalf("%s %s", out, s)
	}
	// into the existing project: nothing changes
	out, s, code := e.run("pull", "--json")
	if code != 0 {
		t.Fatalf("pull into the project: %d %s %s", code, out, s)
	}
	res := decode(t, out)
	if res["manifest"].(map[string]any)["action"] != "noop" {
		t.Fatalf("manifest changed: %s", out)
	}
	for _, f := range res["files"].([]any) {
		if f.(map[string]any)["action"] != "noop" {
			t.Fatalf("file changed: %s", out)
		}
	}
	noSecret(t, out, s)

	// into an empty directory: the pulled manifest deploys as a no-op
	dir := t.TempDir()
	out, s, code = runIn(t, dir, "pull", "--json")
	if code != 0 {
		t.Fatalf("pull: %d %s %s", code, out, s)
	}
	m := readFile(t, filepath.Join(dir, "hola.yaml"))
	for _, want := range []string{"buckets:", "- uploads", "secrets:", "- API_TOKEN", "containers:", "name: api", "tag: build-", "port: 3000", "path: /svc", "memory: 256Mi", "GREETING: hola", "name: worker", "tag: img-"} {
		if !strings.Contains(m, want) {
			t.Fatalf("pulled manifest misses %q:\n%s", want, m)
		}
	}
	noSecret(t, m, out, s)
	out, s, code = runIn(t, dir, "plan", "--exit-code", "--json")
	if code != 0 {
		t.Fatalf("plan of the pulled manifest: %d %s %s", code, out, s)
	}
}

func TestSectionsValidation(t *testing.T) {
	dir := t.TempDir()
	writeManifest(t, dir, `project: shop
environments:
  prod: { project_id: project-1 }
buckets: [uploads, uploads]
config:
  GREETING: hola
  HOLA_X: no
secrets: [GREETING, bad-name]
containers:
  - name: API
    port: 70000
    memory: lots
    path: /svc
  - { name: two, image: x, tag: v1, path: /svc }
schedules:
  - { name: nightly, cron: "0 25 * * *", call: "lambda:nope" }
  - { name: weekly, cron: "* * *", http: nope }
`)
	out, _, code := runIn(t, dir, "validate", "--json")
	if code != ExitUsage {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{
		`line 4: buckets[1]: duplicated bucket`,
		`line 7: config.HOLA_X: HOLA_* names are reserved`,
		`line 8: secrets[0]: \"GREETING\" is also in config`,
		`line 8: secrets[1]: invalid secret name`,
		`line 10: containers[0].name: required: lowercase`,
		`line 10: containers[0]: exactly one of build`,
		`line 11: containers[0].port: must be between`,
		`line 12: containers[0].memory: \"lots\" is not a size`,
		`line 14: containers[1]: exactly one of build`,
		`line 14: containers[1].path: /svc is already routed to container API`,
		`line 16: schedules[0].cron: hour field`,
		`line 16: schedules[0].call: lambda \"nope\" is not in lambdas`,
		`line 17: schedules[1].cron: \"* * *\" has 3 fields`,
		`line 17: schedules[1].http: must be a path`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "schedules: validated but not deployed") {
		t.Fatalf("schedules warning: %s", out)
	}
	// placeholders of config and buckets are checked
	writeManifest(t, dir, "project: x\nenvironments: {prod: {project_id: project-1}}\nlambdas: [{name: a, method: GET, path: /a, file: a.js}]\n")
	os.WriteFile(filepath.Join(dir, "a.js"), []byte(`var x = "${config.NOPE}" + "${bucket.uploads}";`), 0o644)
	out, _, _ = runIn(t, dir, "validate", "--json")
	if !strings.Contains(out, `${config.NOPE}: \"NOPE\" is not in config`) || !strings.Contains(out, `bucket \"uploads\" is not in the manifest`) {
		t.Fatalf("placeholders: %s", out)
	}
}

func TestSectionsDeployFailureAndTag(t *testing.T) {
	e, _ := setupSections(t)
	f := e.fake
	writeManifest(t, e.dir, `project: shop
environments:
  prod: { project_id: `+projectID+` }
containers:
  - { name: web, tag: v1, path: /web }
`)
	// the tag is not in the registry
	out, _, code := e.run("deploy", "--json")
	if code == 0 || !strings.Contains(out, "tag_not_found") {
		t.Fatalf("missing tag: %d %s", code, out)
	}
	// push it (as docker push would) and deploy it
	c := f.Client()
	layout, _ := image.Extract(bytes.NewReader(fakeplatform.OCITar("web")))
	defer layout.Close()
	f.FailDeploys = true
	if _, err := image.Upload(context.Background(), c, projectID+"/web", "v1", layout, nil); err != nil {
		t.Fatal(err)
	}
	out, _, code = e.run("deploy", "--json")
	if code == 0 || !strings.Contains(out, "deploy_failed") || !strings.Contains(out, "boom") {
		t.Fatalf("failing deployment: %d %s", code, out)
	}
	f.FailDeploys = false
	out, s, code := e.run("deploy", "--json")
	if code != 0 {
		t.Fatalf("deploy tag: %d %s %s", code, out, s)
	}
	routers := string(mustJSON(f.Routers))
	if !strings.Contains(routers, `"service":"web"`) || !strings.Contains(routers, `"paths":["/web"]`) || !strings.Contains(routers, `"type":""`) {
		t.Fatalf("the lambda router of a manifest without lambdas must be kept: %s", routers)
	}
	if _, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("plan after tag deploy: %d", code)
	}
}

func TestMCPSections(t *testing.T) {
	m := setupMCP(t)
	fd := &fakeplatform.Docker{}
	old := deploy.NewDocker
	deploy.NewDocker = func(io.Writer) image.Docker { return fd }
	t.Cleanup(func() { deploy.NewDocker = old })
	plan.DeployPoll = 0
	y := readFile(t, filepath.Join(m.dir, "hola.yaml"))
	os.MkdirAll(filepath.Join(m.dir, "svc"), 0o755)
	os.WriteFile(filepath.Join(m.dir, "svc", "Dockerfile"), []byte("FROM scratch\n"), 0o644)
	writeManifest(t, m.dir, y+"config: { MODE: prod }\nsecrets: [API_TOKEN]\ncontainers:\n  - { name: api, build: svc, path: /svc, env: { DB_PASSWORD: hunter2-value } }\n")

	// the plan shows the missing secret; deploy refuses
	p := m.mustCall("hola_plan", nil)
	if p["summary"].(map[string]any)["missing"] != 1.0 {
		t.Fatalf("plan: %v", p)
	}
	m.mustFail("hola_deploy", map[string]any{"confirm": true}, "missing_secrets")
	if _, s, code := m.runStdin(secretValue, "secrets", "set", "API_TOKEN"); code != 0 {
		t.Fatal(s)
	}
	m.mustCall("hola_deploy", map[string]any{"confirm": true})

	r := m.mustCall("hola_resources", nil)
	cs := r["containers"].([]any)
	if len(cs) != 1 {
		t.Fatalf("containers: %v", r)
	}
	c := cs[0].(map[string]any)
	if c["name"] != "api" || c["status"] != "running" || !strings.Contains(jsonString(c["env_keys"]), "DB_PASSWORD") || jsonString(c["secrets"]) != `[]` {
		t.Fatalf("container view: %v", c)
	}
	if jsonString(r["secrets"]) != `["API_TOKEN"]` || jsonString(r["config_keys"]) != `["MODE"]` {
		t.Fatalf("project config view: %v %v", r["secrets"], r["config_keys"])
	}
	if !strings.Contains(jsonString(r["routers"]), `"service":"api"`) {
		t.Fatalf("container router config: %v", r["routers"])
	}
	for _, o := range m.outputs {
		if strings.Contains(o, "hunter2-value") || strings.Contains(o, secretValue) {
			t.Fatalf("a value leaked: %s", o)
		}
	}

	// a build directory outside the root is refused
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "Dockerfile"), []byte("FROM scratch\n"), 0o644)
	writeManifest(t, m.dir, y+"containers:\n  - { name: api, build: "+outside+" }\n")
	m.mustFail("hola_plan", nil, "path_outside_root")
}

func TestExampleTablon(t *testing.T) {
	e, fd := setupSections(t)
	copyDir(t, examplesDir(t, "tablon"), e.dir)
	os.Remove(filepath.Join(e.dir, "svc"))
	writeManifest(t, e.dir, strings.Replace(readFile(t, filepath.Join(e.dir, "hola.yaml")), "project-00000000-0000-0000-0000-000000000000", projectID, 1))
	if out, _, code := e.run("validate", "--json"); code != 0 {
		t.Fatalf("validate: %s", out)
	}
	if _, s, code := e.runStdin("admin-token", "secrets", "set", "ADMIN_TOKEN"); code != 0 {
		t.Fatal(s)
	}
	if out, s, code := e.run("deploy", "--json"); code != 0 {
		t.Fatalf("deploy: %s %s", out, s)
	}
	svc := e.fake.RunServiceByName("tablon-notas")
	env := svc.Desired["env"].(map[string]any)
	if env["TITULO"] != "Tablón del equipo" || env["MAX_NOTAS"] != "50" || env["LOG_PREFIX"] != "notas: " || len(fd.Exports) != 1 {
		t.Fatalf("container: %v", svc.Desired)
	}
	var info string
	for _, l := range e.fake.Lambdas {
		info = l.Code
	}
	if !strings.Contains(info, `titulo: "Tablón del equipo"`) || !strings.Contains(info, `entorno: "prod"`) || strings.Contains(info, "${") {
		t.Fatalf("lambda: %s", info)
	}
	if _, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("second plan: %d", code)
	}
}

// Project config and secrets live in Glue: lambdas-only projects use them
// too, unset deletes the project secret, and an old Glue without the
// endpoints gets a clear error.
func TestProjectConfigAndSecrets(t *testing.T) {
	e, _ := setupSections(t)
	f := e.fake
	f.RunAPI = false // secrets without containers never need run
	writeManifest(t, e.dir, `project: shop
environments:
  prod: { project_id: `+projectID+` }
lambdas:
  - { name: hello, method: GET, path: /api/hello, file: api/hello.js }
buckets: [uploads]
config: { GREETING: hola }
secrets: [API_TOKEN]
`)
	if out, _, code := e.run("validate", "--json"); code != 0 || strings.Contains(out, "only containers") {
		t.Fatalf("validate: %s", out)
	}
	if out, _, code := e.run("deploy", "--json"); code != ExitUsage || !strings.Contains(out, "missing_secrets") {
		t.Fatalf("deploy without the secret: %d %s", code, out)
	}
	o1, e1, code := e.runStdin(secretValue, "secrets", "set", "API_TOKEN")
	if code != 0 || f.Secrets["API_TOKEN"] != secretValue {
		t.Fatalf("set: %d %s %s", code, o1, e1)
	}
	o2, e2, code := e.run("deploy", "--json")
	if code != 0 || f.Config["GREETING"] != "hola" {
		t.Fatalf("deploy: %d %s %s", code, o2, e2)
	}
	o3, _, _ := e.run("secrets", "list")
	if !strings.Contains(o3, "API_TOKEN") || !strings.Contains(o3, "present") {
		t.Fatalf("list: %s", o3)
	}
	o4, e4, code := e.run("secrets", "unset", "API_TOKEN", "--json")
	if code != 0 || len(f.Secrets) != 0 || decode(t, o4)["deleted"] != true {
		t.Fatalf("unset: %d %s %s", code, o4, e4)
	}
	o5, _, code := e.run("secrets", "unset", "API_TOKEN", "--json")
	if code != 0 || decode(t, o5)["deleted"] != false {
		t.Fatalf("unset twice: %d %s", code, o5)
	}
	if _, s, code := e.runStdin("lower", "secrets", "set", "api_token"); code == 0 {
		t.Fatalf("lowercase name accepted: %s", s)
	}
	noSecret(t, o1, e1, o2, e2, o3, o4, e4, o5)

	// an old Glue without project config
	f.ConfigAPI = false
	out, _, code := e.run("plan", "--json")
	if code == 0 || !strings.Contains(out, "project config") || !strings.Contains(out, "update Glue") {
		t.Fatalf("old glue: %d %s", code, out)
	}
	if o, s, code := e.runStdin(secretValue, "secrets", "set", "API_TOKEN", "--json"); code == 0 || !strings.Contains(o+s, "secrets_unavailable") {
		t.Fatalf("old glue secrets set: %d %s %s", code, o, s)
	}
	// manifests without config/secrets keep working on an old Glue
	os.WriteFile(filepath.Join(e.dir, "api", "hello.js"), []byte(`write("hi");`), 0o644)
	writeManifest(t, e.dir, "project: shop\nenvironments:\n  prod: { project_id: "+projectID+" }\nlambdas:\n  - { name: hello, method: GET, path: /api/hello, file: api/hello.js }\nbuckets: [uploads]\n")
	if out, s, code := e.run("plan", "--json"); code != 0 {
		t.Fatalf("plan without config on an old glue: %d %s %s", code, out, s)
	}
}
