package plan

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/holacloud/hola/internal/image"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// ---- buckets ----

// planBuckets creates the buckets of `buckets:`. With the key declared, the
// other buckets of the project are orphans; --prune deletes only the empty
// ones (files does not delete the files of a deleted bucket, and a bucket
// with files is data).
func (p *Plan) planBuckets(c *platform.Client, m *manifest.Manifest, st *State) {
	staticBucket := ""
	if m.Static != nil {
		staticBucket = m.Static.BucketName()
	}
	for _, name := range m.Buckets {
		name := name
		if name == staticBucket {
			continue
		}
		if b := firstBucket(st.Buckets, name); b.ID != "" {
			p.add(&Change{Resource: ResBucket, Name: name, Action: Noop, Detail: b.ID})
			continue
		}
		p.add(&Change{Resource: ResBucket, Name: name, Action: Create, apply: func(ctx context.Context) error {
			out, err := c.CreateBucket(ctx, name)
			if err != nil {
				return err
			}
			if out.ID == "" {
				return fmt.Errorf("the platform did not return the id of bucket %q", name)
			}
			p.ids.Buckets[name] = out.ID
			return nil
		}})
	}
	if !m.Declared("buckets") {
		return
	}
	managed := map[string]bool{}
	for _, name := range m.BucketNames() {
		managed[firstBucket(st.Buckets, name).ID] = true
	}
	buckets := append([]platform.Bucket(nil), st.Buckets...)
	sort.SliceStable(buckets, func(i, j int) bool {
		if buckets[i].Name != buckets[j].Name {
			return buckets[i].Name < buckets[j].Name
		}
		return buckets[i].ID < buckets[j].ID
	})
	for _, b := range buckets {
		if managed[b.ID] {
			continue
		}
		id := b.ID
		if n := len(st.Files[id]); n > 0 {
			// never deleted, not even with --prune
			p.add(&Change{Resource: ResBucket, Name: b.Name, Action: Orphan, NoPrune: true, Detail: fmt.Sprintf("%s has %d files: hola only deletes empty buckets (empty it in the console)", id, n)})
			continue
		}
		p.orphan(&Change{Resource: ResBucket, Name: b.Name, Detail: id + " (empty)", apply: func(ctx context.Context) error {
			return c.DeleteBucket(ctx, id)
		}})
	}
}

// ---- containers ----

// Repository is the run repository of a container of the project.
func Repository(projectID, name string) string { return projectID + "/" + name }

var repoRe = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)

// containerTag is the tag deployed for a container (content addressed for
// build and image).
func containerTag(m *manifest.Manifest, ct manifest.Container) (string, string, error) {
	switch ct.Source() {
	case "build":
		tag, err := image.BuildTag(m.Abs(ct.Build))
		if err != nil {
			return "", "", platform.Errorf("invalid_manifest", "", "container %s: build %s: %v", ct.Name, ct.Build, err)
		}
		return tag, "build " + ct.Build, nil
	case "image":
		return image.ImageTag(ct.Image), "image " + ct.Image, nil
	}
	return ct.Tag, "tag " + ct.Tag, nil
}

// wantConfig is the run config of a container on top of the current one.
func wantConfig(m *manifest.Manifest, ct manifest.Container, cur platform.RunConfig) platform.RunConfig {
	mem, _ := ct.MemoryBytes()
	out := cur
	out.InternalPort = ct.InternalPort()
	out.CPUs = ct.CPUs()
	out.MemoryBytes = mem
	out.Env = m.ContainerEnv(ct)
	return out
}

// configDiff lists the differences of the managed fields (env keys only:
// values are not printed).
func configDiff(cur, want platform.RunConfig) []string {
	var d []string
	if cur.InternalPort != want.InternalPort {
		d = append(d, fmt.Sprintf("port %d -> %d", cur.InternalPort, want.InternalPort))
	}
	if cur.CPUs != want.CPUs {
		d = append(d, fmt.Sprintf("cpu %g -> %g", cur.CPUs, want.CPUs))
	}
	if cur.MemoryBytes != want.MemoryBytes {
		d = append(d, fmt.Sprintf("memory %s -> %s", manifest.FormatMemory(cur.MemoryBytes), manifest.FormatMemory(want.MemoryBytes)))
	}
	var add, del, chg []string
	for _, k := range manifest.SortedKeys(want.Env) {
		v, ok := cur.Env[k]
		switch {
		case !ok:
			add = append(add, k)
		case v != want.Env[k]:
			chg = append(chg, k)
		}
	}
	for _, k := range manifest.SortedKeys(cur.Env) {
		if _, ok := want.Env[k]; !ok {
			del = append(del, k)
		}
	}
	if len(add) > 0 {
		d = append(d, "env +"+strings.Join(add, " +"))
	}
	if len(chg) > 0 {
		d = append(d, "env ~"+strings.Join(chg, " ~"))
	}
	if len(del) > 0 {
		d = append(d, "env -"+strings.Join(del, " -"))
	}
	return d
}

