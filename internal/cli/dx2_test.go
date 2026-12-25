package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/plan"
)

func runPlan(containers, used int, limits map[string]any) map[string]any {
	l := map[string]any{"containers": containers, "cpus": 1.0, "memory_bytes": 1 << 30, "total_cpus": nil, "total_memory_bytes": nil, "env_vars": nil}
	for k, v := range limits {
		l[k] = v
	}
	return map[string]any{"enabled": true, "plan": map[string]any{"id": "free", "name": "Free"}, "unlimited": false, "admin": false, "limits": l,
		"usage": map[string]any{"containers": used, "total_cpus": 0.5 * float64(used), "total_memory_bytes": used * (512 << 20)}}
}

const head = "project: shop\nenvironments: { prod: { project_id: " + projectID + " } }\n"

func (e *env) detail(resource, name string, args ...string) (action, detail string) {
	e.t.Helper()
	out, s, code := e.run(append([]string{"plan", "--json"}, args...)...)
	if code != 0 {
		e.t.Fatalf("plan: %d %s %s", code, out, s)
	}
	var p struct {
		Changes []struct{ Resource, Name, Action, Detail string }
	}
	json.Unmarshal([]byte(out), &p)
	for _, c := range p.Changes {
		if c.Resource == resource && c.Name == name {
			return c.Action, c.Detail
		}
	}
	return "", ""
}

func (e *env) deployed(args ...string) string {
	e.t.Helper()
	out, s, code := e.run(append([]string{"deploy"}, args...)...)
	if code != 0 {
		e.t.Fatalf("deploy: %d %s %s", code, out, s)
	}
	return out + s
}

func TestPlanLimits(t *testing.T) {
	e, _ := setupSections(t)
	f := e.fake
	two := head + "containers:\n  - { name: web, image: \"nginx:1\" }\n  - { name: worker, image: \"nginx:1\" }\n"
	writeManifest(t, e.dir, two)
	f.RunPlan = runPlan(2, 1, nil) // one active in another project

	out, _, code := e.run("plan")
	if code != 0 || !strings.Contains(out, "over the plan Free (deploy refuses until it fits):\n  container worker: it would be active container number 3 of the account (the plan allows 2, in all its projects)") {
		t.Fatalf("plan: %d %s", code, out)
	}
	f.ResetCalls()
	out, _, code = e.run("deploy", "--json")
	if code != ExitUsage || !strings.Contains(out, `"plan_limit"`) || len(f.MutatingCalls()) != 0 {
		t.Fatalf("deploy: %d %s %v", code, out, f.MutatingCalls())
	}

	// it fits: the plan says how much it uses
	f.RunPlan = runPlan(3, 1, nil)
	out, _, _ = e.run("plan", "--json")
	l := decode(t, out)["limits"].(map[string]any)
	if l["adds"] != 2.0 || l["containers"] != 1.0 || l["max_containers"] != 3.0 || len(l["exceeded"].([]any)) != 0 {
		t.Fatalf("limits: %v", l)
	}
	e.deployed()

	// what is running does not count again, and never grows
	f.RunPlan = runPlan(1, 3, map[string]any{"cpus": 0.1})
	if out, s, code := e.run("deploy", "--json"); code != 0 {
		t.Fatalf("nothing grows: %s %s", out, s)
	}
	writeManifest(t, e.dir, strings.Replace(two, `"nginx:1" }`, `"nginx:1", cpu: 2, memory: 2Gi }`, 1))
	out, _, code = e.run("deploy", "--json")
	if code != ExitUsage || !strings.Contains(out, "container web: cpu 2 (the plan allows 0.1 per container); container web: memory 2Gi (the plan allows 1Gi per container)") {
		t.Fatalf("cpu and memory: %d %s", code, out)
	}
	// a stopped container counts when it is resumed
	writeManifest(t, e.dir, two)
	f.Locked(func() { f.RunServices[0].Suspended = true })
	f.RunPlan = runPlan(2, 2, nil)
	if out, _, code = e.run("deploy", "--json"); code != ExitUsage || !strings.Contains(out, "active container number 3") {
		t.Fatalf("resume: %d %s", code, out)
	}
}

