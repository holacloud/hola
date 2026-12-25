package plan

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/holacloud/hola/internal/manifest"
)

func raws(t *testing.T, s ...string) []json.RawMessage {
	var out []json.RawMessage
	for _, x := range s {
		if !json.Valid([]byte(x)) {
			t.Fatalf("bad json %s", x)
		}
		out = append(out, json.RawMessage(x))
	}
	return out
}

func lambdas(paths ...string) []manifest.Lambda {
	var out []manifest.Lambda
	for i, p := range paths {
		out = append(out, manifest.Lambda{Name: string(rune('a' + i)), Method: "GET", Path: p})
	}
	return out
}

func TestLambdaRoutePaths(t *testing.T) {
	m := &manifest.Manifest{Lambdas: lambdas("/api/patterns", "/api/patterns/{id}", "/whoami", "/api/patterns/{id}/x")}
	if got := LambdaRoutePaths(m); !reflect.DeepEqual(got, []string{"/"}) {
		t.Fatalf("without static: %v", got)
	}
	m.Static = &manifest.Static{Dir: "public"}
	if got := LambdaRoutePaths(m); !reflect.DeepEqual(got, []string{"/api/patterns", "/whoami"}) {
		t.Fatalf("with static: %v", got)
	}
	if got := LambdaRoutePaths(&manifest.Manifest{}); got != nil {
		t.Fatalf("no lambdas: %v", got)
	}
}

const lambdaRouter = `{"type":"LAMBDA","hosts":[{"name":"a.hola.cloud","verified":true,"creation_timestamp":5}],"HeadersIn":{"X-K":"v"},"HeadersOut":null,"config":{}}`

