// Package deploy ties manifest, credentials, state and plan together: it
// resolves the target environment, checks that the API key belongs to its
// project and applies plans.
package deploy

import (
	"context"
	"io"
	"os"
	"strings"

	"github.com/holacloud/hola/internal/credentials"
	"github.com/holacloud/hola/internal/devcloud"
	"github.com/holacloud/hola/internal/image"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/plan"
	"github.com/holacloud/hola/internal/platform"
)

// Target is a resolved environment.
type Target struct {
	Env       string             `json:"env"`
	ProjectID string             `json:"project_id"`
	Endpoint  platform.Endpoint  `json:"endpoint"`
	KeySource credentials.Source `json:"key_source"`
	Selection Selection          `json:"-"`
	Client    *platform.Client   `json:"-"`
	Manifest  *manifest.Manifest `json:"-"`
	Me        *platform.Me       `json:"-"`
	// NoRun: the platform does not run containers (the local cloud of hola
	// dev): containers are listed as skipped instead of deployed.
	NoRun bool `json:"-"`
}

// NewClient is how the CLI builds platform clients (tests replace it).
var NewClient = platform.New

// NewDocker is how the CLI builds and exports container images (tests
// replace it). log receives the output of docker build/pull (may be nil).
var NewDocker = func(log io.Writer) image.Docker { return &image.CLI{Log: log} }

// Resolve picks the environment of the manifest and its credentials. The
// environment dev, when the manifest does not declare it, is the local cloud
// of `hola dev` (see ResolveDev).
func Resolve(m *manifest.Manifest, envFlag string) (*Target, error) {
	if IsDevEnv(m, envFlag) {
		return ResolveDev(m)
	}
	name, env, err := m.ResolveEnv(envFlag)
	if err != nil {
		return nil, platform.Errorf("unknown_env", "environments: "+strings.Join(m.EnvNames(), ", "), "%v", err)
	}
	// without project_id: $HOLA_PROJECT_ID (its stored key), the project of
	// the folder, else the one of the key in use (CheckIdentity fills it in)
	sel := Select(m.Dir, "", &env)
	ep, projectID := sel.Endpoint, sel.ProjectID
	creds, src, err := credentials.Resolve(ep.Domain, projectID)
	if err != nil {
		return nil, err
	}
	return &Target{Env: name, ProjectID: projectID, Endpoint: ep, KeySource: src, Selection: sel, Client: NewClient(ep, creds), Manifest: m}, nil
}

// CheckIdentity makes sure the API key belongs to the project of the
// environment (a key of another project would deploy there).
func (t *Target) CheckIdentity(ctx context.Context) error {
	me, err := t.Client.Me(ctx)
	if err != nil {
		return err
	}
	t.Me = me
	if me.ProjectID == "" {
		return platform.Errorf("project_required", "use a project API key (console > project > API keys)", "the credentials are not a project API key (kind %s)", me.Kind)
	}
	if t.ProjectID != "" && me.ProjectID != t.ProjectID {
		return platform.Errorf("project_mismatch", "use an API key of "+t.ProjectID+" (hola login, or HOLA_API_KEY/HOLA_API_SECRET)", "the API key belongs to %s but environment %s is %s", me.ProjectID, t.Env, t.ProjectID)
	}
	if t.ProjectID == "" {
		t.ProjectID = me.ProjectID
	}
	return nil
}

// PlanOptions for Plan.
type PlanOptions struct {
	Prune       bool
	SkipRouters bool
	// Log receives docker output and progress lines (nil: discarded).
	Log io.Writer
}

// Plan reads the state and computes the plan.
func (t *Target) Plan(ctx context.Context, o PlanOptions) (*plan.Plan, error) {
	m := t.Manifest
	if t.NoRun {
		m = m.WithoutContainers().WithoutQueuesAndKV()
	}
	st, err := plan.ReadState(ctx, t.Client, m, plan.ReadOptions{ProjectID: t.ProjectID, SkipRouters: o.SkipRouters})
	if err != nil {
		return nil, err
	}
	opts := plan.Options{Env: t.Env, ProjectID: t.ProjectID, Prune: o.Prune, SkipRouters: o.SkipRouters, Docker: NewDocker(o.Log)}
	if o.Log != nil {
		opts.Progress = func(s string) { io.WriteString(o.Log, "  .. "+s+"\n") }
	}
	p, err := plan.Build(t.Client, m, st, opts)
	if err != nil {
		return nil, err
	}
	p.ProjectSource, p.ProjectFolder = string(t.Selection.Source), t.Selection.Folder
	if m != t.Manifest {
		p.SkipContainers(t.Manifest, "hola dev does not run containers (deploy to a hola.cloud project to try them)")
		p.SkipQueuesAndKV(t.Manifest, "hola dev does not run queues or kvnode (deploy to a hola.cloud project to try them)")
	}
	return p, nil
}

// IsDevEnv tells whether the environment chosen (flag, else HOLA_ENV) is the
// implicit dev environment: "dev" and not declared in the manifest.
func IsDevEnv(m *manifest.Manifest, envFlag string) bool {
	name := strings.TrimSpace(envFlag)
	if name == "" {
		name = strings.TrimSpace(os.Getenv("HOLA_ENV"))
	}
	if name != devcloud.Env {
		return false
	}
	_, declared := m.Environments[name]
	return !declared
}

// ResolveDev targets the local cloud of the manifest directory: the state
// file and the dev API key in .hola/dev (written by `hola dev`).
func ResolveDev(m *manifest.Manifest) (*Target, error) {
	l := devcloud.LayoutFor(m.Dir)
	st, err := l.Running()
	if err != nil {
		return nil, err
	}
	sec, err := l.LoadSecrets()
	if err != nil {
		return nil, err
	}
	if sec.APIKey == nil {
		return nil, platform.Errorf("dev_not_running", "restart `hola dev`", "the local cloud has no API key yet")
	}
	return DevTarget(m, st, *sec.APIKey), nil
}

// DevTarget is the target of a running local cloud.
func DevTarget(m *manifest.Manifest, st *devcloud.State, key platform.Credentials) *Target {
	ep := st.Endpoint()
	c := NewClient(ep, key)
	devcloud.UseLoopback(c)
	return &Target{Env: devcloud.Env, ProjectID: st.ProjectID, Endpoint: ep, KeySource: credentials.Source("dev"), Client: c, Manifest: m, NoRun: true}
}
