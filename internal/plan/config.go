package plan

import (
	"context"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// planConfig plans the project config (values of config:) and secrets
// (names of secrets:) stored in Glue. Secret values are never read nor
// printed: only their presence.
//
// It runs before lambdas and containers, so containers deployed in the same
// plan already get the new values (run reads them from Glue at deploy).
func (p *Plan) planConfig(c *platform.Client, m *manifest.Manifest, st *State) {
	if !st.ConfigRead || st.ProjectConfig == nil {
		return
	}
	pc := st.ProjectConfig
	pid := p.ProjectID

	for _, k := range m.ConfigKeys() {
		k, v := k, m.Config[k]
		cur, ok := pc.Config[k]
		switch {
		case !ok:
			p.configChanged = true
			p.add(&Change{Resource: ResConfig, Name: k, Action: Create, apply: func(ctx context.Context) error {
				return c.SetProjectConfig(ctx, pid, k, v)
			}})
		case cur.Value != v:
			p.configChanged = true
			p.add(&Change{Resource: ResConfig, Name: k, Action: Update, Detail: "value changed", apply: func(ctx context.Context) error {
				return c.SetProjectConfig(ctx, pid, k, v)
			}})
		default:
			p.add(&Change{Resource: ResConfig, Name: k, Action: Noop})
		}
	}
	if m.Declared("config") {
		for _, k := range manifest.SortedKeys(pc.Config) {
			if _, ok := m.Config[k]; ok {
				continue
			}
			k := k
			if p.Prune {
				p.configChanged = true
			}
			p.orphan(&Change{Resource: ResConfig, Name: k, Detail: "not in config", apply: func(ctx context.Context) error {
				return c.DeleteProjectConfig(ctx, pid, k)
			}})
		}
	}

	var missing []string
	for _, name := range m.Secrets {
		if _, ok := pc.Secrets[name]; ok {
			p.add(&Change{Resource: ResSecret, Name: name, Action: Noop, Detail: "present"})
			continue
		}
		missing = append(missing, name)
		p.add(&Change{Resource: ResSecret, Name: name, Action: Missing, Detail: "no value: hola secrets set " + name})
	}
	if len(missing) > 0 {
		p.blocked = append(p.blocked, joinNames(missing))
	}
	if m.Declared("secrets") {
		for _, name := range manifest.SortedKeys(pc.Secrets) {
			if contains(m.Secrets, name) {
				continue
			}
			name := name
			if p.Prune {
				p.configChanged = true
			}
			p.orphan(&Change{Resource: ResSecret, Name: name, Detail: "not in secrets", apply: func(ctx context.Context) error {
				return c.DeleteProjectSecret(ctx, pid, name)
			}})
		}
	}
}

func joinNames(names []string) string {
	out := ""
	for i, n := range names {
		if i > 0 {
			out += ", "
		}
		out += n
	}
	return out
}