func TestDesiredRoutersStaticAndLambdas(t *testing.T) {
	proxy := `{"type":"proxy","hosts":[{"name":"b.example.com","verified":true}],"paths":["/"],"config":{"destination":"https://x.org"}}`
	m := &manifest.Manifest{Static: &manifest.Static{Dir: "public", SPA: true}, Lambdas: lambdas("/api/items", "/api/items/{id}")}
	res, err := DesiredRouters(raws(t, lambdaRouter, proxy), m, "bucket-1", RouterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed() || !res.Managed {
		t.Fatal("must change")
	}
	if string(res.Routers[0]) != proxy {
		t.Fatalf("unmanaged router not kept verbatim: %s", res.Routers[0])
	}
	if len(res.Routers) != 3 {
		t.Fatalf("routers: %d", len(res.Routers))
	}
	var static, lambda Router
	json.Unmarshal(res.Routers[1], &static)
	json.Unmarshal(res.Routers[2], &lambda)
	if static.Type != "static" || len(static.Hosts) != 1 || static.Hosts[0].Name != "a.hola.cloud" || !static.Hosts[0].Verified || static.Hosts[0].CreationTimestamp != 5 {
		t.Fatalf("static router hosts (the proxy host serves /): %+v", static)
	}
	if static.Config["bucket"] != "bucket-1" || static.Config["spa"] != true || static.Config["index"] != "index.html" || static.Config["root"] != "" || !reflect.DeepEqual(static.Paths, []string{"/"}) {
		t.Fatalf("static config: %+v", static)
	}
	if lambda.Type != "lambda" || !reflect.DeepEqual(lambda.Paths, []string{"/api/items"}) || len(lambda.Hosts) != 2 || lambda.HeadersIn["X-K"] != "v" {
		t.Fatalf("lambda router: %+v", lambda)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "b.example.com: path / is served by a proxy router") {
		t.Fatalf("warnings: %v", res.Warnings)
	}
	// applying the result again is a no-op
	again, err := DesiredRouters(res.Routers, m, "bucket-1", RouterOptions{})
	if err != nil || again.Changed() {
		t.Fatalf("not idempotent: %v\n%v\n%v", err, again.Before, again.After)
	}
}

func TestDesiredRoutersLambdaOnlyMatchesLegacyRouter(t *testing.T) {
	m := &manifest.Manifest{Lambdas: lambdas("/whoami")}
	res, err := DesiredRouters(raws(t, lambdaRouter), m, "", RouterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed() {
		t.Fatalf("a lambda router without paths is the same as paths [/]: %v -> %v", res.Before, res.After)
	}
}

func TestDesiredRoutersNothingToRoute(t *testing.T) {
	cur := raws(t, lambdaRouter)
	res, err := DesiredRouters(cur, &manifest.Manifest{}, "", RouterOptions{})
	if err != nil || res.Managed || res.Changed() || !reflect.DeepEqual(res.Routers, cur) {
		t.Fatalf("routers must be left alone: %+v %v", res, err)
	}
}

func TestDesiredRoutersPathTakenOnEveryHost(t *testing.T) {
	proxy := `{"type":"proxy","hosts":[{"name":"a.hola.cloud","verified":true}],"paths":["/api/items/"],"config":{"destination":"https://x.org"}}`
	m := &manifest.Manifest{Static: &manifest.Static{Dir: "public"}, Lambdas: lambdas("/api/items/{id}", "/whoami")}
	res, err := DesiredRouters(raws(t, proxy), m, "b", RouterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, v := range res.After {
		paths = append(paths, v.Type+":"+strings.Join(v.Paths, ","))
	}
	if !reflect.DeepEqual(paths, []string{"static:/", "lambda:/whoami"}) {
		t.Fatalf("after: %v", paths)
	}
}

func TestDesiredRoutersSkipsUnverifiedHosts(t *testing.T) {
	cur := `{"type":"","hosts":[{"name":"a.hola.cloud","verified":true},{"name":"new.example.com","verified":false}],"config":null}`
	m := &manifest.Manifest{Static: &manifest.Static{Dir: "public", Path: "/app/"}, Lambdas: lambdas("/app2/{x}")}
	res, err := DesiredRouters(raws(t, cur), m, "b", RouterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range res.After {
		if !reflect.DeepEqual(v.Hosts, []string{"a.hola.cloud"}) {
			t.Fatalf("unverified host routed: %+v", v)
		}
	}
	if res.After[0].Paths[0] != "/app" || res.After[1].Paths[0] != "/app2" {
		t.Fatalf("paths not normalized: %+v", res.After)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "new.example.com is not verified") {
		t.Fatalf("warnings: %v", res.Warnings)
	}
}

func TestVerifiedHosts(t *testing.T) {
	got := VerifiedHosts(raws(t,
		`{"type":"proxy","hosts":[{"name":"p.example.com","verified":true}]}`,
		`{"type":"","hosts":[{"name":"x.hola.cloud","verified":false},{"name":"A.hola.cloud","verified":true}]}`,
	))
	if !reflect.DeepEqual(got, []string{"a.hola.cloud", "p.example.com"}) {
		t.Fatal(got)
	}
}

func TestLocalFilesAndContentType(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"index.html", "css/app.css", ".git/config", ".DS_Store", ".well-known/security.txt", "x~"} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), []byte(p), 0o644)
	}
	files, err := LocalFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	if !reflect.DeepEqual(names, []string{".well-known/security.txt", "css/app.css", "index.html"}) {
		t.Fatal(names)
	}
	if len(files[2].Sha256) != 64 || files[2].Size != int64(len("index.html")) {
		t.Fatal(files[2].Sha256)
	}
	for name, want := range map[string]string{"a.html": "text/html; charset=utf-8", "a.CSS": "text/css; charset=utf-8", "a.js": "text/javascript; charset=utf-8", "a.png": "image/png", "a.unknownext": "application/octet-stream"} {
		if got := ContentType(name); got != want {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestDesiredRoutersContainers(t *testing.T) {
	other := `{"type":"container","hosts":[{"name":"a.hola.cloud","verified":true}],"paths":["/other"],"config":{"service":"hand-made"}}`
	mine := `{"type":"container","hosts":[{"name":"a.hola.cloud","verified":true}],"paths":["/old"],"config":{"service":"api"}}`
	m := &manifest.Manifest{Containers: []manifest.Container{{Name: "api", Path: "/svc/"}, {Name: "worker"}}}
	res, err := DesiredRouters(raws(t, lambdaRouter, other, mine), m, "", RouterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Managed || !res.Changed() || len(res.Routers) != 3 {
		t.Fatalf("routers: %d %v", len(res.Routers), res.After)
	}
	// without static or lambdas the lambda router is not hola's: kept as is
	if string(res.Routers[0]) != lambdaRouter || string(res.Routers[1]) != other {
		t.Fatalf("unmanaged routers not kept: %s", res.Routers)
	}
	var c Router
	json.Unmarshal(res.Routers[2], &c)
	if c.Type != "container" || !reflect.DeepEqual(c.Paths, []string{"/svc"}) || c.Config["service"] != "api" || len(c.Hosts) != 1 {
		t.Fatalf("container router: %+v", c)
	}
	// no path: its router is removed
	m.Containers[0].Path = ""
	res, _ = DesiredRouters(raws(t, lambdaRouter, other, mine), m, "", RouterOptions{})
	if len(res.Routers) != 2 || !res.Changed() {
		t.Fatalf("router of a container without path not removed: %s", res.Routers)
	}
	// nothing of the manifest routed: routers left alone
	res, _ = DesiredRouters(raws(t, lambdaRouter, other), m, "", RouterOptions{})
	if res.Changed() || len(res.Routers) != 2 {
		t.Fatalf("changed: %s", res.Routers)
	}
}