// DeployPoll is how often a deployment is polled while waiting for it.
var DeployPoll = time.Second

func (p *Plan) progress(format string, args ...any) {
	if p.opts.Progress != nil {
		p.opts.Progress(fmt.Sprintf(format, args...))
	}
}

func (p *Plan) planContainers(c *platform.Client, m *manifest.Manifest, st *State) error {
	if !st.RunRead {
		return nil
	}
	byRepo := map[string]*platform.RunService{}
	for i := range st.RunServices {
		byRepo[st.RunServices[i].Repository] = &st.RunServices[i]
	}
	managed := map[string]bool{}
	for _, ct := range m.Containers {
		ct := ct
		repo := Repository(p.ProjectID, ct.Name)
		if !repoRe.MatchString(repo) {
			return platform.Errorf("invalid_manifest", "", "container %s: %s is not a valid run repository (project id %s)", ct.Name, repo, p.ProjectID)
		}
		managed[repo] = true
		tag, source, err := containerTag(m, ct)
		if err != nil {
			return err
		}
		svc := byRepo[repo]

		// secrets: presence only, never values
		var missing []string
		for _, name := range m.Secrets {
			if svc != nil && contains(svc.SecretEnv, name) {
				p.add(&Change{Resource: ResSecret, Name: ct.Name + "/" + name, Action: Noop, Detail: "present"})
			} else {
				missing = append(missing, name)
				p.add(&Change{Resource: ResSecret, Name: ct.Name + "/" + name, Action: Missing, Detail: "no value: hola secrets set " + name})
			}
		}
		removed := false
		if svc != nil {
			for _, name := range svc.SecretEnv {
				if contains(m.Secrets, name) {
					continue
				}
				name := name
				if p.Prune {
					removed = true
				}
				p.orphan(&Change{Resource: ResSecret, Name: ct.Name + "/" + name, Detail: "not in secrets", apply: func(ctx context.Context) error {
					return c.DeleteRunSecret(ctx, repo, name)
				}})
			}
		}

		desc := source
		if rp := ct.RoutePath(); rp != "" {
			desc += ", at " + rp
		}
		if svc == nil {
			ch := &Change{Resource: ResContainer, Name: ct.Name, Action: Create, Detail: desc + " (" + tag + ")", apply: func(ctx context.Context) error {
				if err := c.CreateRunService(ctx, repo); err != nil && !platform.IsStatus(err, 409) {
					return err
				}
				return p.deployContainer(ctx, c, m, ct, repo, tag, true, true)
			}}
			p.add(ch)
			if len(missing) > 0 {
				p.blocked = append(p.blocked, ct.Name+": "+strings.Join(missing, ", "))
			}
			continue
		}
		if f := svc.LastFailed(); f != nil {
			p.warn("container %s: the last deployment (%s) failed: %s", ct.Name, f.Reference, truncate(f.Error, 300))
		}
		want := wantConfig(m, ct, svc.DesiredConfig)
		diffs := configDiff(svc.DesiredConfig, want)
		cfgChanged := len(diffs) > 0
		cur := svc.Current()
		needPush := cur == nil || cur.Reference != tag
		switch {
		case svc.Suspended:
			diffs = append(diffs, "suspended: resume")
		case cur == nil:
			diffs = append(diffs, "not running")
		case cur.Reference != tag:
			diffs = append(diffs, "image "+cur.Reference+" -> "+tag)
		}
		needDeploy := false
		if !needPush {
			if d := configDiff(cur.Config, want); len(d) > 0 && !cfgChanged {
				diffs = append(diffs, "running config differs from the saved one ("+strings.Join(d, ", ")+")")
			}
			needDeploy = cfgChanged || len(configDiff(cur.Config, want)) > 0 || svc.SecretsPending || removed || svc.Suspended
			if svc.SecretsPending {
				diffs = append(diffs, "secrets changed")
			} else if removed {
				diffs = append(diffs, "secrets removed")
			}
		}
		if len(diffs) == 0 && !needDeploy && !needPush {
			status := "running"
			if cur != nil {
				status = cur.Status
			}
			p.add(&Change{Resource: ResContainer, Name: ct.Name, Action: Noop, Detail: desc + " (" + tag + ", " + status + ")"})
			continue
		}
		suspended := svc.Suspended
		p.add(&Change{Resource: ResContainer, Name: ct.Name, Action: Update, Detail: strings.Join(diffs, ", "), apply: func(ctx context.Context) error {
			if suspended {
				if err := c.ResumeRunService(ctx, repo); err != nil {
					return err
				}
			}
			return p.deployContainer(ctx, c, m, ct, repo, tag, cfgChanged, needPush)
		}})
		if len(missing) > 0 {
			p.blocked = append(p.blocked, ct.Name+": "+strings.Join(missing, ", "))
		}
		if ct.Source() == "tag" && needPush {
			if ok, err := c.HasManifest(context.Background(), repo, tag); err == nil && !ok {
				p.warn("container %s: tag %s is not in the registry of %s: push it first", ct.Name, tag, repo)
			}
		}
	}
	if !m.Declared("containers") {
		return nil
	}
	orphans := append([]platform.RunService(nil), st.RunServices...)
	sort.Slice(orphans, func(i, j int) bool { return orphans[i].Repository < orphans[j].Repository })
	for _, svc := range orphans {
		if managed[svc.Repository] || svc.Suspended {
			continue // a stopped orphan is what --prune leaves
		}
		repo := svc.Repository
		if p.Prune {
			p.pruned = append(p.pruned, svc.Name())
		}
		p.orphan(&Change{Resource: ResContainer, Name: svc.Name(), Detail: repo + ": --prune stops it and removes its container routers (run has no delete; images and config are kept)", apply: func(ctx context.Context) error {
			return c.StopRunService(ctx, repo)
		}})
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// deployContainer saves the config (when it changed), then pushes the image
// (a new tag: run deploys it) or redeploys the current one, and waits for
// the deployment.
func (p *Plan) deployContainer(ctx context.Context, c *platform.Client, m *manifest.Manifest, ct manifest.Container, repo, tag string, saveConfig, push bool) error {
	svc, err := c.GetRunService(ctx, repo)
	if err != nil {
		return err
	}
	if saveConfig {
		want := wantConfig(m, ct, svc.DesiredConfig)
		if err := c.SetRunConfig(ctx, repo, want); err != nil {
			return err
		}
	}
	known := map[string]bool{}
	for _, d := range svc.Deployments {
		known[d.ID] = true
	}
	deploymentID := ""
	switch {
	case push && ct.Source() == "tag":
		p.progress("container %s: deploying tag %s", ct.Name, tag)
		if err := image.Retag(ctx, c, repo, tag); err != nil {
			return err
		}
	case push:
		if p.opts.Docker == nil {
			return platform.Errorf("docker_not_found", "", "no docker to build the image of container %s", ct.Name)
		}
		src := image.Source{Name: ct.Name, Tag: tag}
		if ct.Source() == "build" {
			src.Build = m.Abs(ct.Build)
			p.progress("container %s: docker build %s", ct.Name, ct.Build)
		} else {
			src.Image = ct.Image
			p.progress("container %s: exporting %s", ct.Name, ct.Image)
		}
		if err := image.Push(ctx, p.opts.Docker, c, repo, tag, src, p.opts.Progress); err != nil {
			return err
		}
	default:
		d, err := c.DeployRunService(ctx, repo)
		if err != nil {
			return err
		}
		deploymentID = d.ID
	}
	return p.waitDeployment(ctx, c, ct.Name, repo, tag, deploymentID, known)
}

// waitDeployment polls the service until the new deployment runs or fails.
func (p *Plan) waitDeployment(ctx context.Context, c *platform.Client, name, repo, tag, id string, known map[string]bool) error {
	timeout := 3 * time.Minute
	deadline := time.Now().Add(timeout)
	announced := false
	for {
		svc, err := c.GetRunService(ctx, repo)
		if err != nil {
			return err
		}
		var d *platform.RunDeployment
		if id != "" {
			d = svc.Deployment(id)
		} else {
			for i := len(svc.Deployments) - 1; i >= 0; i-- {
				if !known[svc.Deployments[i].ID] && svc.Deployments[i].Reference == tag {
					d = &svc.Deployments[i]
					break
				}
			}
		}
		if d != nil {
			if !announced {
				timeout = time.Duration(d.Config.StartupTimeoutSeconds+d.Config.StabilitySeconds)*time.Second + 2*time.Minute
				deadline = time.Now().Add(timeout)
				announced = true
				p.progress("container %s: deployment %s %s", name, d.ID, d.Status)
			}
			switch d.Status {
			case "running":
				return nil
			case "failed", "stopped", "retired":
				return platform.Errorf("deploy_failed", "hola logs --source run shows the output of the container", "container %s: deployment %s %s: %s", name, d.ID, d.Status, truncate(d.Error, 1000))
			}
		}
		if time.Now().After(deadline) {
			return platform.Errorf("deploy_timeout", "the deployment goes on in run: check it with hola plan or the console", "container %s: the deployment did not finish in %s", name, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(DeployPoll):
		}
	}
}

// ---- schedules ----

// planSchedules lists the schedules as skipped: the platform has no cron.
func (p *Plan) planSchedules(m *manifest.Manifest) {
	for _, s := range m.Schedules {
		target := s.Call
		if target == "" {
			target = "http " + s.HTTP
		}
		p.add(&Change{Resource: ResSchedule, Name: s.Name, Action: Skip, Detail: s.Cron + " -> " + target + ": not deployed, the platform has no cron scheduler"})
	}
}
