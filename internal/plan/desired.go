package plan

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// Limits of Glue for the paths of a router (serviceprojects).
const (
	maxRouterPaths   = 20
	maxRouterPathLen = 200
)

// hostPath is one route: a path prefix of a host (lowercase).
type hostPath struct{ host, path string }

// target is what serves a route.
type target struct {
	kind string // router type
	id   string // bucket id or run service
	name string // for messages: "the lambdas", "container api"...
}

// routeTable is who serves each route, as Glue decides it: per host, the
// longest matching prefix wins.
type routeTable map[hostPath]target

func (t routeTable) match(host, path string) (target, bool) {
	for p := path; ; {
		if to, ok := t[hostPath{host, p}]; ok {
			return to, true
		}
		if p == "/" {
			return target{}, false
		}
		p = manifest.NormalizeRoutePath(p[:strings.LastIndex(p, "/")+1])
	}
}

func (t routeTable) add(r Router) {
	to := target{kind: NormalizeType(r.Type)}
	switch to.kind {
	case "static":
		to.id, _ = r.Config["bucket"].(string)
	case "container":
		to.id = containerService(r)
	}
	for _, h := range r.Hosts {
		for _, p := range normPaths(r.Paths) {
			t[hostPath{strings.ToLower(h.Name), p}] = to
		}
	}
}

// validRoutePath tells whether Glue accepts p as the path of a router.
func validRoutePath(p string) bool {
	return strings.HasPrefix(p, "/") && len(p) <= maxRouterPathLen && !strings.Contains(p, "..") && !strings.ContainsAny(p, "?#\\%") &&
		strings.IndexFunc(p, func(r rune) bool { return r <= ' ' || r == 0x7f }) < 0
}

// orphanLambdas are the lambdas of the project that the manifest does not
// manage: other names, and the extra copies of a duplicated name.
func orphanLambdas(all []platform.Lambda, m *manifest.Manifest) []platform.Lambda {
	managed := map[string]bool{}
	for _, l := range m.Lambdas {
		managed[l.Name] = true
	}
	var out []platform.Lambda
	for _, l := range all {
		if managed[l.Name] {
			managed[l.Name] = false // only the first of its name
			continue
		}
		out = append(out, l)
	}
	return out
}

// routeList collects routes, merging the hosts of the same one.
type routeList struct {
	index map[string]int
	list  []Route
}

func (l *routeList) add(host string, r Route) {
	key := r.Type + "\x00" + r.Path + "\x00" + r.For + "\x00" + r.Reason
	if l.index == nil {
		l.index = map[string]int{}
	}
	i, ok := l.index[key]
	if !ok {
		i = len(l.list)
		l.index[key] = i
		l.list = append(l.list, r)
	}
	if !contains(l.list[i].Hosts, host) {
		l.list[i].Hosts = append(l.list[i].Hosts, host)
	}
}

