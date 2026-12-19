package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// Router is a project router as the projects API stores it. HeadersIn and
// HeadersOut have no JSON tags in Glue, hence their names.
type Router struct {
	Type       string            `json:"type,omitempty"`
	Hosts      []Host            `json:"hosts"`
	Paths      []string          `json:"paths,omitempty"`
	HeadersIn  map[string]string `json:"HeadersIn,omitempty"`
	HeadersOut map[string]string `json:"HeadersOut,omitempty"`
	Config     map[string]any    `json:"config"`
}

// Host of a router.
type Host struct {
	Name              string `json:"name"`
	Verified          bool   `json:"verified"`
	CreationTimestamp int64  `json:"creation_timestamp,omitempty"`
}

// RouterView is the canonical form of a managed router, for comparison and
// display.
type RouterView struct {
	Type   string         `json:"type"`
	Hosts  []string       `json:"hosts"`
	Paths  []string       `json:"paths"`
	Config map[string]any `json:"config"`
}

func (v RouterView) key() string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (v RouterView) String() string {
	s := v.Type + " " + strings.Join(v.Paths, ",") + " on " + strings.Join(v.Hosts, ",")
	if v.Type == "static" {
		s += fmt.Sprintf(" (bucket %v)", v.Config["bucket"])
	}
	if v.Type == "container" {
		s += fmt.Sprintf(" (service %v)", v.Config["service"])
	}
	return s
}

// NormalizeType maps legacy types ("", "LAMBDA") to canonical ones.
func NormalizeType(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	if t == "" {
		return "lambda"
	}
	return t
}

// Managed tells whether hola deploy owns routers of this type.
func Managed(t string) bool {
	t = NormalizeType(t)
	return t == "lambda" || t == "static"
}

