package plan

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

const hostA = `{"name":"a.hola.cloud","verified":true,"creation_timestamp":5}`

func router(kind, paths, config string) string {
	return fmt.Sprintf(`{"type":%q,"hosts":[%s],"paths":%s,"config":%s}`, kind, hostA, paths, config)
}

// orphans builds lambdas from "name path" pairs.
func orphans(list ...string) []platform.Lambda {
	var out []platform.Lambda
	for _, s := range list {
		name, path, _ := strings.Cut(s, " ")
		out = append(out, platform.Lambda{ID: "id-" + name, Name: name, Method: "GET", Path: path})
	}
	return out
}

func shape(vs []RouterView) string {
	var out []string
	for _, v := range vs {
		out = append(out, v.Type+":"+strings.Join(v.Paths, ","))
	}
	return strings.Join(out, " ")
}

func routes(rs []Route) string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Type+" "+r.Path+" ("+r.For+")")
	}
	return strings.Join(out, "; ")
}

func desired(t *testing.T, cur []json.RawMessage, m *manifest.Manifest, bucket string, o RouterOptions) *RoutersResult {
	t.Helper()
	res, err := DesiredRouters(cur, m, bucket, o)
	if err != nil {
		t.Fatal(err)
	}
	// Glue refuses two routers for the same path of a host
	seen := map[hostPath]bool{}
	for _, raw := range res.Routers {
		var r Router
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		if len(r.Paths) > maxRouterPaths {
			t.Fatalf("router with %d paths", len(r.Paths))
		}
		for _, h := range r.Hosts {
			for _, p := range normPaths(r.Paths) {
				if seen[hostPath{h.Name, p}] {
					t.Fatalf("duplicated route %s%s: %s", h.Name, p, res.Routers)
				}
				seen[hostPath{h.Name, p}] = true
			}
		}
	}
	// and the result is stable
	again, err := DesiredRouters(res.Routers, m, bucket, o)
	if err != nil || again.Changed() {
		t.Fatalf("not stable (%v): %s -> %s", err, shape(again.Before), shape(again.After))
	}
	return res
}

var site = map[string]string{"b1": "site"}

// The case of the report: a manifest with one lambda deployed to a project
// with a static site and other lambdas.
func TestOrphanRoutesAreKeptUntilPrune(t *testing.T) {
	static := router("static", `["/"]`, `{"bucket":"b1","root":"","index":"index.html","spa":false,"extra":1}`)
	cur := raws(t, static, router("lambda", `["/api/pages","/i","/p"]`, `{}`))
	m := &manifest.Manifest{Lambdas: lambdas("/api/probe")}
	o := RouterOptions{Buckets: site, OrphanLambdas: orphans("pages /api/pages", "page /api/pages/{id}", "image /i/{name}")}
	res := desired(t, cur, m, "", o)
	// /p has no lambda behind any more: it goes
	if got := shape(res.After); got != "static:/ lambda:/api/pages,/api/probe,/i" {
		t.Fatalf("after: %s", got)
	}
	if string(res.Routers[0]) != static {
		t.Fatalf("the kept static router changed: %s", res.Routers[0])
	}
	if got := routes(res.Routes.Kept); got != "static / (bucket site); lambda /api/pages (lambda page, pages); lambda /i (lambda image)" {
		t.Fatalf("kept: %s", got)
	}
	if len(res.Routes.Removed) != 0 {
		t.Fatalf("removed: %v", res.Routes.Removed)
	}

	o.Prune = true
	res = desired(t, cur, m, "", o)
	if got := shape(res.After); got != "lambda:/" {
		t.Fatalf("after prune: %s", got)
	}
	if got := routes(res.Routes.Removed); got != "static / (bucket site); lambda /api/pages (lambda page, pages); lambda /i (lambda image)" || len(res.Routes.Kept) != 0 {
		t.Fatalf("prune removes: %s, keeps %v", got, res.Routes.Kept)
	}
}

func TestStaleRoutesGo(t *testing.T) {
	cur := raws(t,
		router("static", `["/old"]`, `{"bucket":"b1","root":"","index":"index.html","spa":false}`),
		router("lambda", `["/a","/gone"]`, `{}`))
	// lambda a moved from /a to /b, static from /old to /new; the lambda of
	// /gone was deleted
	m := &manifest.Manifest{Static: &manifest.Static{Dir: "public", Path: "/new"}, Lambdas: lambdas("/b")}
	res := desired(t, cur, m, "b1", RouterOptions{Buckets: site})
	if got := shape(res.After); got != "static:/new lambda:/b" {
		t.Fatalf("after: %s", got)
	}
	if got := routes(res.Routes.Removed); got != "static /old (bucket site)" || len(res.Routes.Kept) != 0 {
		t.Fatalf("routes: %+v", res.Routes)
	}
	// a static router whose bucket was deleted needs no route
	res = desired(t, cur, &manifest.Manifest{Lambdas: lambdas("/b")}, "", RouterOptions{Buckets: map[string]string{"other": "x"}})
	if got := shape(res.After); got != "lambda:/" {
		t.Fatalf("after the bucket was deleted: %s", got)
	}
}