func TestPlanLimitsWithPrune(t *testing.T) {
	e, _ := setupSections(t)
	f := e.fake
	writeManifest(t, e.dir, head+"containers:\n  - { name: old, image: \"nginx:1\", path: / }\n")
	e.deployed()
	writeManifest(t, e.dir, head+"containers:\n  - { name: new, image: \"nginx:1\", path: /new }\n")
	f.RunPlan = runPlan(1, 1, nil)
	out, _, code := e.run("deploy", "--json")
	if code != ExitUsage || !strings.Contains(out, "--prune stops the containers that are not in hola.yaml (old) and then it fits") {
		t.Fatalf("without prune: %d %s", code, out)
	}
	f.ResetCalls()
	out = e.deployed("--prune", "--yes")
	calls := strings.Join(f.MutatingCalls(), "\n")
	if i, j := strings.Index(calls, "service/stop"), strings.Index(calls, "service/create"); i < 0 || j < 0 || i > j {
		t.Fatalf("the orphan must stop first:\n%s", calls)
	}
	if !strings.Contains(out, "--prune stops old before starting") {
		t.Fatalf("no warning: %s", out)
	}
	// with room for both the new one starts first
	writeManifest(t, e.dir, head+"containers:\n  - { name: newer, image: \"nginx:1\", path: /new }\n")
	f.RunPlan = runPlan(2, 1, nil)
	f.ResetCalls()
	e.deployed("--prune", "--yes")
	calls = strings.Join(f.MutatingCalls(), "\n")
	if strings.Index(calls, "service/stop") < strings.Index(calls, "service/create") {
		t.Fatalf("no need to stop first:\n%s", calls)
	}
}

func TestPlanLimitsUnavailable(t *testing.T) {
	e, _ := setupSections(t)
	writeManifest(t, e.dir, head+"containers:\n  - { name: web, image: \"nginx:1\" }\n")
	out, _, _ := e.run("plan", "--json") // an older run
	if strings.Contains(out, "limits") {
		t.Fatalf("an older run must be silent: %s", out)
	}
	e.fake.RunPlanStatus = 503
	out, _, code := e.run("plan", "--json")
	if code != 0 || !strings.Contains(out, "the limits of the plan could not be checked") {
		t.Fatalf("plan: %d %s", code, out)
	}
	e.deployed()
	if out, _, _ := e.run("plan", "--json"); strings.Contains(out, "could not be checked") {
		t.Fatalf("nothing to check: %s", out)
	}
}