func normPaths(p []string) []string {
	if len(p) == 0 {
		return []string{"/"}
	}
	seen := map[string]bool{}
	var out []string
	for _, x := range p {
		n := manifest.NormalizeRoutePath(x)
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

func view(r Router) RouterView {
	v := RouterView{Type: NormalizeType(r.Type), Paths: normPaths(r.Paths), Config: r.Config}
	for _, h := range r.Hosts {
		v.Hosts = append(v.Hosts, strings.ToLower(h.Name))
	}
	sort.Strings(v.Hosts)
	if v.Config == nil {
		v.Config = map[string]any{}
	}
	if v.Type == "container" {
		v.Config = map[string]any{"service": v.Config["service"]}
	}
	if v.Type == "static" {
		// compare only the settings hola manages
		c := map[string]any{}
		for _, k := range []string{"bucket", "root", "index", "spa"} {
			if val, ok := v.Config[k]; ok {
				c[k] = val
			}
		}
		v.Config = c
	}
	return v
}

// LambdaRoutePaths returns the router paths of the lambdas (see
// manifest.LambdaRoutePaths).
func LambdaRoutePaths(m *manifest.Manifest) []string { return manifest.LambdaRoutePaths(m) }

// RoutersResult is the outcome of DesiredRouters.
type RoutersResult struct {
	Routers  []json.RawMessage // full list for PATCH routers
	Before   []RouterView      // managed routers now
	After    []RouterView      // managed routers wanted
	Hosts    []string          // hosts of the project
	Warnings []string
	Managed  bool // false when the manifest has nothing to route
}

// Changed reports whether the managed routers differ.
func (r *RoutersResult) Changed() bool {
	if len(r.Before) != len(r.After) {
		return true
	}
	a, b := make([]string, len(r.Before)), make([]string, len(r.After))
	for i := range r.Before {
		a[i] = r.Before[i].key()
	}
	for i := range r.After {
		b[i] = r.After[i].key()
	}
	sort.Strings(a)
	sort.Strings(b)
	return strings.Join(a, "\n") != strings.Join(b, "\n")
}

// containerService is the run service of a container router.
func containerService(r Router) string {
	s, _ := r.Config["service"].(string)
	return s
}

// DesiredRouters computes the routers of the project for the manifest:
//   - routers of other types (proxy...) are kept as they are, in place;
//   - lambda and static routers are owned by hola when the manifest has
//     static or lambdas: replaced by one static router (static.path) and
//     lambda routers (LambdaRoutePaths);
//   - container routers of the containers of the manifest are owned by
//     hola: one per container with a path; container routers of other
//     services are kept, except those of the services in pruned (orphan
//     containers stopped by --prune), which are removed;
//   - managed routers use every verified host of the project (API keys can
//     only route verified hosts), except the hosts where an unmanaged router
//     already serves the same path.
func DesiredRouters(current []json.RawMessage, m *manifest.Manifest, bucketID string, pruned ...string) (*RoutersResult, error) {
	res := &RoutersResult{}
	var unmanaged []Router
	var unmanagedRaw []json.RawMessage
	var managed []Router
	var hosts []Host
	seenHost := map[string]bool{}
	lambdaPaths := LambdaRoutePaths(m)
	ownsSite := m.Static != nil || len(lambdaPaths) > 0
	containers := map[string]bool{}
	var routed []manifest.Container
	for _, c := range m.Containers {
		containers[c.Name] = true
		if c.RoutePath() != "" {
			routed = append(routed, c)
		}
	}
	prunedSet := map[string]bool{}
	for _, name := range pruned {
		prunedSet[name] = true
	}
	isManaged := func(r Router) bool {
		if NormalizeType(r.Type) == "container" {
			return containers[containerService(r)] || prunedSet[containerService(r)]
		}
		return ownsSite && Managed(r.Type)
	}
	ownsContainers := false
	for i, raw := range current {
		var r Router
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("router %d: %w", i, err)
		}
		for _, h := range r.Hosts {
			n := strings.ToLower(h.Name)
			if !seenHost[n] {
				seenHost[n] = true
				hosts = append(hosts, h)
			}
		}
		if NormalizeType(r.Type) == "container" && (containers[containerService(r)] || prunedSet[containerService(r)]) {
			ownsContainers = true
		}
		if isManaged(r) {
			managed = append(managed, r)
			res.Before = append(res.Before, view(r))
		} else {
			unmanaged = append(unmanaged, r)
			unmanagedRaw = append(unmanagedRaw, raw)
		}
	}
	var verified []Host
	for _, h := range hosts {
		res.Hosts = append(res.Hosts, h.Name)
		if h.Verified {
			verified = append(verified, h)
		}
	}

	if !ownsSite && len(routed) == 0 && !ownsContainers {
		// nothing to route: leave the routers alone
		res.Routers = current
		res.After = res.Before
		return res, nil
	}
	res.Managed = true
	if len(verified) == 0 {
		res.Warnings = append(res.Warnings, "the project has no verified hosts: add one in the console to serve the site")
	}
	for _, r := range managed {
		for _, h := range r.Hosts {
			if !h.Verified {
				res.Warnings = append(res.Warnings, fmt.Sprintf("host %s is not verified: it is not routed (verify it in the console)", h.Name))
			}
		}
	}

	// hostsFor returns the hosts a managed router at path p can use.
	hostsFor := func(p string) []Host {
		var out []Host
		for _, h := range verified {
			taken := false
			for _, u := range unmanaged {
				for _, uh := range u.Hosts {
					if strings.EqualFold(uh.Name, h.Name) && contains(normPaths(u.Paths), p) {
						taken = true
					}
				}
			}
			if taken {
				res.Warnings = append(res.Warnings, fmt.Sprintf("host %s: path %s is served by a %s router, not managed by hola", h.Name, p, NormalizeType(firstType(unmanaged, h.Name))))
				continue
			}
			out = append(out, h)
		}
		return out
	}
	carry := func(t string) (map[string]string, map[string]string, map[string]any) {
		for _, r := range managed {
			if NormalizeType(r.Type) == t {
				return r.HeadersIn, r.HeadersOut, r.Config
			}
		}
		return nil, nil, nil
	}
	carryService := func(service string) (map[string]string, map[string]string) {
		for _, r := range managed {
			if NormalizeType(r.Type) == "container" && containerService(r) == service {
				return r.HeadersIn, r.HeadersOut
			}
		}
		return nil, nil
	}

	var desired []Router
	if s := m.Static; s != nil {
		in, out, _ := carry("static")
		hs := hostsFor(s.RoutePath())
		if len(hs) > 0 {
			desired = append(desired, Router{
				Type: "static", Hosts: hs, Paths: []string{s.RoutePath()}, HeadersIn: in, HeadersOut: out,
				Config: map[string]any{"bucket": bucketID, "root": "", "index": s.IndexFile(), "spa": s.SPA},
			})
		}
	}
	if len(lambdaPaths) > 0 {
		in, out, cfg := carry("lambda")
		if cfg == nil {
			cfg = map[string]any{}
		}
		// group the paths that get the same hosts
		type group struct {
			hosts []Host
			paths []string
		}
		var groups []*group
		byKey := map[string]*group{}
		for _, p := range lambdaPaths {
			hs := hostsFor(p)
			if len(hs) == 0 {
				continue
			}
			names := make([]string, len(hs))
			for i, h := range hs {
				names[i] = h.Name
			}
			k := strings.Join(names, ",")
			g := byKey[k]
			if g == nil {
				g = &group{hosts: hs}
				byKey[k] = g
				groups = append(groups, g)
			}
			g.paths = append(g.paths, p)
		}
		for _, g := range groups {
			desired = append(desired, Router{Type: "lambda", Hosts: g.hosts, Paths: g.paths, HeadersIn: in, HeadersOut: out, Config: cfg})
		}
	}

	for _, c := range routed {
		hs := hostsFor(c.RoutePath())
		if len(hs) == 0 {
			continue
		}
		in, out := carryService(c.Name)
		desired = append(desired, Router{Type: "container", Hosts: hs, Paths: []string{c.RoutePath()}, HeadersIn: in, HeadersOut: out, Config: map[string]any{"service": c.Name}})
	}

	res.Routers = append(res.Routers, unmanagedRaw...)
	for _, r := range desired {
		raw, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		res.Routers = append(res.Routers, raw)
		res.After = append(res.After, view(r))
	}
	res.Warnings = dedupe(res.Warnings)
	return res, nil
}

func firstType(rs []Router, host string) string {
	for _, r := range rs {
		for _, h := range r.Hosts {
			if strings.EqualFold(h.Name, host) {
				return r.Type
			}
		}
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// VerifiedHosts returns the verified hosts of the routers, managed routers
// first, in order.
func VerifiedHosts(routers []json.RawMessage) []string {
	var managed, others []string
	seen := map[string]bool{}
	for _, raw := range routers {
		var r Router
		if json.Unmarshal(raw, &r) != nil {
			continue
		}
		for _, h := range r.Hosts {
			n := strings.ToLower(h.Name)
			if !h.Verified || seen[n] {
				continue
			}
			seen[n] = true
			if Managed(r.Type) {
				managed = append(managed, n)
			} else {
				others = append(others, n)
			}
		}
	}
	return append(managed, others...)
}

func (p *Plan) planRouters(c *platform.Client, m *manifest.Manifest, st *State, o Options) error {
	if o.SkipRouters {
		p.add(&Change{Resource: ResRouters, Name: "routers", Action: Skip, Detail: "--skip-routers"})
		return nil
	}
	if st.ProjectErr != nil {
		e := platform.AsError(st.ProjectErr)
		return &platform.Error{
			Code:    "routers_unavailable",
			Message: "can not read the routers of " + o.ProjectID + ": " + e.Message,
			Hint:    "the projects API must accept the project API key (Glue with F4 routes); use --skip-routers to deploy without touching the routers",
			Status:  e.Status, Service: e.Service, Request: e.Request,
		}
	}
	bucketID := ""
	if m.Static != nil {
		bucketID = p.ids.Buckets[m.Static.BucketName()]
	}
	res, err := DesiredRouters(st.Project.Routers, m, pendingID(bucketID, "bucket."+bucketName(m)), p.pruned...)
	if err != nil {
		return err
	}
	p.Hosts = res.Hosts
	p.Warnings = append(p.Warnings, res.Warnings...)
	if !res.Managed {
		return nil
	}
	detail := describeRouters(res.After)
	if !res.Changed() {
		p.add(&Change{Resource: ResRouters, Name: "routers", Action: Noop, Detail: detail})
		return nil
	}
	action := Update
	if len(res.Before) == 0 {
		action = Create
	}
	if len(res.Before) > 0 {
		detail = describeRouters(res.Before) + " -> " + detail
	}
	projectID := o.ProjectID
	p.add(&Change{Resource: ResRouters, Name: "routers", Action: action, Detail: detail, apply: func(ctx context.Context) error {
		// re-read: other routers may have changed since the plan
		project, err := c.GetProject(ctx, projectID)
		if err != nil {
			return err
		}
		bid := ""
		if m.Static != nil {
			bid = p.ids.Buckets[m.Static.BucketName()]
			if bid == "" {
				return fmt.Errorf("bucket %s has no id", m.Static.BucketName())
			}
		}
		res, err := DesiredRouters(project.Routers, m, bid, p.pruned...)
		if err != nil {
			return err
		}
		if !res.Changed() {
			return nil
		}
		_, err = c.PatchRouters(ctx, projectID, res.Routers)
		return err
	}})
	return nil
}

func bucketName(m *manifest.Manifest) string {
	if m.Static == nil {
		return ""
	}
	return m.Static.BucketName()
}

func pendingID(id, what string) string {
	if id == "" {
		return "<pending:" + what + ">"
	}
	return id
}

func describeRouters(vs []RouterView) string {
	parts := make([]string, len(vs))
	for i, v := range vs {
		parts[i] = v.String()
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}
