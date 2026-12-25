package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The report: another folder of the same project deploys a manifest with
// one lambda. Nothing that worked may stop working without --prune.
func TestDeployOfAPartialManifestKeepsTheSite(t *testing.T) {
	e := setup(t)
	if _, s, code := e.run("deploy"); code != 0 {
		t.Fatal(s)
	}
	dir := t.TempDir()
	writeManifest(t, dir, "project: secuenciador\nenvironments: { prod: { project_id: "+projectID+" } }\nlambdas: [{ name: probe, method: GET, path: /api/probe, file: probe.js }]\n")
	os.WriteFile(filepath.Join(dir, "probe.js"), []byte("write('x')"), 0o644)

	out, _, code := runIn(t, dir, "plan")
	if code != 0 || !strings.Contains(out, "routes kept for resources that are not in the manifest (--prune stops serving them):\n      static / on app-1.hola.test (bucket site)\n      lambda /api/patterns on app-1.hola.test (lambda secuenciador-load, secuenciador-save)\n") {
		t.Fatalf("plan: %d %s", code, out)
	}
	if out, s, code := runIn(t, dir, "deploy", "--json"); code != 0 {
		t.Fatalf("deploy: %s %s", out, s)
	}
	routers := string(mustJSON(e.fake.Routers))
	if !strings.Contains(routers, `"type":"static"`) || !strings.Contains(routers, `"paths":["/api/patterns","/api/probe"]`) {
		t.Fatalf("routers: %s", routers)
	}
	if out, _, code := runIn(t, dir, "plan", "--exit-code"); code != 0 {
		t.Fatalf("second plan: %s", out)
	}

	out, _, _ = runIn(t, dir, "plan", "--prune", "--json")
	r := decode(t, out)["routes"].(map[string]any)
	if len(r["kept"].([]any)) != 0 || len(r["removed"].([]any)) != 2 {
		t.Fatalf("prune: %v", r)
	}
	if out, s, code := runIn(t, dir, "deploy", "--prune", "--yes"); code != 0 || !strings.Contains(out, "routes that STOP being served:\n      static / ") {
		t.Fatalf("prune: %s %s", out, s)
	}
	if routers := string(mustJSON(e.fake.Routers)); strings.Contains(routers, "static") || strings.Contains(routers, "patterns") {
		t.Fatalf("routers after prune: %s", routers)
	}
	if len(e.fake.Buckets) != 1 || len(e.fake.Buckets[0].Files) == 0 {
		t.Fatal("the files of the site must stay")
	}
}

// --prune that only stops serving routes needs --yes like any deletion.
func TestPruneOfARouteNeedsConfirmation(t *testing.T) {
	e := setup(t)
	if _, s, code := e.run("deploy"); code != 0 {
		t.Fatal(s)
	}
	m := readFile(t, filepath.Join(e.dir, "hola.yaml"))
	i := strings.Index(m, "static:")
	j := i + strings.Index(m[i:], "\n\n")
	writeManifest(t, e.dir, m[:i]+m[j:])
	out, _, code := e.run("deploy", "--prune", "--json")
	if code != ExitConfirm || !strings.Contains(out, "stops serving 1 routes") {
		t.Fatalf("prune without --yes: %d %s", code, out)
	}
}
