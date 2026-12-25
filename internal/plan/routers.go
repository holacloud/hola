package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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
	// Headers are the response headers of static routers (static.headers).
	Headers map[string]string `json:"headers,omitempty"`
}

func (v RouterView) key() string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (v RouterView) String() string {
	s := v.Type + " " + strings.Join(v.Paths, ",") + " on " + strings.Join(v.Hosts, ",")
	if v.Type == "static" {
		s += fmt.Sprintf(" (bucket %v)", v.Config["bucket"])
		if len(v.Headers) > 0 {
			s += " with headers " + strings.Join(manifest.SortedKeys(v.Headers), ",")
		}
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
		for k, val := range r.HeadersOut {
			if v.Headers == nil {
				v.Headers = map[string]string{}
			}
			v.Headers[http.CanonicalHeaderKey(k)] = val
		}
	}
	return v
}

// LambdaRoutePaths returns the router paths of the lambdas (see
// manifest.LambdaRoutePaths).
func LambdaRoutePaths(m *manifest.Manifest) []string { return manifest.LambdaRoutePaths(m) }

// Route is a path served by a router, for the report of the plan.
type Route struct {
	Type  string   `json:"type"` // static, lambda or container
	Path  string   `json:"path"`
	Hosts []string `json:"hosts"`
	// For is the resource behind the route ("bucket site", "lambda a, b",
	// "container api").
	For string `json:"for"`
	// Reason tells why a route stops being served.
	Reason string `json:"reason,omitempty"`
}

func (r Route) String() string {
	s := fmt.Sprintf("%s %s on %s (%s)", r.Type, r.Path, strings.Join(r.Hosts, ","), r.For)
	if r.Reason != "" {
		s += ": " + r.Reason
	}
	return s
}

// Routes are the routes a deploy keeps only for orphans, and the ones that
// stop being served.
type Routes struct {
	// Kept are served only because a resource that is not in the manifest
	// is still there: --prune stops serving them.
	Kept []Route `json:"kept"`
	// Removed answer now and will not after the deploy.
	Removed []Route `json:"removed"`
}

// RouterOptions is what DesiredRouters needs to know about the resources of
// the project that are not in the manifest.
type RouterOptions struct {
	// Prune: the orphans are being deleted, so no route is kept for them.
	Prune bool
	// OrphanLambdas are the lambdas that are not in the manifest.
	OrphanLambdas []platform.Lambda
	// Buckets of the project (id -> name): a static router is only kept
	// while its bucket exists.
	Buckets map[string]string
	// OrphanContainers are the run services that are not in the manifest:
	// with Prune they are stopped and their routers removed.
	OrphanContainers []string
}

// RoutersResult is the outcome of DesiredRouters.
type RoutersResult struct {
	Routers  []json.RawMessage // full list for PATCH routers
	Before   []RouterView      // managed routers now
	After    []RouterView      // managed routers wanted
	Hosts    []string          // hosts of the project
	Routes   Routes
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
	opts := RouterOptions{Prune: p.Prune, OrphanLambdas: orphanLambdas(st.Lambdas, m), OrphanContainers: p.orphanContainers, Buckets: map[string]string{}}
	for _, b := range st.Buckets {
		opts.Buckets[b.ID] = b.Name
	}
	res, err := DesiredRouters(st.Project.Routers, m, pendingID(bucketID, "bucket."+bucketName(m)), opts)
	if err != nil {
		return err
	}
	p.Hosts = res.Hosts
	p.Warnings = append(p.Warnings, res.Warnings...)
	if len(res.Routes.Kept)+len(res.Routes.Removed) > 0 {
		p.Routes = &res.Routes
	}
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
	if d := headersDiff(res.Before, res.After); d != "" {
		detail += "; static headers " + d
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
		// and the orphans too: one deleted meanwhile needs no route
		lambdas, err := c.ListLambdas(ctx)
		if err != nil {
			return err
		}
		opts := opts
		opts.OrphanLambdas = orphanLambdas(lambdas, m)
		res, err := DesiredRouters(project.Routers, m, bid, opts)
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

// headersDiff names the response headers of the static router that change
// ("+A ~B -C").
func headersDiff(before, after []RouterView) string {
	headers := func(vs []RouterView) map[string]string {
		for _, v := range vs {
			if v.Type == "static" {
				return v.Headers
			}
		}
		return nil
	}
	old, want := headers(before), headers(after)
	var d []string
	for _, k := range manifest.SortedKeys(want) {
		if v, ok := old[k]; !ok {
			d = append(d, "+"+k)
		} else if v != want[k] {
			d = append(d, "~"+k)
		}
	}
	for _, k := range manifest.SortedKeys(old) {
		if _, ok := want[k]; !ok {
			d = append(d, "-"+k)
		}
	}
	return strings.Join(d, " ")
}