func TestContainerEnvPlaceholdersDeploy(t *testing.T) {
	e, _ := setupSections(t)
	f := e.fake
	y := head + "databases: { main: {} }\nbuckets: [uploads]\nconfig: { URL: \"https://x\" }\ncontainers:\n  - name: web\n    image: \"nginx:1\"\n    env:\n      DB: \"${db.main}\"\n      FILES: \"${bucket.uploads}\"\n      INFO: \"${env} ${config.URL} ${other} $${db.main}\"\n"
	writeManifest(t, e.dir, y)
	if _, d := e.detail("container", "web"); !strings.Contains(d, "ids of bucket.uploads, db.main") && !strings.Contains(d, "ids of db.main, bucket.uploads") {
		t.Fatalf("detail: %s", d)
	}
	e.deployed()
	env := f.RunServices[0].Desired["env"].(map[string]any)
	if env["DB"] != f.Databases[0].ID || env["FILES"] != f.Buckets[0].ID || env["INFO"] != "prod https://x ${other} ${db.main}" {
		t.Fatalf("env: %v", env)
	}
	if out, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("second plan: %s", out)
	}
	// pull into the project keeps the text; into an empty folder it writes
	// the placeholders of the ids
	if out, s, code := e.run("pull", "--json"); code != 0 || readFile(t, filepath.Join(e.dir, "hola.yaml")) == "" || !strings.Contains(readFile(t, filepath.Join(e.dir, "hola.yaml")), "${config.URL} ${other} $${db.main}") {
		t.Fatalf("pull: %d %s %s", code, out, s)
	}
	dir := t.TempDir()
	if out, s, code := runIn(t, dir, "pull", "--env", "prod", "--json"); code != 0 {
		t.Fatalf("pull: %s %s", out, s)
	}
	m := readFile(t, filepath.Join(dir, "hola.yaml"))
	if !strings.Contains(m, "DB: ${db.main}") || !strings.Contains(m, "FILES: ${bucket.uploads}") || !strings.Contains(m, "$${db.main}") {
		t.Fatalf("pulled: %s", m)
	}
	if out, s, code := runIn(t, dir, "plan", "--exit-code"); code != 0 {
		t.Fatalf("plan of the pulled manifest: %s %s", out, s)
	}
	// --force after a change in the project keeps the values that are equal
	f.Locked(func() { env["DB"] = "other"; f.RunServices[0].Desired["env"] = env })
	if _, _, code := e.run("pull", "--force"); code != 0 {
		t.Fatal("pull --force")
	}
	if m := readFile(t, filepath.Join(e.dir, "hola.yaml")); !strings.Contains(m, "DB: other") || !strings.Contains(m, "${env} ${config.URL}") {
		t.Fatalf("pull --force: %s", m)
	}
}

func TestQueuesAndKV(t *testing.T) {
	e := setup(t)
	f := e.fake
	writeManifest(t, e.dir, head+"queues: [jobs]\nkv: [sessions]\n")
	f.Queues["busy"], f.Queues["idle"] = 3, 0
	f.KV["data"], f.KV["void"] = []string{"k"}, nil
	for k, want := range map[string]string{"queue jobs": "create", "queue busy": "orphan", "queue idle": "orphan", "kv sessions": "create", "kv data": "orphan"} {
		r, n, _ := strings.Cut(k, " ")
		if a, _ := e.detail(r, n); a != want {
			t.Fatalf("%s: %s", k, a)
		}
	}
	out := e.deployed("--prune", "--yes")
	if !strings.Contains(out, "it has 3 messages: hola only deletes empty ones") || !strings.Contains(out, "it has keys: hola only deletes empty ones") {
		t.Fatalf("deploy: %s", out)
	}
	if string(mustJSON(f.Queues)) != `{"busy":3,"jobs":0}` || string(mustJSON(f.KV)) != `{"data":["k"],"sessions":null}` {
		t.Fatalf("after prune: %v %v", f.Queues, f.KV)
	}
	if out, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("second plan: %s", out)
	}
	// the queues live in memory: after a restart the deploy creates them
	f.Queues = map[string]int{}
	e.deployed()
	if _, ok := f.Queues["jobs"]; !ok {
		t.Fatal("the queue was not created again")
	}
	// emptiness unknown: never deleted
	f.Queues["dunno"], f.NoQueueLen = 0, true
	e.deployed("--prune", "--yes")
	if _, ok := f.Queues["dunno"]; !ok {
		t.Fatal("deleted a queue without knowing if it was empty")
	}
	if a, d := e.detail("queue", "dunno", "--prune"); a != "orphan" || !strings.Contains(d, "does not say if it has messages") {
		t.Fatalf("dunno: %s %s", a, d)
	}
	// keys not declared: no orphans, no calls
	writeManifest(t, e.dir, head)
	if a, _ := e.detail("queue", "dunno"); a != "" {
		t.Fatalf("queue listed without the key: %s", a)
	}
	// pull
	dir := t.TempDir()
	if out, s, code := runIn(t, dir, "pull", "--env", "prod", "--json"); code != 0 {
		t.Fatalf("pull: %s %s", out, s)
	}
	m, err := manifest.Load(filepath.Join(dir, "hola.yaml"))
	if err != nil || strings.Join(m.Queues, ",") != "dunno,jobs" || strings.Join(m.KV, ",") != "data,sessions" {
		t.Fatalf("pulled: %v %+v", err, m)
	}
}

