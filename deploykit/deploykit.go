// Package deploykit deploys a checkout of a hola.yaml project with the code
// of `hola deploy`, for programs that deploy on behalf of users (the
// platform deployer: git push deploys). It is the public face of the
// internal packages of the CLI.
//
// The checkout is untrusted: Deploy confines every path of the manifest to
// the checkout, never runs code of the repository (containers, which need a
// docker build, are skipped), always deploys to the given platform endpoint
// and project (an environment of another domain or project is refused) and
// never prunes.
package deploykit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/image"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/plan"
	"github.com/holacloud/hola/internal/platform"
)

// ManifestFile is the name of the manifest in RootDir.
const ManifestFile = "hola.yaml"

// MaxManifestBytes caps the size of hola.yaml.
const MaxManifestBytes = 1 << 20

// Endpoint says where the platform is: <scheme>://<service>.<Domain>[:Port].
type Endpoint struct {
	Domain string
	Scheme string // default https
	Port   string
}

// Options of a deploy.
type Options struct {
	// Dir is the checkout (the root every path of the manifest must stay in).
	Dir string
	// RootDir is the directory of hola.yaml inside Dir ("" or "." = Dir).
	RootDir string
	// Env is the environment of the manifest; empty: the only environment,
	// else the only one whose project_id is ProjectID.
	Env string
	// ProjectID is the project deployed to (required).
	ProjectID string
	// Endpoint of the platform (required). The domain of the environment,
	// when declared, must be the same.
	Endpoint Endpoint
	// Token returns the bearer credential of ProjectID (a workload
	// credential), called for every request.
	Token func(ctx context.Context) (string, error)
	// HTTPClient for the platform calls (nil: 60 s timeout).
	HTTPClient *http.Client
	// UserAgent of the platform calls (default hola-deploykit).
	UserAgent string
	// Log receives progress lines (nil: discarded).
	Log func(line string)
	// DryRun only plans.
	DryRun bool
}

// Change is one step of the plan.
type Change struct {
	Resource string `json:"resource"`
	Name     string `json:"name"`
	Action   string `json:"action"`
	Detail   string `json:"detail,omitempty"`
	Applied  bool   `json:"applied,omitempty"`
}

// Route is a path of the project served by a router.
type Route struct {
	Type   string   `json:"type"` // static, lambda or container
	Path   string   `json:"path"`
	Hosts  []string `json:"hosts"`
	For    string   `json:"for"`
	Reason string   `json:"reason,omitempty"`
}

// Result of a deploy (also returned, partial, with an error).
type Result struct {
	Env       string         `json:"env"`
	ProjectID string         `json:"project_id"`
	Changes   []Change       `json:"changes"`
	Summary   map[string]int `json:"summary"`
	Applied   int            `json:"applied"`
	Hosts     []string       `json:"hosts,omitempty"`
	// KeptRoutes are served only for resources that are not in the
	// manifest; RemovedRoutes stop being served with this deploy.
	KeptRoutes    []Route  `json:"kept_routes,omitempty"`
	RemovedRoutes []Route  `json:"removed_routes,omitempty"`
	Warnings      []string `json:"warnings"`
}

// Error is a deploy error with a stable code and a hint for the user.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func (e *Error) Error() string { return e.Message }

func errorf(code, hint, format string, args ...any) *Error {
	return &Error{Code: code, Hint: hint, Message: fmt.Sprintf(format, args...)}
}

// AsError converts any error of Deploy into an *Error.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	pe := platform.AsError(err)
	return &Error{Code: pe.Code, Message: pe.Error(), Hint: pe.Hint}
}