func (l *routeList) sorted() []Route {
	out := append([]Route{}, l.list...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// DesiredRouters computes the routers of the project for the manifest.
//
// Owned by hola, and rebuilt from the manifest:
//   - the static and lambda routers, when the manifest has static or
//     lambdas, with --prune, or when a container of the manifest takes a
//     path they serve: one static router (static.path) and lambda routers
//     (LambdaRoutePaths);
//   - the container routers of the containers of the manifest, one per
//     container with a path, and with --prune those of orphan containers.
//
// Every other router (proxy, other containers...) is kept as it is.
//
// Without --prune, what the orphans serve now stays served: the static
// routers when the manifest has no static (while their bucket exists), and
// the paths of the orphan lambdas that a lambda router serves now. A route
// is kept because a live orphan needs it, never because it was there: the
// old path of a lambda or of static that moved goes away. A route of the
// manifest wins over an orphan's route with the same path. With --prune no
// route is kept: the static router goes even when its bucket stays (a
// bucket with files is never deleted), because a router holds no data and
// the site is not in the manifest.
//
// Managed routers use every verified host of the project (API keys can only
// route verified hosts), except where an unmanaged router already serves the
// same path. A verified host never ends without routers: Glue would forget
// it, so it gets a default lambda router back.
func DesiredRouters(current []json.RawMessage, m *manifest.Manifest, bucketID string, o RouterOptions) (*RoutersResult, error) {
	res := &RoutersResult{}
	all := make([]Router, len(current))
	var hosts, verified []Host
	seenHost := map[string]bool{}
	now := routeTable{}
	for i, raw := range current {
		if err := json.Unmarshal(raw, &all[i]); err != nil {
			return nil, fmt.Errorf("router %d: %w", i, err)
		}
		now.add(all[i])
		for _, h := range all[i].Hosts {
			if n := strings.ToLower(h.Name); !seenHost[n] {
				seenHost[n] = true
				hosts = append(hosts, h)
			}
		}
	}
	for _, h := range hosts {
		res.Hosts = append(res.Hosts, h.Name)
		if h.Verified {
			verified = append(verified, h)
		}
	}

	containers := map[string]bool{}
	var routed []manifest.Container
	for _, c := range m.Containers {
		containers[c.Name] = true
		if c.RoutePath() != "" {
			routed = append(routed, c)
		}
	}
	ownsContainer := func(service string) bool {
		return containers[service] || o.Prune && contains(o.OrphanContainers, service)
	}
	ownsSite := m.Static != nil || len(m.Lambdas) > 0 || o.Prune
	for _, c := range routed {
		for _, h := range verified {
			if to, ok := now[hostPath{strings.ToLower(h.Name), c.RoutePath()}]; ok && Managed(to.kind) {
				ownsSite = true // the container takes that path
			}
		}
	}
	// or a path below it that an orphan lambda answers now
	withContainers := routeTable{}
	for hp, to := range now {
		withContainers[hp] = to
	}
	for _, c := range routed {
		for _, h := range verified {
			withContainers[hostPath{strings.ToLower(h.Name), c.RoutePath()}] = target{kind: "container"}
		}
	}
	for _, l := range o.OrphanLambdas {
		p := manifest.NormalizeRoutePath(manifest.RoutePrefix(l.Path))
		for _, h := range verified {
			host := strings.ToLower(h.Name)
			if to, ok := now.match(host, p); ok && to.kind == "lambda" {
				if to, _ := withContainers.match(host, p); to.kind != "lambda" {
					ownsSite = true
				}
			}
		}
	}

	var unmanagedRaw []json.RawMessage
	var managed []Router
	var managedRaw []json.RawMessage
	foreign := routeTable{}
	for i, r := range all {
		owned := ownsSite && Managed(r.Type)
		if NormalizeType(r.Type) == "container" {
			owned = ownsContainer(containerService(r))
		}
		if owned {
			managed, managedRaw = append(managed, r), append(managedRaw, current[i])
			res.Before = append(res.Before, view(r))
			continue
		}
		unmanagedRaw = append(unmanagedRaw, current[i])
		foreign.add(r)
	}

	var kept, removed routeList
	if !o.Prune {
		for _, r := range all {
			if s := containerService(r); NormalizeType(r.Type) == "container" && contains(o.OrphanContainers, s) {
				for _, h := range r.Hosts {
					for _, p := range normPaths(r.Paths) {
						kept.add(strings.ToLower(h.Name), Route{Type: "container", Path: p, For: "container " + s})
					}
				}
			}
		}
	}
	if !ownsSite {
		// the site routers stay as they are: say what they serve
		for _, r := range all {
			bucket, _ := r.Config["bucket"].(string)
			if name := o.Buckets[bucket]; NormalizeType(r.Type) == "static" && name != "" {
				for _, h := range r.Hosts {
					for _, p := range normPaths(r.Paths) {
						kept.add(strings.ToLower(h.Name), Route{Type: "static", Path: p, For: "bucket " + name})
					}
				}
			}
		}
		for _, l := range o.OrphanLambdas {
			p := manifest.NormalizeRoutePath(manifest.RoutePrefix(l.Path))
			for _, h := range hosts {
				if to, ok := now.match(strings.ToLower(h.Name), p); ok && to.kind == "lambda" {
					kept.add(strings.ToLower(h.Name), Route{Type: "lambda", Path: p, For: "lambda " + l.Name})
				}
			}
		}
	}
	finish := func() (*RoutersResult, error) {
		res.Routes = Routes{Kept: kept.sorted(), Removed: removed.sorted()}
		res.Warnings = dedupe(res.Warnings)
		return res, nil
	}
	if !ownsSite && len(routed) == 0 && len(managed) == 0 {
		// nothing to route: leave the routers alone
		res.Routers = current
		res.After = res.Before
		return finish()
	}
	res.Managed = true
	warn := func(format string, args ...any) { res.Warnings = append(res.Warnings, fmt.Sprintf(format, args...)) }
	if len(verified) == 0 {
		warn("the project has no verified hosts: add one in the console to serve the site")
	}
	for _, r := range managed {
		for _, h := range r.Hosts {
			if !h.Verified {
				warn("host %s is not verified: it is not routed (verify it in the console)", h.Name)
			}
		}
	}

	after := routeTable{}
	for hp, to := range foreign {
		after[hp] = to
	}
	// free tells whether a managed router can serve path p of host h.
	free := func(h Host, p string) bool {
		to, taken := foreign[hostPath{strings.ToLower(h.Name), p}]
		if taken {
			warn("host %s: path %s is served by a %s router, not managed by hola", h.Name, p, to.kind)
		}
		return !taken
	}
	hostsFor := func(p string, to target) []Host {
		var out []Host
		for _, h := range verified {
			if free(h, p) {
				out = append(out, h)
				after[hostPath{strings.ToLower(h.Name), p}] = to
			}
		}
		return out
	}
	// carry returns the first managed router of a type (and service), whose
	// headers and config the new ones keep.
	carry := func(kind, service string) Router {
		for _, r := range managed {
			if NormalizeType(r.Type) == kind && (kind != "container" || containerService(r) == service) {
				return r
			}
		}
		return Router{}
	}

	var statics, lambdaRouters, containerRouters []Router
	verbatim := map[int]json.RawMessage{} // index in statics -> router sent back untouched

	// the manifest: static and containers
	rootTaken := m.Static != nil
	if s := m.Static; s != nil {
		old := carry("static", "")
		out := old.HeadersOut
		if s.Headers != nil {
			out = s.Headers // declared: the whole truth
		}
		if hs := hostsFor(s.RoutePath(), target{kind: "static", id: bucketID, name: "static"}); len(hs) > 0 {
			statics = append(statics, Router{
				Type: "static", Hosts: hs, Paths: []string{s.RoutePath()}, HeadersIn: old.HeadersIn, HeadersOut: out,
				Config: map[string]any{"bucket": bucketID, "root": "", "index": s.IndexFile(), "spa": s.SPA},
			})
		}
	}
	for _, c := range routed {
		rootTaken = rootTaken || c.RoutePath() == "/"
		if hs := hostsFor(c.RoutePath(), target{kind: "container", id: c.Name, name: "container " + c.Name}); len(hs) > 0 {
			old := carry("container", c.Name)
			containerRouters = append(containerRouters, Router{Type: "container", Hosts: hs, Paths: []string{c.RoutePath()}, HeadersIn: old.HeadersIn, HeadersOut: old.HeadersOut, Config: map[string]any{"service": c.Name}})
		}
	}

	// static routers of a site that is not in the manifest
	prefixes := manifest.LambdaPrefixes(m)
	if m.Static == nil && !o.Prune {
		for i, r := range managed {
			if NormalizeType(r.Type) != "static" {
				continue
			}
			bucket, _ := r.Config["bucket"].(string)
			name, live := o.Buckets[bucket]
			if !live {
				continue
			}
			whole := true
			var parts []Router // hosts that keep the same paths
			for _, h := range r.Hosts {
				host := strings.ToLower(h.Name)
				var paths []string
				for _, p := range normPaths(r.Paths) {
					hp := hostPath{host, p}
					route := Route{Type: "static", Path: p, For: "bucket " + name}
					winner := after[hp].name
					if winner == "" && contains(prefixes, p) {
						winner = "the lambdas"
					}
					switch {
					case !h.Verified:
					case winner != "":
						route.Reason = "hola.yaml serves that path with " + winner
						removed.add(host, route)
					default:
						paths = append(paths, p)
						after[hp] = target{kind: "static", id: bucket, name: "static"}
						kept.add(host, route)
						continue
					}
					whole = false
				}
				if len(paths) == 0 {
					continue
				}
				rootTaken = true
				found := false
				for j := range parts {
					if strings.Join(parts[j].Paths, "\n") == strings.Join(paths, "\n") {
						parts[j].Hosts, found = append(parts[j].Hosts, h), true
					}
				}
				if !found {
					part := r
					part.Hosts, part.Paths = []Host{h}, paths
					parts = append(parts, part)
				}
			}
			if whole && len(r.Hosts) > 0 {
				verbatim[len(statics)] = managedRaw[i]
				parts = []Router{r}
			}
			statics = append(statics, parts...)
		}
	}

	// lambdas of the manifest: "/" when nothing else is there, else prefixes
	lambdaHosts := map[string][]Host{}
	lambdas := target{kind: "lambda", name: "the lambdas"}
	if len(m.Lambdas) > 0 {
		for _, h := range verified {
			host := strings.ToLower(h.Name)
			paths := prefixes
			if !rootTaken && foreign[hostPath{host, "/"}].kind != "container" {
				paths = []string{"/"}
			}
			for _, p := range paths {
				if free(h, p) {
					lambdaHosts[p] = append(lambdaHosts[p], h)
					after[hostPath{host, p}] = lambdas
				}
			}
		}
	}

	// lambdas that are not in the manifest: the paths they answer now.
	// Shorter prefixes first: they cover the longer ones
	if ownsSite {
		orphans := map[string][]string{}
		for _, l := range o.OrphanLambdas {
			p := manifest.NormalizeRoutePath(manifest.RoutePrefix(l.Path))
			if !contains(orphans[p], l.Name) {
				orphans[p] = append(orphans[p], l.Name)
			}
		}
		paths := manifest.SortedKeys(orphans)
		sort.SliceStable(paths, func(i, j int) bool { return len(paths[i]) < len(paths[j]) })
		for _, p := range paths {
			sort.Strings(orphans[p])
			route := Route{Type: "lambda", Path: p, For: "lambda " + strings.Join(orphans[p], ", ")}
			for _, h := range verified {
				host := strings.ToLower(h.Name)
				if to, ok := now.match(host, p); !ok || to.kind != "lambda" {
					continue // not served now
				}
				if o.Prune {
					if !contains(prefixes, p) {
						route.Reason = "--prune deletes it"
						removed.add(host, route)
					}
					continue
				}
				to, ok := after.match(host, p)
				if ok && to.kind == "lambda" {
					continue // the lambda routers of the manifest serve it
				}
				if exact, taken := after[hostPath{host, p}]; taken || !validRoutePath(p) {
					lost := route
					lost.Reason = "its path can not be a route"
					if taken {
						lost.Reason = "hola.yaml serves that path with " + exact.name
					}
					removed.add(host, lost)
					continue
				}
				if ok && to.kind == "container" && to.name != "" {
					warn("path %s is inside the path of %s but %s still answers it: it is not in hola.yaml, --prune removes it", p, to.name, route.For)
				}
				after[hostPath{host, p}] = lambdas
				lambdaHosts[p] = append(lambdaHosts[p], h)
				kept.add(host, route)
			}
		}
	}

	// one lambda router per set of hosts (and per 20 paths, the limit)
	old := carry("lambda", "")
	if old.Config == nil {
		old.Config = map[string]any{}
	}
	lambdaRouter := func(hs []Host, paths []string) Router {
		return Router{Type: "lambda", Hosts: hs, Paths: paths, HeadersIn: old.HeadersIn, HeadersOut: old.HeadersOut, Config: old.Config}
	}
	byHosts := map[string]int{}
	for _, p := range manifest.SortedKeys(lambdaHosts) {
		names := make([]string, len(lambdaHosts[p]))
		for i, h := range lambdaHosts[p] {
			names[i] = h.Name
		}
		k := strings.Join(names, ",")
		i, ok := byHosts[k]
		if !ok || len(lambdaRouters[i].Paths) == maxRouterPaths {
			i = len(lambdaRouters)
			byHosts[k] = i
			lambdaRouters = append(lambdaRouters, lambdaRouter(lambdaHosts[p], nil))
		}
		lambdaRouters[i].Paths = append(lambdaRouters[i].Paths, p)
	}

	// no verified host without routers
	served := map[string]bool{}
	for hp := range after {
		served[hp.host] = true
	}
	var bare []Host
	for _, h := range verified {
		if !served[strings.ToLower(h.Name)] {
			bare = append(bare, h)
		}
	}
	if len(bare) > 0 {
		lambdaRouters = append(lambdaRouters, lambdaRouter(bare, []string{"/"}))
	}

	// what the managed static and container routers stop serving
	for _, r := range managed {
		kind := NormalizeType(r.Type)
		if kind == "lambda" {
			continue
		}
		route := Route{Type: kind, Reason: "not in hola.yaml"}
		if o.Prune {
			route.Reason += " (--prune)"
		}
		bucket, _ := r.Config["bucket"].(string)
		switch {
		case kind == "container":
			route.For = "container " + containerService(r)
			if containers[containerService(r)] {
				route.Reason = "the container has another path in hola.yaml, or none"
			}
		case o.Buckets[bucket] != "":
			route.For = "bucket " + o.Buckets[bucket]
		default:
			route.For = "deleted bucket " + bucket
		}
		if kind == "static" && m.Static != nil {
			route.Reason = "static is at " + m.Static.RoutePath() + " in hola.yaml"
		}
		for _, h := range r.Hosts {
			for _, p := range normPaths(r.Paths) {
				hp := hostPath{strings.ToLower(h.Name), p}
				if !h.Verified || after[hp].kind == kind && (kind == "static" || after[hp].id == containerService(r)) {
					continue
				}
				if kind == "static" && m.Static == nil && !o.Prune && o.Buckets[bucket] != "" {
					continue // reported above, with the route that wins
				}
				route.Path = p
				removed.add(hp.host, route)
			}
		}
	}

	res.Routers = append(res.Routers, unmanagedRaw...)
	for i, r := range append(append(append([]Router{}, statics...), lambdaRouters...), containerRouters...) {
		raw, ok := verbatim[i]
		if !ok {
			b, err := json.Marshal(r)
			if err != nil {
				return nil, err
			}
			raw = b
		}
		res.Routers = append(res.Routers, raw)
		res.After = append(res.After, view(r))
	}
	return finish()
}