// Somebody writes between the plan and the deletion: the data stays, and
// the deploy goes on and says so.
func TestPruneChecksEmptinessAgain(t *testing.T) {
	e := setup(t)
	f := e.fake
	writeManifest(t, e.dir, head+"queues: []\nkv: []\nlambdas: [{ name: z, method: GET, path: /z, file: z.js }]\n")
	os.WriteFile(filepath.Join(e.dir, "z.js"), []byte("write(1)"), 0o644)
	f.Queues["late"] = 0
	m, _ := manifest.Load(filepath.Join(e.dir, "hola.yaml"))
	c := f.Client()
	st, err := plan.ReadState(t.Context(), c, m, plan.ReadOptions{ProjectID: projectID})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Build(c, m, st, plan.Options{Env: "prod", ProjectID: projectID, Prune: true})
	if err != nil {
		t.Fatal(err)
	}
	f.Locked(func() { f.Queues["late"] = 1 })
	if err := p.Apply(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if f.Queues["late"] != 1 || len(f.Lambdas) != 1 || !strings.Contains(strings.Join(p.Warnings, "\n"), "queue late was not deleted: it has 1 messages") {
		t.Fatalf("queues %v, lambdas %d, warnings %v", f.Queues, len(f.Lambdas), p.Warnings)
	}
}

func TestDevSkipsQueuesAndKV(t *testing.T) {
	e := setup(t)
	writeManifest(t, e.dir, readFile(t, filepath.Join(e.dir, "hola.yaml"))+"\nqueues: [jobs]\nkv: [sessions]\n")
	e.devState()
	out := e.deployed("--env", "dev", "--json")
	ch := decode(t, out)["plan"].(map[string]any)
	if len(e.fake.Queues)+len(e.fake.KV) != 0 || !strings.Contains(out, "hola dev does not run queues or kvnode") || !strings.Contains(string(mustJSON(ch["changes"])), `"skip"`) {
		t.Fatalf("dev: %s", out)
	}
}

func TestStaticHeadersDeploy(t *testing.T) {
	e := setup(t)
	y := readFile(t, filepath.Join(e.dir, "hola.yaml"))
	with := func(h string) string { return strings.Replace(y, "bucket: site }", "bucket: site"+h+" }", 1) }
	headers := func() string {
		for _, raw := range e.fake.Routers {
			var r plan.Router
			json.Unmarshal(raw, &r)
			if r.Type == "static" {
				return string(mustJSON(r.HeadersOut))
			}
		}
		return "no static"
	}
	writeManifest(t, e.dir, with(", headers: { X-Frame-Options: DENY }"))
	e.deployed()
	if headers() != `{"X-Frame-Options":"DENY"}` {
		t.Fatalf("headers: %s", headers())
	}
	if out, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("second plan: %s", out)
	}
	writeManifest(t, e.dir, with(", headers: { X-Frame-Options: SAMEORIGIN, Permissions-Policy: camera=() }"))
	if a, d := e.detail("routers", "routers"); a != "update" || !strings.Contains(d, "static headers +Permissions-Policy ~X-Frame-Options") {
		t.Fatalf("plan: %s %s", a, d)
	}
	e.deployed()
	writeManifest(t, e.dir, y) // not declared: they stay
	if out, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("headers not declared: %s", out)
	}
	dir := t.TempDir()
	runIn(t, dir, "pull", "--env", "prod", "--json")
	m, err := manifest.Load(filepath.Join(dir, "hola.yaml"))
	if err != nil || m.Static == nil || m.Static.Headers["X-Frame-Options"] != "SAMEORIGIN" {
		t.Fatalf("pull: %v %+v", err, m.Static)
	}
	if out, _, code := e.run("pull", "--json"); code != 0 || decode(t, out)["conflicts"] != 0.0 {
		t.Fatalf("not declared is not a conflict: %s", out)
	}
	writeManifest(t, e.dir, with(", headers: {}"))
	if out, _, _ := e.run("pull", "--json"); decode(t, out)["conflicts"] == 0.0 {
		t.Fatalf("declared and different is a conflict: %s", out)
	}
	e.deployed()
	if headers() != "null" && headers() != "{}" {
		t.Fatalf("headers: %s", headers())
	}
}