func TestOrphansAreNotExposed(t *testing.T) {
	// the lambda "hidden" is not served now: a deploy does not publish it
	cur := raws(t, router("static", `["/"]`, `{"bucket":"b1"}`), router("lambda", `["/api"]`, `{}`))
	m := &manifest.Manifest{Static: &manifest.Static{Dir: "public"}, Lambdas: lambdas("/api/{x}")}
	res := desired(t, cur, m, "b1", RouterOptions{Buckets: site, OrphanLambdas: orphans("hidden /hidden", "shown /api/shown")})
	if got := shape(res.After); got != "static:/ lambda:/api" || len(res.Routes.Kept) != 0 {
		t.Fatalf("after: %s, kept %v", got, res.Routes.Kept)
	}
}

func TestManifestRoutesWinOverOrphans(t *testing.T) {
	// a lambda of the manifest takes the path of the orphan site
	static := router("static", `["/","/docs"]`, `{"bucket":"b1"}`)
	m := &manifest.Manifest{Lambdas: lambdas("/{page}", "/api/x")}
	res := desired(t, raws(t, static), m, "", RouterOptions{Buckets: site})
	if got := shape(res.After); got != "static:/docs lambda:/,/api/x" {
		t.Fatalf("after: %s", got)
	}
	if got := routes(res.Routes.Kept); got != "static /docs (bucket site)" {
		t.Fatalf("kept: %s", got)
	}
	if len(res.Routes.Removed) != 1 || res.Routes.Removed[0].Path != "/" || res.Routes.Removed[0].Reason != "hola.yaml serves that path with the lambdas" {
		t.Fatalf("removed: %+v", res.Routes.Removed)
	}
	// nothing of the site left: a single lambda router at /
	res = desired(t, raws(t, router("static", `["/"]`, `{"bucket":"b1"}`)), m, "", RouterOptions{Buckets: site})
	if got := shape(res.After); got != "lambda:/" {
		t.Fatalf("after: %s", got)
	}
	// a container takes the path of an orphan lambda, and one below it is
	// still answered by the lambda, with a warning
	m = &manifest.Manifest{Containers: []manifest.Container{{Name: "web", Path: "/api"}}}
	res = desired(t, raws(t, router("lambda", `["/"]`, `{}`)), m, "", RouterOptions{OrphanLambdas: orphans("root /{x}", "api /api/{id}", "sub /api/sub")})
	if got := shape(res.After); got != "lambda:/,/api/sub container:/api" {
		t.Fatalf("only a container in the manifest: %s", got)
	}
	// a container that touches no path of the lambdas leaves them alone
	res = desired(t, raws(t, lambdaRouter), m, "", RouterOptions{OrphanLambdas: orphans("other /other")})
	if got := shape(res.After); got != "container:/api" || string(res.Routers[0]) != lambdaRouter {
		t.Fatalf("lambda router not left alone: %s", got)
	}
	m.Lambdas = lambdas("/me")
	res = desired(t, raws(t, router("lambda", `["/"]`, `{}`)), m, "", RouterOptions{OrphanLambdas: orphans("root /{x}", "api /api/{id}", "sub /api/sub")})
	if got := shape(res.After); got != "lambda:/,/api/sub container:/api" {
		t.Fatalf("after: %s", got)
	}
	if got := routes(res.Routes.Removed); got != "lambda /api (lambda api)" {
		t.Fatalf("removed: %s", got)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "/api/sub is inside the path of container web") {
		t.Fatalf("warnings: %v", res.Warnings)
	}
}

func TestContainerTakesThePathOfTheDefaultRouter(t *testing.T) {
	// new projects have a lambda router at /, needed by nobody
	m := &manifest.Manifest{Containers: []manifest.Container{{Name: "web", Path: "/"}}}
	res := desired(t, raws(t, lambdaRouter), m, "", RouterOptions{OrphanLambdas: orphans("api /api/{id}")})
	if got := shape(res.After); got != "lambda:/api container:/" {
		t.Fatalf("after: %s", got)
	}
	var l Router
	json.Unmarshal(res.Routers[0], &l)
	if l.HeadersIn["X-K"] != "v" {
		t.Fatalf("headers of the lambda router lost: %+v", l)
	}
	res = desired(t, raws(t, lambdaRouter), m, "", RouterOptions{})
	if got := shape(res.After); got != "container:/" {
		t.Fatalf("after: %s", got)
	}
}

