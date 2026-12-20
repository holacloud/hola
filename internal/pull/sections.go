package pull

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/plan"
	"github.com/holacloud/hola/internal/platform"
)

// buildSections adds the buckets, config, secrets and containers of the
// project to the remote view. Config and secret names come from Glue
// (project config); container env entries equal to the project config (or
// to the config of the existing manifest) are left to config.
func buildSections(st *plan.State, existing *manifest.Manifest, projectID string, r *Remote, res *Result) {
	r.Config = map[string]string{}
	switch {
	case st.ConfigErr != nil:
		res.warn("config and secrets not pulled: can not read the project config (%s)", platform.AsError(st.ConfigErr).Message)
	case st.ProjectConfig != nil:
		for k, v := range st.ProjectConfig.Config {
			r.Config[k] = v.Value
		}
		r.Secrets = manifest.SortedKeys(st.ProjectConfig.Secrets)
	}
	staticBucket := ""
	if r.Static != nil {
		staticBucket = r.Static.BucketName()
	}
	seen := map[string]bool{}
	for _, b := range st.Buckets {
		if b.Name == staticBucket || seen[b.Name] {
			continue
		}
		seen[b.Name] = true
		if !nameRe.MatchString(b.Name) {
			res.warn("bucket %q (%s): name not valid in a manifest, skipped", b.Name, b.ID)
			continue
		}
		r.Buckets = append(r.Buckets, b.Name)
	}
	sort.Strings(r.Buckets)

	if st.RunErr != nil {
		res.warn("containers not pulled: can not list the run services (%s)", platform.AsError(st.RunErr).Message)
		return
	}
	paths := map[string]string{}
	if st.Project != nil {
		for _, raw := range st.Project.Routers {
			var rt plan.Router
			if json.Unmarshal(raw, &rt) != nil || plan.NormalizeType(rt.Type) != "container" || len(rt.Paths) == 0 {
				continue
			}
			if svc, _ := rt.Config["service"].(string); svc != "" && paths[svc] == "" {
				paths[svc] = manifest.NormalizeRoutePath(rt.Paths[0])
			}
		}
	}
	legacy := map[string]bool{}
	services := append([]platform.RunService(nil), st.RunServices...)
	sort.Slice(services, func(i, j int) bool { return services[i].Repository < services[j].Repository })
	for _, svc := range services {
		name, ok := strings.CutPrefix(svc.Repository, projectID+"/")
		if !ok || strings.Contains(name, "/") {
			res.warn("container %s: repository outside <project-id>/<name>, skipped", svc.Repository)
			continue
		}
		var d *platform.RunDeployment
		if d = svc.Current(); d == nil {
			d = svc.Deployment(svc.ActiveDeploymentID)
		}
		if d == nil && len(svc.Deployments) > 0 {
			d = &svc.Deployments[len(svc.Deployments)-1]
		}
		if d == nil || d.Reference == "" {
			res.warn("container %s: no image deployed yet, skipped", name)
			continue
		}
		cfg := svc.DesiredConfig
		ct := manifest.Container{Name: name, Tag: d.Reference, Path: paths[name]}
		if cfg.InternalPort != manifest.DefaultPort {
			ct.Port = cfg.InternalPort
		}
		if cfg.CPUs != manifest.DefaultCPU {
			ct.CPU = cfg.CPUs
		}
		if cfg.MemoryBytes != manifest.DefaultMemory {
			ct.Memory = manifest.FormatMemory(cfg.MemoryBytes)
		}
		for k, v := range cfg.Env {
			if cv, ok := existing.Config[k]; ok && cv == v {
				continue
			}
			if cv, ok := r.Config[k]; ok && cv == v {
				continue
			}
			if ct.Env == nil {
				ct.Env = map[string]string{}
			}
			ct.Env[k] = v
		}
		if svc.Suspended {
			res.warn("container %s is stopped (suspended): hola deploy resumes it", name)
		}
		for _, s := range svc.SecretEnv {
			legacy[s] = true
		}
		r.Containers = append(r.Containers, ct)
	}
	if len(legacy) > 0 {
		res.warn("legacy per-container secrets in run (not pulled, they override the project secrets): %s; store them as project secrets with hola secrets set NAME", strings.Join(manifest.SortedKeys(legacy), ", "))
	}
}

// sameContainer compares what pull can read back (not the image source).
func sameContainer(a, b manifest.Container) bool {
	ma, _ := a.MemoryBytes()
	mb, _ := b.MemoryBytes()
	ea, eb := a.Env, b.Env
	if len(ea) == 0 {
		ea = nil
	}
	if len(eb) == 0 {
		eb = nil
	}
	return a.InternalPort() == b.InternalPort() && a.CPUs() == b.CPUs() && ma == mb && a.RoutePath() == b.RoutePath() && reflect.DeepEqual(ea, eb)
}

// sameRendered tells whether the local file of a lambda, once its
// placeholders are rendered with the ids and config of the project, is the
// code on the platform (then the local file is kept as it is).
func sameRendered(p string, r *Remote, name string, in Input) bool {
	local, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	v := r.Values
	v.Env = in.Env
	if in.Existing != nil {
		v.Config = in.Existing.Config
	}
	out, pending, err := manifest.Render(string(local), v)
	return err == nil && len(pending) == 0 && out == r.Raw[name]
}