// Deploy plans and applies the manifest of the checkout.
func Deploy(ctx context.Context, o Options) (*Result, error) {
	logf := func(format string, args ...any) {
		if o.Log != nil {
			o.Log(fmt.Sprintf(format, args...))
		}
	}
	if o.ProjectID == "" || o.Endpoint.Domain == "" || o.Token == nil {
		return nil, errorf("invalid_options", "", "deploykit: ProjectID, Endpoint and Token are required")
	}
	m, err := LoadManifest(o.Dir, o.RootDir)
	if err != nil {
		return nil, err
	}
	for _, w := range m.Warnings {
		logf("warning: %s", w)
	}
	envName, err := pickEnv(m, o.Env, o.ProjectID)
	if err != nil {
		return nil, err
	}
	env := m.Environments[envName]
	domain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(env.Domain), "."))
	want := strings.ToLower(strings.TrimSuffix(o.Endpoint.Domain, "."))
	if domain != "" && domain != want {
		return nil, errorf("domain_mismatch", "remove environments."+envName+".domain or deploy from the platform of that domain",
			"environment %s is for domain %s, this platform is %s", envName, domain, want)
	}
	if env.ProjectID != "" && env.ProjectID != o.ProjectID {
		return nil, errorf("project_mismatch", "set environments."+envName+".project_id to "+o.ProjectID+" or remove it",
			"environment %s is project %s, the repository is connected to %s", envName, env.ProjectID, o.ProjectID)
	}

	ep := platform.Endpoint{Domain: want, Scheme: o.Endpoint.Scheme, Port: o.Endpoint.Port}
	if ep.Scheme == "" {
		ep.Scheme = "https"
	}
	c := platform.New(ep, platform.Credentials{})
	if o.HTTPClient != nil {
		c.HTTP = o.HTTPClient
	}
	c.UserAgent = "hola-deploykit"
	if o.UserAgent != "" {
		c.UserAgent = o.UserAgent
	}
	c.Token = o.Token

	// containers need a docker build or pull of code of the repository:
	// never here (they are listed as skipped, their routers are kept)
	deployable := m
	if len(m.Containers) > 0 {
		deployable = m.WithoutContainers()
	}
	t := &deploy.Target{Env: envName, ProjectID: o.ProjectID, Endpoint: ep, Client: c, Manifest: deployable}
	if err := t.CheckIdentity(ctx); err != nil {
		return nil, err
	}
	if t.ProjectID != o.ProjectID {
		return nil, errorf("project_mismatch", "", "the credential is for project %s, not %s", t.ProjectID, o.ProjectID)
	}
	logf("plan: environment %s, project %s", envName, o.ProjectID)
	st, err := plan.ReadState(ctx, c, deployable, plan.ReadOptions{ProjectID: o.ProjectID})
	if err != nil {
		return nil, err
	}
	p, err := plan.Build(c, deployable, st, plan.Options{
		Env: envName, ProjectID: o.ProjectID, Docker: noDocker{},
		Progress: func(s string) { logf("  .. %s", s) },
	})
	if err != nil {
		return nil, err
	}
	if deployable != m {
		p.SkipContainers(m, "git deploys do not build containers: deploy them with `hola deploy`")
	}
	res := &Result{Env: envName, ProjectID: o.ProjectID, Summary: p.Summary, Hosts: p.Hosts, Warnings: p.Warnings}
	index := map[*plan.Change]int{}
	for _, ch := range p.Changes {
		index[ch] = len(res.Changes)
		res.Changes = append(res.Changes, Change{Resource: ch.Resource, Name: ch.Name, Action: ch.Action, Detail: ch.Detail})
		if ch.Action != plan.Noop {
			line := fmt.Sprintf("  %s %s %s", ch.Action, ch.Resource, ch.Name)
			if ch.Detail != "" {
				line += " (" + ch.Detail + ")"
			}
			logf("%s", line)
		}
	}
	if p.Routes != nil {
		for _, r := range p.Routes.Kept {
			res.KeptRoutes = append(res.KeptRoutes, Route(r))
			logf("  route kept for a resource that is not in hola.yaml: %s", r)
		}
		for _, r := range p.Routes.Removed {
			res.RemovedRoutes = append(res.RemovedRoutes, Route(r))
			logf("  route that stops being served: %s", r)
		}
	}
	for _, w := range p.Warnings {
		logf("warning: %s", w)
	}
	if err := p.Blocked(); err != nil && p.HasChanges() {
		return res, err
	}
	if !p.HasChanges() {
		if !o.DryRun {
			if err := p.RecordApp(ctx); err != nil {
				logf("warning: could not record the app in the project: %v", err)
			}
		}
		logf("no changes: %s is up to date", envName)
		return res, nil
	}
	if o.DryRun {
		return res, nil
	}
	start := time.Now()
	err = p.Apply(ctx, func(ch *plan.Change, err error) {
		if err != nil {
			return
		}
		res.Applied++
		if i, ok := index[ch]; ok {
			res.Changes[i].Applied = true
		}
		logf("  ok %s %s %s", ch.Action, ch.Resource, ch.Name)
	})
	if err != nil {
		return res, err
	}
	logf("applied %d changes in %s", res.Applied, time.Since(start).Round(100*time.Millisecond))
	return res, nil
}