func TestContainerOutsideTheManifestAtRoot(t *testing.T) {
	// git deploys leave the containers out: the lambdas keep their prefixes
	cur := raws(t, router("container", `["/"]`, `{"service":"web"}`), router("lambda", `["/api/x"]`, `{}`))
	res := desired(t, cur, &manifest.Manifest{Lambdas: lambdas("/api/x")}, "", RouterOptions{})
	if res.Changed() || len(res.Warnings) != 0 {
		t.Fatalf("changed: %s -> %s %v", shape(res.Before), shape(res.After), res.Warnings)
	}
	// a manifest without static nor lambdas changes nothing, and says what
	// is served for the orphans
	res = desired(t, raws(t, router("static", `["/"]`, `{"bucket":"b1"}`), router("lambda", `["/api"]`, `{}`)), &manifest.Manifest{}, "", RouterOptions{Buckets: site, OrphanLambdas: orphans("x /api/x")})
	if got := routes(res.Routes.Kept); res.Managed || got != "static / (bucket site); lambda /api/x (lambda x)" {
		t.Fatalf("kept: %s", got)
	}
	res = desired(t, cur, &manifest.Manifest{Lambdas: lambdas("/api/x")}, "", RouterOptions{OrphanContainers: []string{"web"}})
	if got := routes(res.Routes.Kept); got != "container / (container web)" {
		t.Fatalf("kept: %s", got)
	}
}

func TestPruneNeverLosesAHost(t *testing.T) {
	cur := raws(t, router("static", `["/"]`, `{"bucket":"b1"}`))
	res := desired(t, cur, &manifest.Manifest{}, "", RouterOptions{Prune: true, Buckets: site})
	if got := shape(res.After); got != "lambda:/" || res.After[0].Hosts[0] != "a.hola.cloud" {
		t.Fatalf("after: %s", got)
	}
	if got := routes(res.Routes.Removed); got != "static / (bucket site)" {
		t.Fatalf("removed: %s", got)
	}
}

func TestManyOrphanPathsAreSplit(t *testing.T) {
	var list []string
	for i := 0; i < 45; i++ {
		list = append(list, fmt.Sprintf("l%02d /x%02d", i, i))
	}
	m := &manifest.Manifest{Static: &manifest.Static{Dir: "public"}}
	res := desired(t, raws(t, lambdaRouter), m, "b1", RouterOptions{Buckets: site, OrphanLambdas: orphans(list...)})
	if len(res.Routers) != 4 || len(res.Routes.Kept) != 45 {
		t.Fatalf("routers: %d, kept %d", len(res.Routers), len(res.Routes.Kept))
	}
}

func TestKeptStaticDropsOnlyWhatChanges(t *testing.T) {
	cur := `{"type":"static","hosts":[` + hostA + `,{"name":"new.example.com","verified":false}],"paths":["/"],"HeadersOut":{"X-A":"1"},"config":{"bucket":"b1","custom":true}}`
	res := desired(t, raws(t, cur), &manifest.Manifest{Lambdas: lambdas("/api/x")}, "", RouterOptions{Buckets: site})
	var r Router
	json.Unmarshal(res.Routers[0], &r)
	if len(r.Hosts) != 1 || !r.Hosts[0].Verified || r.HeadersOut["X-A"] != "1" || r.Config["custom"] != true {
		t.Fatalf("static: %+v", r)
	}
}

func TestStaticHeaders(t *testing.T) {
	cur := raws(t, `{"type":"static","hosts":[`+hostA+`],"paths":["/"],"HeadersOut":{"x-frame-options":"DENY","X-Old":"1"},"config":{"bucket":"b1","root":"","index":"index.html","spa":false}}`)
	s := &manifest.Static{Dir: "public"}
	m := &manifest.Manifest{Static: s}
	headers := func(res *RoutersResult) map[string]string {
		var r Router
		json.Unmarshal(res.Routers[0], &r)
		return r.HeadersOut
	}
	// absent: the router keeps its headers
	res := desired(t, cur, m, "b1", RouterOptions{Buckets: site})
	if res.Changed() || len(headers(res)) != 2 {
		t.Fatalf("absent headers: %v", headers(res))
	}
	// declared: the whole truth
	s.Headers = map[string]string{"X-Frame-Options": "SAMEORIGIN", "Content-Security-Policy": "default-src 'self'"}
	res = desired(t, cur, m, "b1", RouterOptions{Buckets: site})
	if !res.Changed() || !reflect.DeepEqual(headers(res), s.Headers) {
		t.Fatalf("declared headers: %v", headers(res))
	}
	if d := headersDiff(res.Before, res.After); d != "+Content-Security-Policy ~X-Frame-Options -X-Old" {
		t.Fatalf("diff: %s", d)
	}
	// the case of the names is not a change
	s.Headers = map[string]string{"X-FRAME-options": "DENY", "x-old": "1"}
	if res = desired(t, cur, m, "b1", RouterOptions{Buckets: site}); res.Changed() {
		t.Fatal("the case of a header name is not a change")
	}
	s.Headers = map[string]string{}
	if res = desired(t, cur, m, "b1", RouterOptions{Buckets: site}); !res.Changed() || len(headers(res)) != 0 {
		t.Fatalf("headers: {} must remove them: %v", headers(res))
	}
}