func TestLambdaInclude(t *testing.T) {
	e := setup(t)
	y := head + "databases: { main: {} }\nlambdas:\n  - { name: a, method: GET, path: /a, file: api/a.js, include: [lib/util.js] }\n  - { name: b, method: GET, path: /b, file: api/b.js, include: [lib/util.js] }\n"
	files := map[string]string{"lib/util.js": "var DB = \"${db.main}\";\nfunction twice(x) { return x * 2; }", "api/a.js": "write(twice(1));\n", "api/b.js": "write(twice(2));\n"}
	put := func(name, data string) {
		os.MkdirAll(filepath.Join(e.dir, filepath.Dir(name)), 0o755)
		os.WriteFile(filepath.Join(e.dir, name), []byte(data), 0o644)
	}
	writeManifest(t, e.dir, y)
	for n, d := range files {
		put(n, d)
	}
	e.deployed()
	code := e.fake.Lambdas[0].Code
	if code != "// hola:include lib/util.js\nvar DB = \""+e.fake.Databases[0].ID+"\";\nfunction twice(x) { return x * 2; }\n// hola:lambda\nwrite(twice(1));\n" {
		t.Fatalf("code: %s", code)
	}
	if out, _, code := e.run("plan", "--exit-code"); code != 0 {
		t.Fatalf("second plan: %s", out)
	}
	// pull keeps the sources, and splits them in an empty folder
	if out, _, code := e.run("pull", "--json"); code != 0 || decode(t, out)["conflicts"] != 0.0 {
		t.Fatalf("pull: %s", out)
	}
	for n, d := range files {
		if readFile(t, filepath.Join(e.dir, n)) != d {
			t.Fatalf("pull changed %s", n)
		}
	}
	dir := t.TempDir()
	if out, s, code := runIn(t, dir, "pull", "--env", "prod", "--json"); code != 0 {
		t.Fatalf("pull: %s %s", out, s)
	}
	if u := readFile(t, filepath.Join(dir, "lib/util.js")); u != files["lib/util.js"]+"\n" || readFile(t, filepath.Join(dir, "api/a.js")) != files["api/a.js"] {
		t.Fatalf("pulled util: %s", u)
	}
	if out, s, code := runIn(t, dir, "plan", "--exit-code"); code != 0 {
		t.Fatalf("plan of the pulled project: %s %s", out, s)
	}

	// a change in the include updates both lambdas
	put("lib/util.js", files["lib/util.js"]+" // v2")
	for _, n := range []string{"a", "b"} {
		if a, _ := e.detail("lambda", n); a != "update" {
			t.Fatalf("lambda %s: %s", n, a)
		}
	}
	// errors name the file and the line
	put("lib/util.js", "var ok = 1;\nvar x = ;\n")
	out, _, exit := e.run("validate", "--json")
	if exit != ExitUsage || strings.Count(out, "lib/util.js: Line 2:9") != 1 {
		t.Fatalf("error in the include: %s", out)
	}
	put("lib/util.js", files["lib/util.js"])
	put("api/a.js", "write(1);\nlet twice = 3;\n")
	out, _, _ = e.run("validate", "--json")
	if !strings.Contains(out, "that is api/a.js:2:5") {
		t.Fatalf("error between files: %s", out)
	}
}