// LoadManifest reads and validates RootDir/hola.yaml of the checkout and
// makes sure every path it references stays inside dir.
func LoadManifest(dir, rootDir string) (*manifest.Manifest, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, errorf("invalid_options", "", "checkout: %v", err)
	}
	rel, err := CleanRelative(rootDir)
	if err != nil {
		return nil, errorf("invalid_root_dir", "use a folder of the repository, e.g. app/ (empty: the root)", "root dir %q: %v", rootDir, err)
	}
	mdir := filepath.Join(root, filepath.FromSlash(rel))
	file := filepath.Join(mdir, ManifestFile)
	fi, err := os.Lstat(file)
	if err != nil {
		return nil, errorf("manifest_not_found", "add hola.yaml to the repository (hola init) or fix the root dir of the connection", "%s not found in %s", ManifestFile, displayDir(rel))
	}
	if !fi.Mode().IsRegular() {
		return nil, errorf("invalid_manifest", "", "%s is not a regular file", ManifestFile)
	}
	if fi.Size() > MaxManifestBytes {
		return nil, errorf("invalid_manifest", "", "%s is larger than %d bytes", ManifestFile, MaxManifestBytes)
	}
	m, err := manifest.Load(file)
	if err != nil {
		return nil, errorf("invalid_manifest", "run `hola validate`", "%v", err)
	}
	if err := confine(root, m); err != nil {
		return nil, err
	}
	if errs := m.Validate(); len(errs) > 0 {
		msg := errs[0]
		if len(errs) > 1 {
			msg = fmt.Sprintf("%s (and %d more)", errs[0], len(errs)-1)
		}
		return nil, errorf("invalid_manifest", "run `hola validate` to list every problem", "%s", msg)
	}
	return m, nil
}

// CleanRelative cleans a slash separated relative path ("" for the root)
// and refuses absolute paths and paths that leave their root.
func CleanRelative(p string) (string, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if strings.HasPrefix(p, "/") || filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", errors.New("must be a relative path")
	}
	c := path.Clean("/" + p)[1:]
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", errors.New("must not contain ..")
		}
	}
	return c, nil
}

func displayDir(rel string) string {
	if rel == "" {
		return "the root of the repository"
	}
	return rel + "/"
}

// confine refuses manifest paths outside root (absolute paths, ../).
func confine(root string, m *manifest.Manifest) error {
	check := func(field, p string) error {
		if p == "" {
			return nil
		}
		abs := m.Abs(p)
		r, err := filepath.Rel(root, abs)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
			return errorf("path_outside_repository", "paths of hola.yaml must be inside the repository", "%s: %q is outside the repository", field, p)
		}
		// no symbolic links on the way (the checkout should have none)
		cur := root
		for _, seg := range strings.Split(r, string(filepath.Separator)) {
			if seg == "." || seg == "" {
				continue
			}
			cur = filepath.Join(cur, seg)
			fi, err := os.Lstat(cur)
			if err != nil {
				return nil // missing: Validate reports it
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				return errorf("path_outside_repository", "", "%s: %q goes through a symbolic link", field, p)
			}
		}
		return nil
	}
	if m.Static != nil {
		if err := check("static.dir", m.Static.Dir); err != nil {
			return err
		}
		// every file of the site is uploaded: no links out of it
		err := filepath.WalkDir(m.Abs(m.Static.Dir), func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil // missing: Validate reports it
			}
			if d.Type()&os.ModeSymlink != 0 {
				r, _ := filepath.Rel(root, p)
				return errorf("path_outside_repository", "", "static.dir: %s is a symbolic link", filepath.ToSlash(r))
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	for i, l := range m.Lambdas {
		if err := check(fmt.Sprintf("lambdas[%d].file", i), l.File); err != nil {
			return err
		}
		for j, inc := range l.Include {
			if err := check(fmt.Sprintf("lambdas[%d].include[%d]", i, j), inc); err != nil {
				return err
			}
		}
	}
	for i, c := range m.Containers {
		if err := check(fmt.Sprintf("containers[%d].build", i), c.Build); err != nil {
			return err
		}
	}
	return nil
}

// pickEnv chooses the environment: the requested one, else the only one,
// else the only one of the project.
func pickEnv(m *manifest.Manifest, want, projectID string) (string, error) {
	names := m.EnvNames()
	if want = strings.TrimSpace(want); want != "" {
		if _, ok := m.Environments[want]; !ok {
			return "", errorf("unknown_env", "environments: "+strings.Join(names, ", "), "environment %q is not in hola.yaml", want)
		}
		return want, nil
	}
	if len(names) == 1 {
		return names[0], nil
	}
	var match []string
	for _, n := range names {
		if m.Environments[n].ProjectID == projectID {
			match = append(match, n)
		}
	}
	sort.Strings(match)
	if len(match) == 1 {
		return match[0], nil
	}
	return "", errorf("env_required", "choose the environment in the connection", "hola.yaml has several environments (%s)", strings.Join(names, ", "))
}

// noDocker refuses to build or pull images (the deployer never runs code
// of the repository). Containers are removed from the manifest before
// planning, so it is only a safety net.
type noDocker struct{}

func (noDocker) Export(context.Context, image.Source) (io.ReadCloser, error) {
	return nil, errorf("containers_unsupported", "deploy containers with `hola deploy`", "git deploys do not build or pull container images")
}
