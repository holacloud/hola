package plan

import (
	"context"
	"fmt"
	"strings"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// Limits is what the containers of the deploy need from the plan of the
// account.
type Limits struct {
	// Plan is the name of the plan.
	Plan string `json:"plan"`
	// Active containers of the account now (every project), how many this
	// deploy adds and how many the plan allows (nil: no limit).
	Containers    int  `json:"containers"`
	Adds          int  `json:"adds"`
	MaxContainers *int `json:"max_containers"`
	// Exceeded are the limits that the deploy does not respect: deploy
	// refuses (plan_limit).
	Exceeded []LimitExceeded `json:"exceeded"`
}

// LimitExceeded is a limit of the plan that the deploy goes over.
type LimitExceeded struct {
	// Limit is the name in run's API: containers, cpus, memory_bytes,
	// total_cpus, total_memory_bytes or env_vars.
	Limit     string  `json:"limit"`
	Container string  `json:"container"`
	Max       float64 `json:"max"`
	Wanted    float64 `json:"wanted"`
	Message   string  `json:"message"`
}

// containerStep is a container of the deploy that is created or changed.
type containerStep struct {
	name   string
	exists bool
	active bool
	cur    platform.RunConfig // saved config
	want   platform.RunConfig
}

const cpuEpsilon = 1e-9

// checkLimits applies the rules of run (run checks what grows, in the order
// of the deploy) to the steps. stopped are containers that stop before.
func checkLimits(rp *platform.RunPlan, steps []containerStep, stopped []platform.RunConfig) []LimitExceeded {
	exceeded := []LimitExceeded{}
	seen := map[string]bool{}
	u, l := rp.Usage, rp.Limits
	for _, c := range stopped {
		u.Containers--
		u.TotalCPUs -= c.CPUs
		u.TotalMemoryBytes -= c.MemoryBytes
	}
	for _, s := range steps {
		over := func(limit string, max, wanted float64, format string, args ...any) {
			if !seen[limit+" "+s.name] {
				seen[limit+" "+s.name] = true
				exceeded = append(exceeded, LimitExceeded{Limit: limit, Container: s.name, Max: max, Wanted: wanted, Message: "container " + s.name + ": " + fmt.Sprintf(format, args...)})
			}
		}
		// set moves the container from one config to the next one, with the
		// checks of run
		set := func(base, next platform.RunConfig, wasActive bool) {
			before := u
			if wasActive {
				u.TotalCPUs -= base.CPUs
				u.TotalMemoryBytes -= base.MemoryBytes
			} else {
				u.Containers++
			}
			u.TotalCPUs += next.CPUs
			u.TotalMemoryBytes += next.MemoryBytes
			if l.Containers != nil && !wasActive && u.Containers > *l.Containers {
				over("containers", float64(*l.Containers), float64(u.Containers), "it would be active container number %d of the account (the plan allows %d, in all its projects)", u.Containers, *l.Containers)
			}
			if l.TotalCPUs != nil && u.TotalCPUs > before.TotalCPUs+cpuEpsilon && u.TotalCPUs > *l.TotalCPUs+cpuEpsilon {
				over("total_cpus", *l.TotalCPUs, u.TotalCPUs, "the active containers of the account would have %.4g CPUs (the plan allows %.4g)", u.TotalCPUs, *l.TotalCPUs)
			}
			if l.TotalMemoryBytes != nil && u.TotalMemoryBytes > before.TotalMemoryBytes && u.TotalMemoryBytes > *l.TotalMemoryBytes {
				over("total_memory_bytes", float64(*l.TotalMemoryBytes), float64(u.TotalMemoryBytes), "the active containers of the account would have %s of memory (the plan allows %s)", manifest.FormatMemory(u.TotalMemoryBytes), manifest.FormatMemory(*l.TotalMemoryBytes))
			}
		}
		if s.exists && !s.active {
			set(platform.RunConfig{}, s.cur, false) // resumed first, with its config
			set(s.cur, s.want, true)
		} else {
			set(s.cur, s.want, s.active)
		}
		if l.CPUs != nil && s.want.CPUs > s.cur.CPUs+cpuEpsilon && s.want.CPUs > *l.CPUs+cpuEpsilon {
			over("cpus", *l.CPUs, s.want.CPUs, "cpu %.4g (the plan allows %.4g per container)", s.want.CPUs, *l.CPUs)
		}
		if l.MemoryBytes != nil && s.want.MemoryBytes > s.cur.MemoryBytes && s.want.MemoryBytes > *l.MemoryBytes {
			over("memory_bytes", float64(*l.MemoryBytes), float64(s.want.MemoryBytes), "memory %s (the plan allows %s per container)", manifest.FormatMemory(s.want.MemoryBytes), manifest.FormatMemory(*l.MemoryBytes))
		}
		if n := len(s.want.Env); l.EnvVars != nil && n > len(s.cur.Env) && n > *l.EnvVars {
			over("env_vars", float64(*l.EnvVars), float64(n), "%d environment variables, env and config (the plan allows %d per container)", n, *l.EnvVars)
		}
	}
	return exceeded
}

// planLimits compares the containers of the deploy with the plan of the
// account. It returns true when the deploy only fits if the orphan
// containers that --prune stops are stopped before the new ones start.
func (p *Plan) planLimits(c *platform.Client, steps []containerStep, orphans []platform.RunConfig) (stopFirst bool) {
	if len(steps) == 0 {
		return false
	}
	adds := 0
	grows := false
	for _, s := range steps {
		if !s.active {
			adds++
		}
		grows = grows || !s.active || s.want.CPUs > s.cur.CPUs || s.want.MemoryBytes > s.cur.MemoryBytes || len(s.want.Env) > len(s.cur.Env)
	}
	if !grows {
		return false // run never refuses it
	}
	rp, err := c.GetRunPlan(context.Background())
	if err != nil {
		e := platform.AsError(err)
		old := e.Status == 404 || e.Status == 405 || e.Status == 403 && strings.Contains(e.Message, "repository is required")
		if !old { // a run without plans has nothing to check
			p.warn("the limits of the plan could not be checked (%s): run may refuse a container during the deploy", e.Message)
		}
		return false
	}
	if !rp.Enabled || rp.Unlimited || rp.Admin {
		return false
	}
	name := rp.Plan.Name
	if name == "" {
		name = rp.Plan.ID
	}
	p.Limits = &Limits{Plan: name, Containers: rp.Usage.Containers, Adds: adds, MaxContainers: rp.Limits.Containers, Exceeded: checkLimits(rp, steps, nil)}
	if len(p.Limits.Exceeded) == 0 || len(orphans) == 0 {
		return false
	}
	after := checkLimits(rp, steps, orphans)
	if p.Prune {
		if len(after) < len(p.Limits.Exceeded) {
			p.Limits.Exceeded = after
			return true
		}
		return false
	}
	p.pruneHelps = len(after) == 0
	return false
}

// limitsError is the reason why the plan of the account does not allow the
// deploy.
func (p *Plan) limitsError() error {
	if p.Limits == nil || len(p.Limits.Exceeded) == 0 {
		return nil
	}
	var msgs []string
	for _, e := range p.Limits.Exceeded {
		msgs = append(msgs, e.Message)
	}
	hint := "stop another container of the account in the console, ask for less in hola.yaml, or get a bigger plan"
	if p.pruneHelps {
		hint = "--prune stops the containers that are not in hola.yaml (" + strings.Join(p.orphanContainers, ", ") + ") and then it fits; or " + hint
	}
	return platform.Errorf("plan_limit", hint, "the deploy goes over the plan %s: %s", p.Limits.Plan, strings.Join(msgs, "; "))
}
