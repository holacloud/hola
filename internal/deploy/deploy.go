// Package deploy ties manifest, credentials, state and plan together: it
// resolves the target environment, checks that the API key belongs to its
// project and applies plans.
package deploy

import (
	"context"
	"strings"

	"github.com/holacloud/hola/internal/credentials"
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
	Client    *platform.Client   `json:"-"`
	Manifest  *manifest.Manifest `json:"-"`
	Me        *platform.Me       `json:"-"`
}

// NewClient is how the CLI builds platform clients (tests replace it).
var NewClient = platform.New

// Resolve picks the environment of the manifest and its credentials.
func Resolve(m *manifest.Manifest, envFlag string) (*Target, error) {
	name, env, err := m.ResolveEnv(envFlag)
	if err != nil {
		return nil, platform.Errorf("unknown_env", "environments: "+strings.Join(m.EnvNames(), ", "), "%v", err)
	}
	ep := platform.ResolveEndpoint(env.Domain)
	creds, src, err := credentials.Resolve(ep.Domain, env.ProjectID)
	if err != nil {
		return nil, err
	}
	return &Target{Env: name, ProjectID: env.ProjectID, Endpoint: ep, KeySource: src, Client: NewClient(ep, creds), Manifest: m}, nil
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
}

// Plan reads the state and computes the plan.
func (t *Target) Plan(ctx context.Context, o PlanOptions) (*plan.Plan, error) {
	st, err := plan.ReadState(ctx, t.Client, t.Manifest, plan.ReadOptions{ProjectID: t.ProjectID, SkipRouters: o.SkipRouters})
	if err != nil {
		return nil, err
	}
	return plan.Build(t.Client, t.Manifest, st, plan.Options{Env: t.Env, ProjectID: t.ProjectID, Prune: o.Prune, SkipRouters: o.SkipRouters})
}