// The paths of a bundle come from the project: pull must not write outside
// the directory nor over hidden files.
func TestPullOfUnsafeIncludes(t *testing.T) {
	for _, inc := range []string{"../out.js", "/tmp/out.js", ".git/hooks/x.js", "lib/x.sh", "lnk/x.js"} {
		e := setup(t)
		code := "// hola:include " + inc + "\nvar a = 1;\n// hola:lambda\nwrite(a);\n"
		writeManifest(t, e.dir, head+"lambdas: [{ name: z, method: GET, path: /z, file: z.js }]\n")
		os.WriteFile(filepath.Join(e.dir, "z.js"), []byte(code), 0o644)
		e.deployed()
		dir := filepath.Join(t.TempDir(), "p")
		outside := t.TempDir()
		os.MkdirAll(dir, 0o755)
		os.Symlink(outside, filepath.Join(dir, "lnk"))
		out, _, exit := runIn(t, dir, "pull", "--env", "prod", "--json")
		if exit != 0 || !strings.Contains(out, "not written") || readFile(t, filepath.Join(dir, "api", "z.js")) != code {
			t.Fatalf("%s: %d %s", inc, exit, out)
		}
		if list, _ := os.ReadDir(outside); len(list) != 0 {
			t.Fatalf("%s: written through a symlink", inc)
		}
	}
}

func TestMCPRoutesLimitsAndIncludes(t *testing.T) {
	m := setupMCP(t)
	m.mustCall("hola_deploy", map[string]any{"confirm": true})
	os.WriteFile(filepath.Join(m.dir, "p.js"), []byte("write(1)"), 0o644)
	probe := head + "lambdas: [{ name: p, method: GET, path: /p, file: p.js }]\n"
	writeManifest(t, m.dir, strings.Replace(probe, "project: shop", "project: secuenciador", 1)+"queues: [jobs]\ncontainers: [{ name: web, image: \"nginx:1\" }]\n")
	m.fake.RunPlan = runPlan(1, 1, nil)
	p := m.mustCall("hola_plan", nil)
	if n := len(p["routes"].(map[string]any)["kept"].([]any)); n != 2 {
		t.Fatalf("routes: %v", p["routes"])
	}
	if n := len(p["limits"].(map[string]any)["exceeded"].([]any)); n != 1 {
		t.Fatalf("limits: %v", p["limits"])
	}
	m.fake.ResetCalls()
	m.mustFail("hola_deploy", map[string]any{"confirm": true}, "plan_limit")
	if c := m.fake.MutatingCalls(); len(c) != 0 {
		t.Fatalf("changes: %v", c)
	}
	m.fake.RunPlan = nil
	m.fake.Queues["q1"] = 0
	if r := m.mustCall("hola_resources", nil); string(mustJSON(r["queues"])) != `["q1"]` || string(mustJSON(r["kv"])) != `[]` {
		t.Fatalf("resources: %v", r)
	}
	// includes are confined to the working directory
	out := filepath.Join(filepath.Dir(m.dir), "secret-include.js")
	os.WriteFile(out, []byte("var a = 1;"), 0o644)
	defer os.Remove(out)
	writeManifest(t, m.dir, strings.Replace(probe, "file: p.js", "file: p.js, include: [../secret-include.js]", 1))
	if r, failed := m.call("hola_plan", nil); !failed {
		t.Fatalf("include outside the directory accepted: %v", r)
	}
}

func TestDevWatchesIncludes(t *testing.T) {
	d := &devDeployer{path: filepath.Join(t.TempDir(), "hola.yaml")}
	m := &manifest.Manifest{Dir: filepath.Dir(d.path), Lambdas: []manifest.Lambda{{File: "a.js", Include: []string{"lib/u.js"}}}}
	d.setWatch(m)
	if !strings.Contains(strings.Join(d.watch, "\n"), filepath.Join(m.Dir, "lib", "u.js")) {
		t.Fatalf("watch: %v", d.watch)
	}
}
