package plan

import (
	"context"
	"fmt"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// App compares the app of the manifest (`project:`) with the one of the last
// deploy, recorded in the project.
type App struct {
	Manifest string `json:"manifest"`
	// Deployed is empty when no deploy recorded it (or it is unknown).
	Deployed string `json:"deployed"`
	// Mismatch: the project has another app, which this deploy replaces.
	Mismatch bool `json:"mismatch"`

	record func(ctx context.Context) error
}

func (p *Plan) planApp(c *platform.Client, m *manifest.Manifest, st *State) {
	a := &App{Manifest: m.Project, Deployed: st.App}
	p.App = a
	if m.Project == "" {
		return
	}
	if a.Deployed != a.Manifest {
		pid := p.ProjectID
		a.record = func(ctx context.Context) error { return c.SetProjectApp(ctx, pid, m.Project) }
	}
	a.Mismatch = a.Deployed != "" && a.Deployed != a.Manifest
	if a.Mismatch {
		p.warn("%s", a.Message())
		return
	}
	if a.Deployed == "" && len(m.Lambdas) > 0 && len(st.Lambdas) > 0 {
		for _, l := range st.Lambdas {
			for _, ml := range m.Lambdas {
				if l.Name == ml.Name {
					return
				}
			}
		}
		p.warn("the project already has %d lambdas and none of them is in this manifest: check that it is not the project of another app", len(st.Lambdas))
	}
}

// Message describes a mismatch.
func (a *App) Message() string {
	return fmt.Sprintf("this project has another app: %q was deployed last and this manifest is %q; deploying replaces its site and routes", a.Deployed, a.Manifest)
}

// RecordApp stores the app of the manifest in the project. Platforms without
// this endpoint are fine; other failures are only a warning for the caller.
func (p *Plan) RecordApp(ctx context.Context) error {
	if p.App == nil || p.App.record == nil {
		return nil
	}
	err := p.App.record(ctx)
	p.App.record = nil
	if platform.IsStatus(err, 401, 403, 404, 405) {
		return nil
	}
	return err
}
