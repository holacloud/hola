// Package pull exports the resources of a project into hola.yaml and local
// files (lambda code, static site), merging with what already exists.
package pull

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/plan"
	"github.com/holacloud/hola/internal/platform"
)

// Input of Pull.
type Input struct {
	Dir         string // where hola.yaml lives
	Env         string
	ProjectID   string
	Domain      string // written to the environment when not hola.cloud
	Existing    *manifest.Manifest
	Force       bool // overwrite local files and manifest entries that differ
	SkipRouters bool

	app string // recorded in the project by the last deploy
}

// FileAction is what happened to a local file.
type FileAction struct {
	Path   string `json:"path"`
	Action string `json:"action"` // create, update, noop, conflict
	Detail string `json:"detail,omitempty"`
}

// Result of Pull.
type Result struct {
	Env       string       `json:"env"`
	ProjectID string       `json:"project_id"`
	Manifest  FileAction   `json:"manifest"`
	Files     []FileAction `json:"files"`
	Conflicts int          `json:"conflicts"`
	Warnings  []string     `json:"warnings"`
}

func (r *Result) warn(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Remote is the manifest view of the project.
type Remote struct {
	Databases map[string]manifest.Database
	Static    *manifest.Static
	BucketID  string
	Lambdas   []manifest.Lambda
	Code      map[string]string // lambda name -> templated code
	Raw       map[string]string // lambda name -> code on the platform
	Values    manifest.Values   // ids of the project (placeholders)

	Buckets    []string             // buckets other than the static one
	Queues     []string             // names
	KV         []string             // KVNode collections
	Containers []manifest.Container // run services of the project
	Config     map[string]string    // project config (Glue)
	Secrets    []string             // names of the project secrets (Glue)
}

// Pull reads the project and writes hola.yaml + files under in.Dir.
func Pull(ctx context.Context, c *platform.Client, in Input) (*Result, error) {
	res := &Result{Env: in.Env, ProjectID: in.ProjectID, Files: []FileAction{}, Warnings: []string{}}
	m := in.Existing
	if m == nil {
		m = &manifest.Manifest{}
	}
	st, err := plan.ReadState(ctx, c, &manifest.Manifest{}, plan.ReadOptions{ProjectID: in.ProjectID, Everything: true, SkipRouters: in.SkipRouters})
	if err != nil {
		return nil, err
	}
	if st.ProjectErr != nil {
		res.warn("static config not pulled: can not read the routers (%s); use --skip-routers to silence", platform.AsError(st.ProjectErr).Message)
	}
	remote, err := BuildRemote(ctx, c, st, m, res)
	if err != nil {
		return nil, err
	}
	buildSections(st, m, in.ProjectID, remote, res)
	in.app = st.App

	// lambda code
	written := map[string]string{}
	for i := range remote.Lambdas {
		in.pullLambda(&remote.Lambdas[i], remote, written, res)
	}
	// static files
	if remote.Static != nil && remote.BucketID != "" {
		files, err := c.ListFiles(ctx, remote.BucketID, "")
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, f := range files {
			if seen[f.Name] || strings.Contains(f.Name, "..") || strings.HasPrefix(f.Name, "/") {
				continue
			}
			seen[f.Name] = true
			data, err := c.GetFile(ctx, remote.BucketID, f.Name)
			if err != nil {
				return nil, err
			}
			p := filepath.Join(in.Dir, filepath.FromSlash(remote.Static.Dir), filepath.FromSlash(f.Name))
			res.Files = append(res.Files, writeFile(p, data, in.Force))
		}
	}

	// manifest
	mpath := filepath.Join(in.Dir, manifest.DefaultFile)
	res.Manifest = mergeManifest(mpath, in, remote, res)

	for _, f := range append(res.Files, res.Manifest) {
		if f.Action == "conflict" {
			res.Conflicts++
		}
	}
	return res, nil
}

func lambdaExt(lang string) string {
	switch lang {
	case "static-html":
		return ".html"
	case "static-css":
		return ".css"
	}
	return ".js"
}

// BuildRemote converts the state into manifest entries.
func BuildRemote(ctx context.Context, c *platform.Client, st *plan.State, existing *manifest.Manifest, res *Result) (*Remote, error) {
	r := &Remote{Databases: map[string]manifest.Database{}, Code: map[string]string{}, Raw: map[string]string{}}
	values := manifest.Values{DBs: map[string]string{}, Buckets: map[string]string{}}
	r.Values = values

	for _, db := range st.Databases {
		if _, dup := r.Databases[db.Name]; dup {
			res.warn("database %q: several databases with that name, pulled %s only", db.Name, values.DBs[db.Name])
			continue
		}
		if !nameRe.MatchString(db.Name) {
			res.warn("database %q (%s): name not valid in a manifest, skipped", db.Name, db.ID)
			continue
		}
		values.DBs[db.Name] = db.ID
		d := manifest.Database{Collections: map[string]manifest.Collection{}}
		for _, col := range st.Collections[db.ID] {
			mc := manifest.Collection{}
			for _, ix := range st.Indexes[db.ID][col.Name] {
				switch ix.Type {
				case "map", "fts", "btree":
				default:
					res.warn("index %s/%s/%s: type %q is not supported in manifests, skipped", db.Name, col.Name, ix.Name, ix.Type)
					continue
				}
				mi := manifest.Index{Name: ix.Name, Field: ix.Field, Fields: ix.Fields, Sparse: ix.Sparse, Unique: ix.Unique}
				if ix.Type != manifest.DefaultIndexType {
					mi.Type = ix.Type
				}
				mc.Indexes = append(mc.Indexes, mi)
			}
			d.Collections[col.Name] = mc
		}
		r.Databases[db.Name] = d
	}

	if st.Project != nil {
		for _, raw := range st.Project.Routers {
			var rt plan.Router
			if json.Unmarshal(raw, &rt) != nil || plan.NormalizeType(rt.Type) != "static" {
				continue
			}
			bucketID, _ := rt.Config["bucket"].(string)
			name := ""
			for _, b := range st.Buckets {
				if b.ID == bucketID {
					name = b.Name
					break
				}
			}
			if name == "" {
				res.warn("static router: bucket %q not found", bucketID)
				break
			}
			s := &manifest.Static{Dir: "public/", Bucket: name}
			if existing.Static != nil && existing.Static.Dir != "" {
				s.Dir = existing.Static.Dir
			}
			if len(rt.Paths) > 0 && rt.Paths[0] != "/" {
				s.Path = rt.Paths[0]
			}
			if spa, _ := rt.Config["spa"].(bool); spa {
				s.SPA = true
			}
			if idx, _ := rt.Config["index"].(string); idx != "" && idx != manifest.DefaultStaticIndex {
				s.Index = idx
			}
			if root, _ := rt.Config["root"].(string); root != "" {
				res.warn("static router: root %q is not supported by the manifest, ignored", root)
			}
			if bad := manifest.ValidateHeaders(rt.HeadersOut); len(bad) > 0 {
				res.warn("static router: headers not pulled, hola.yaml can not declare %s (deploys keep them while static.headers is not declared)", strings.Join(manifest.SortedKeys(bad), ", "))
			} else if len(rt.HeadersOut) > 0 {
				s.Headers = rt.HeadersOut
			}
			r.Static = s
			r.BucketID = bucketID
			values.Buckets[name] = bucketID
			break
		}
	}

	// every bucket (the first of its name) can be a placeholder
	for _, b := range st.Buckets {
		if _, ok := values.Buckets[b.Name]; !ok && nameRe.MatchString(b.Name) {
			values.Buckets[b.Name] = b.ID
		}
	}

	files := map[string]string{}
	for _, l := range existing.Lambdas {
		files[l.Name] = l.File
	}
	lambdas := append([]platform.Lambda(nil), st.Lambdas...)
	sort.SliceStable(lambdas, func(i, j int) bool { return lambdas[i].Name < lambdas[j].Name })
	seen := map[string]bool{}
	count := map[string]int{}
	for _, l := range lambdas {
		count[l.Name]++
	}
	for _, l := range lambdas {
		if seen[l.Name] {
			continue
		}
		if count[l.Name] > 1 {
			res.warn("lambda %q: %d lambdas with that name, pulled %s only", l.Name, count[l.Name], l.ID)
		}
		if !nameRe.MatchString(l.Name) {
			res.warn("lambda %q (%s): name not valid in a manifest, skipped", l.Name, l.ID)
			continue
		}
		seen[l.Name] = true
		ml := manifest.Lambda{Name: l.Name, Method: strings.ToUpper(l.Method), Path: l.Path}
		if l.Language != "" && l.Language != manifest.DefaultLanguage {
			ml.Language = l.Language
		}
		ml.File = files[l.Name]
		if ml.File == "" {
			ml.File = path.Join("api", l.Name+lambdaExt(ml.Lang()))
		}
		r.Lambdas = append(r.Lambdas, ml)
		r.Code[l.Name] = manifest.Unrender(l.Code, values)
		r.Raw[l.Name] = l.Code
	}
	return r, nil
}

func writeFile(p string, data []byte, force bool) FileAction {
	a := FileAction{Path: p}
	cur, err := os.ReadFile(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		a.Action = "create"
	case err != nil:
		a.Action, a.Detail = "conflict", err.Error()
		return a
	case bytes.Equal(cur, data):
		a.Action = "noop"
		return a
	case !force:
		a.Action, a.Detail = "conflict", "local file differs from the project (use --force to overwrite)"
		return a
	default:
		a.Action = "update"
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		a.Action, a.Detail = "conflict", err.Error()
		return a
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		a.Action, a.Detail = "conflict", err.Error()
	}
	return a
}

func mergeManifest(mpath string, in Input, r *Remote, res *Result) FileAction {
	envEntry := manifest.Environment{ProjectID: in.ProjectID}
	if in.Domain != "" && in.Domain != platform.DefaultDomain {
		envEntry.Domain = in.Domain
	}
	original, err := os.ReadFile(mpath)
	if errors.Is(err, fs.ErrNotExist) {
		// the app recorded by the last deploy, so the pulled manifest is
		// the same app for `hola plan`
		project := in.app
		if project == "" {
			project = filepath.Base(absDir(in.Dir))
		}
		m := &manifest.Manifest{
			Project:      project,
			Environments: map[string]manifest.Environment{in.Env: envEntry},
			Static:       r.Static,
			Lambdas:      r.Lambdas,
			Databases:    r.Databases,
			Buckets:      r.Buckets,
			Queues:       r.Queues,
			KV:           r.KV,
			Config:       r.Config,
			Secrets:      r.Secrets,
			Containers:   r.Containers,
		}
		if len(m.Config) == 0 {
			m.Config = nil
		}
		data, err := manifest.Marshal(m)
		if err != nil {
			return FileAction{Path: mpath, Action: "conflict", Detail: err.Error()}
		}
		return writeFile(mpath, data, false)
	}
	if err != nil {
		return FileAction{Path: mpath, Action: "conflict", Detail: err.Error()}
	}
	doc, err := parseDoc(original)
	if err != nil {
		return FileAction{Path: mpath, Action: "conflict", Detail: err.Error()}
	}
	root := doc.Content[0]
	conflict := func(format string, args ...any) {
		res.Conflicts++
		res.warn("hola.yaml: "+format+" (use --force to take the project's)", args...)
	}
	changed := false
	set := func(parent *yaml.Node, key string, v any) {
		n, err := toNode(v)
		if err == nil {
			mapSet(parent, key, n)
			changed = true
		}
	}
	appendTo := func(seq *yaml.Node, v any) {
		if n, err := toNode(v); err == nil {
			seq.Content = append(seq.Content, n)
			changed = true
		}
	}
	replaceAt := func(seq *yaml.Node, i int, v any) {
		if n, err := toNode(v); err == nil {
			seq.Content[i] = n
			changed = true
		}
	}

	envs := mapEnsure(root, "environments")
	if mapGet(envs, in.Env) == nil {
		set(envs, in.Env, envEntry)
	} else if cur := mapGet(mapGet(envs, in.Env), "project_id"); cur != nil && cur.Value != in.ProjectID {
		// an environment without project_id (the project of the key) is kept
		conflict("environments.%s.project_id differs from %s", in.Env, in.ProjectID)
	}

	// databases
	if len(r.Databases) > 0 {
		dbs := mapEnsure(root, "databases")
		for _, name := range manifest.SortedKeys(r.Databases) {
			want := r.Databases[name]
			dbNode := mapGet(dbs, name)
			if dbNode == nil || dbNode.Kind != yaml.MappingNode {
				set(dbs, name, want)
				continue
			}
			if len(want.Collections) == 0 {
				continue
			}
			cols := mapEnsure(dbNode, "collections")
			for _, colName := range manifest.SortedKeys(want.Collections) {
				wantCol := want.Collections[colName]
				colNode := mapGet(cols, colName)
				if colNode == nil || colNode.Kind != yaml.MappingNode {
					set(cols, colName, wantCol)
					continue
				}
				if len(wantCol.Indexes) == 0 {
					continue
				}
				var curCol manifest.Collection
				_ = colNode.Decode(&curCol)
				ixs := seqEnsure(colNode, "indexes")
				for _, ix := range wantCol.Indexes {
					found := -1
					for i, c := range curCol.Indexes {
						if c.Name == ix.Name {
							found = i
						}
					}
					switch {
					case found < 0:
						appendTo(ixs, ix)
					case !sameIndex(curCol.Indexes[found], ix):
						if in.Force {
							replaceAt(ixs, found, ix)
						} else {
							conflict("index %s/%s/%s differs", name, colName, ix.Name)
						}
					}
				}
			}
		}
	}

	// static
	if r.Static != nil {
		cur := mapGet(root, "static")
		if cur == nil || cur.Kind != yaml.MappingNode {
			set(root, "static", r.Static)
		} else {
			var s manifest.Static
			_ = cur.Decode(&s)
			if s.BucketName() != r.Static.BucketName() || s.RoutePath() != r.Static.RoutePath() || s.SPA != r.Static.SPA || s.IndexFile() != r.Static.IndexFile() || !sameHeaders(s.Headers, r.Static.Headers) {
				if in.Force {
					want := *r.Static
					want.Dir = s.Dir
					if s.Headers == nil {
						want.Headers = nil // not declared: the router keeps its own
					}
					set(root, "static", want)
				} else {
					conflict("static differs from the static router (bucket %s, path %s, spa %v, headers)", r.Static.BucketName(), r.Static.RoutePath(), r.Static.SPA)
				}
			}
		}
	}

	// lambdas
	if len(r.Lambdas) > 0 {
		seq := seqEnsure(root, "lambdas")
		for _, l := range r.Lambdas {
			idx := -1
			var cur manifest.Lambda
			for i, item := range seq.Content {
				var x manifest.Lambda
				if item.Decode(&x) == nil && x.Name == l.Name {
					idx, cur = i, x
					break
				}
			}
			if idx < 0 {
				appendTo(seq, l)
				continue
			}
			if !strings.EqualFold(cur.Method, l.Method) || cur.Path != l.Path || cur.Lang() != l.Lang() || !sameIncludes(cur.Include, l.Include) {
				if in.Force {
					want := l
					want.File = cur.File
					replaceAt(seq, idx, want)
				} else {
					conflict("lambda %s differs (%s %s in the project)", l.Name, l.Method, l.Path)
				}
			}
		}
	}

	// buckets and secrets: names, appended when missing
	appendNames := func(key string, names []string) {
		if len(names) == 0 {
			return
		}
		seq := seqEnsure(root, key)
		have := map[string]bool{}
		for _, item := range seq.Content {
			have[item.Value] = true
		}
		for _, n := range names {
			if !have[n] {
				appendTo(seq, n)
			}
		}
	}
	appendNames("buckets", r.Buckets)
	appendNames("queues", r.Queues)
	appendNames("kv", r.KV)
	appendNames("secrets", r.Secrets)

	// config: project values, added when missing
	if len(r.Config) > 0 {
		cfg := mapEnsure(root, "config")
		for _, k := range manifest.SortedKeys(r.Config) {
			cur := mapGet(cfg, k)
			switch {
			case cur == nil:
				set(cfg, k, r.Config[k])
			case cur.Value != r.Config[k]:
				if in.Force {
					set(cfg, k, r.Config[k])
				} else {
					conflict("config.%s differs from the project", k)
				}
			}
		}
	}

	// containers: the source (build, image, tag) of an existing entry is kept
	if len(r.Containers) > 0 {
		seq := seqEnsure(root, "containers")
		for _, ct := range r.Containers {
			idx := -1
			var cur manifest.Container
			for i, item := range seq.Content {
				var x manifest.Container
				if item.Decode(&x) == nil && x.Name == ct.Name {
					idx, cur = i, x
					break
				}
			}
			if idx < 0 {
				appendTo(seq, ct)
				continue
			}
			// compared rendered: hola.yaml may have ${db.x} where the project
			// has the id, or a ${config.X} that pull can not guess
			rendered := func(env map[string]string) map[string]string {
				out := map[string]string{}
				for k, v := range env {
					if s, ok := in.render(v, r); ok {
						v = s
					}
					out[k] = v
				}
				return out
			}
			curR, ctR := cur, ct
			curR.Env, ctR.Env = rendered(cur.Env), rendered(ct.Env)
			if !sameContainer(curR, ctR) {
				if in.Force {
					want := ct
					want.Env = map[string]string{}
					for k, v := range ct.Env {
						if text, ok := cur.Env[k]; ok && curR.Env[k] == ctR.Env[k] {
							v = text // same value: keep what the author wrote
						}
						want.Env[k] = v
					}
					want.Build, want.Image, want.Tag = cur.Build, cur.Image, cur.Tag
					replaceAt(seq, idx, want)
				} else {
					conflict("container %s differs (port, cpu, memory, env or path in the project)", ct.Name)
				}
			}
		}
	}

	if !changed {
		return FileAction{Path: mpath, Action: "noop"}
	}
	data, err := encodeDoc(doc)
	if err != nil {
		return FileAction{Path: mpath, Action: "conflict", Detail: err.Error()}
	}
	if _, err := manifest.Parse(data); err != nil {
		return FileAction{Path: mpath, Action: "conflict", Detail: "merged manifest is not valid: " + err.Error()}
	}
	if err := os.WriteFile(mpath, data, 0o644); err != nil {
		return FileAction{Path: mpath, Action: "conflict", Detail: err.Error()}
	}
	return FileAction{Path: mpath, Action: "update"}
}

// sameHeaders compares static.headers with the ones of the router; not
// declared (nil) is not a difference.
func sameHeaders(local, remote map[string]string) bool {
	if local == nil {
		return true
	}
	canonical := func(h map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range h {
			out[http.CanonicalHeaderKey(k)] = v
		}
		return out
	}
	return maps.Equal(canonical(local), canonical(remote))
}

func sameIndex(a, b manifest.Index) bool {
	return a.IndexType() == b.IndexType() && a.Field == b.Field && strings.Join(a.Fields, ",") == strings.Join(b.Fields, ",") && a.Sparse == b.Sparse && a.Unique == b.Unique
}

func absDir(d string) string {
	a, err := filepath.Abs(d)
	if err != nil {
		return d
	}
	return a
}
