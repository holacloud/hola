package plan

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/holacloud/hola/internal/image"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// Actions.
const (
	Create = "create"
	Update = "update"
	Delete = "delete"
	Noop   = "noop"
	// Orphan exists in the project but not in the manifest: deleted only
	// with --prune.
	Orphan = "orphan"
	// Skip is a step that was not evaluated (e.g. --skip-routers) or that
	// the platform does not support (schedules).
	Skip = "skip"
	// Missing is a secret declared in the manifest without a value on the
	// platform: `hola secrets set NAME` stores it.
	Missing = "missing"
)

// Resources, in deploy order.
const (
	ResDatabase   = "database"
	ResCollection = "collection"
	ResIndex      = "index"
	ResBucket     = "bucket"
	ResQueue      = "queue"
	ResKV         = "kv"
	ResFile       = "file"
	ResConfig     = "config"
	ResSecret     = "secret"
	ResLambda     = "lambda"
	ResContainer  = "container"
	ResSchedule   = "schedule"
	ResRouters    = "routers"
)

// Change is one step of the plan.
type Change struct {
	Resource string `json:"resource"`
	Name     string `json:"name"`
	Action   string `json:"action"`
	Detail   string `json:"detail,omitempty"`
	// NoPrune marks an orphan that --prune never deletes (a bucket with
	// files).
	NoPrune bool `json:"no_prune,omitempty"`

	apply func(ctx context.Context) error
}

// Plan is the list of changes for an environment.
type Plan struct {
	Env       string `json:"env"`
	ProjectID string `json:"project_id"`
	// ProjectSource tells who decided the project (deploy.ProjectSource) and
	// ProjectFolder the associated folder, when it was a folder.
	ProjectSource string            `json:"project_source,omitempty"`
	ProjectFolder string            `json:"project_folder,omitempty"`
	Endpoint      platform.Endpoint `json:"endpoint"`
	Prune         bool              `json:"prune"`
	Changes       []*Change         `json:"changes"`
	Summary       map[string]int    `json:"summary"`
	Hosts         []string          `json:"hosts,omitempty"`
	Warnings      []string          `json:"warnings"`
	App           *App              `json:"app,omitempty"`
	// Routes kept for orphans and routes that stop being served (nil: none).
	Routes *Routes `json:"routes,omitempty"`

	ids *IDs
	// blocked lists the secrets declared without a value in Glue: Apply
	// refuses.
	blocked []string
	opts    Options
	config  map[string]string
	// configChanged is true when the plan changes the project config or
	// secrets: running containers are redeployed to get them.
	configChanged bool
	// Limits of the plan of the account, when the deploy starts or grows
	// containers and the plan has limits.
	Limits *Limits `json:"limits,omitempty"`
	// pruneHelps: the deploy would fit with --prune.
	pruneHelps bool
	// orphanContainers are the active containers that are not in the
	// manifest: --prune stops them and removes their container routers.
	orphanContainers []string
}

// Options of the plan.
type Options struct {
	Env         string
	ProjectID   string
	Prune       bool
	SkipRouters bool
	// Docker builds and exports the images of containers (build, image).
	Docker image.Docker
	// Progress receives progress lines of long steps (image uploads,
	// waiting for deployments); nil to ignore.
	Progress func(string)
}

func (p *Plan) add(c *Change) { p.Changes = append(p.Changes, c) }

func (p *Plan) warn(format string, args ...any) {
	p.Warnings = append(p.Warnings, fmt.Sprintf(format, args...))
}

// HasChanges reports whether applying the plan changes something.
func (p *Plan) HasChanges() bool {
	for _, c := range p.Changes {
		if c.Action == Create || c.Action == Update || c.Action == Delete {
			return true
		}
	}
	return false
}

// PrunedRoutes is how many routes --prune stops serving.
func (p *Plan) PrunedRoutes() int {
	if !p.Prune || p.Routes == nil {
		return 0
	}
	n := 0
	for _, r := range p.Routes.Removed {
		if strings.Contains(r.Reason, "--prune") {
			n++
		}
	}
	return n
}

// HasDeletes reports whether the plan deletes something, or stops serving
// routes because of --prune.
func (p *Plan) HasDeletes() bool {
	if p.PrunedRoutes() > 0 {
		return true
	}
	for _, c := range p.Changes {
		if c.Action == Delete {
			return true
		}
	}
	return false
}

func (p *Plan) summarize() {
	p.Summary = map[string]int{Create: 0, Update: 0, Delete: 0, Noop: 0, Orphan: 0, Missing: 0}
	for _, c := range p.Changes {
		p.Summary[c.Action]++
	}
	if p.Warnings == nil {
		p.Warnings = []string{}
	}
}

// Build computes the plan. The manifest must be valid.
func Build(c *platform.Client, m *manifest.Manifest, st *State, o Options) (*Plan, error) {
	p := &Plan{Env: o.Env, ProjectID: o.ProjectID, Endpoint: c.Endpoint, Prune: o.Prune, ids: st.KnownIDs(m), opts: o, config: m.Config}
	p.planApp(c, m, st)
	p.planDatabases(c, m, st)
	if err := p.planStatic(c, m, st); err != nil {
		return nil, err
	}
	p.planBuckets(c, m, st)
	p.planNamed(queueKind(c), m, st.Queues)
	p.planNamed(kvKind(c), m, st.KV)
	p.planConfig(c, m, st)
	if err := p.planLambdas(c, m, st, o.Env); err != nil {
		return nil, err
	}
	if err := p.planContainers(c, m, st); err != nil {
		return nil, err
	}
	p.planSchedules(m)
	if err := p.planRouters(c, m, st, o); err != nil {
		return nil, err
	}
	p.summarize()
	return p, nil
}

// SkipContainers lists the containers of the manifest as skipped (the target
// does not run them), with a warning.
func (p *Plan) SkipContainers(m *manifest.Manifest, reason string) {
	if len(m.Containers) == 0 {
		return
	}
	for _, c := range m.Containers {
		p.add(&Change{Resource: ResContainer, Name: c.Name, Action: Skip, Detail: "not deployed: " + reason})
	}
	p.warn("%d containers not deployed: %s", len(m.Containers), reason)
	p.summarize()
}

// SkipQueuesAndKV lists the queues and KVNode collections of the manifest as
// skipped, with a warning.
func (p *Plan) SkipQueuesAndKV(m *manifest.Manifest, reason string) {
	if len(m.Queues)+len(m.KV) == 0 {
		return
	}
	for _, name := range m.Queues {
		p.add(&Change{Resource: ResQueue, Name: name, Action: Skip, Detail: "not created: " + reason})
	}
	for _, name := range m.KV {
		p.add(&Change{Resource: ResKV, Name: name, Action: Skip, Detail: "not created: " + reason})
	}
	p.warn("%d queues and %d kv collections not created: %s", len(m.Queues), len(m.KV), reason)
	p.summarize()
}

// Blocked returns why the plan can not be applied: secrets of hola.yaml
// without a value in the project, or containers that the plan of the account
// does not allow.
func (p *Plan) Blocked() error {
	if len(p.blocked) == 0 {
		return p.limitsError()
	}
	return platform.Errorf("missing_secrets", "store them with `hola secrets set <NAME>` (value from stdin or --from-env), then deploy again", "secrets without value on the platform: %s", strings.Join(p.blocked, "; "))
}

// Apply runs the changes in order. done is called after each applied change.
func (p *Plan) Apply(ctx context.Context, done func(*Change, error)) error {
	if err := p.Blocked(); err != nil {
		return err
	}
	// before the first change: a deploy that fails halfway has already
	// replaced part of the previous app
	if err := p.RecordApp(ctx); err != nil {
		p.warn("could not record the app in the project: %v", err)
	}
	for _, c := range p.Changes {
		if c.apply == nil || (c.Action != Create && c.Action != Update && c.Action != Delete) {
			continue
		}
		err := c.apply(ctx)
		if errors.Is(err, errKept) { // it has data now: it stays, with a warning
			c.Action, c.NoPrune, c.Detail = Orphan, true, "not deleted: it is not empty any more, or that can not be known"
			p.summarize()
			continue
		}
		if done != nil {
			done(c, err)
		}
		if err != nil {
			e := platform.AsError(err)
			return &platform.Error{Code: e.Code, Message: fmt.Sprintf("%s %s %s: %s", c.Action, c.Resource, c.Name, e.Message), Hint: e.Hint, Status: e.Status, Service: e.Service, Request: e.Request}
		}
	}
	return nil
}

// ---- databases ----

func indexFromManifest(ix manifest.Index) platform.Index {
	return platform.Index{Name: ix.Name, Type: ix.IndexType(), Field: ix.Field, Fields: ix.Fields, Sparse: ix.Sparse, Unique: ix.Unique}
}

func sameIndex(a, b platform.Index) bool {
	if a.Type != b.Type || a.Sparse != b.Sparse {
		return false
	}
	switch a.Type {
	case "map", "fts":
		return a.Field == b.Field
	case "btree":
		return a.Unique == b.Unique && strings.Join(a.Fields, "\x00") == strings.Join(b.Fields, "\x00")
	}
	return false
}

func describeIndex(ix platform.Index) string {
	switch ix.Type {
	case "btree":
		s := "btree on " + strings.Join(ix.Fields, ",")
		if ix.Unique {
			s += " unique"
		}
		if ix.Sparse {
			s += " sparse"
		}
		return s
	case "pk":
		return "pk"
	}
	s := ix.Type + " on " + ix.Field
	if ix.Sparse {
		s += " sparse"
	}
	return s
}

func (p *Plan) planDatabases(c *platform.Client, m *manifest.Manifest, st *State) {
	for _, name := range m.DatabaseNames() {
		name := name
		db := firstDatabase(st.Databases, name)
		if n := countDatabases(st.Databases, name); n > 1 {
			p.warn("database %q: %d databases with that name, using %s", name, n, db.ID)
		}
		exists := db.ID != ""
		if exists {
			p.add(&Change{Resource: ResDatabase, Name: name, Action: Noop, Detail: db.ID})
		} else {
			p.add(&Change{Resource: ResDatabase, Name: name, Action: Create, apply: func(ctx context.Context) error {
				out, err := c.CreateDatabase(ctx, name)
				if err != nil {
					return err
				}
				if out.ID == "" {
					return fmt.Errorf("the platform did not return the id of database %q", name)
				}
				p.ids.DBs[name] = out.ID
				return nil
			}})
		}
		dbID := func() string { return p.ids.DBs[name] }

		existing := map[string]bool{}
		for _, col := range st.Collections[db.ID] {
			existing[col.Name] = true
		}
		cols := m.Databases[name].Collections
		for _, colName := range manifest.SortedKeys(cols) {
			colName := colName
			full := name + "/" + colName
			if existing[colName] {
				p.add(&Change{Resource: ResCollection, Name: full, Action: Noop})
			} else {
				p.add(&Change{Resource: ResCollection, Name: full, Action: Create, apply: func(ctx context.Context) error {
					return c.CreateCollection(ctx, dbID(), colName)
				}})
			}
			current := map[string]platform.Index{}
			for _, ix := range st.Indexes[db.ID][colName] {
				current[ix.Name] = ix
			}
			wanted := map[string]bool{}
			for _, mix := range cols[colName].Indexes {
				want := indexFromManifest(mix)
				wanted[want.Name] = true
				ixName := full + "/" + want.Name
				cur, ok := current[want.Name]
				switch {
				case !ok:
					p.add(&Change{Resource: ResIndex, Name: ixName, Action: Create, Detail: describeIndex(want), apply: func(ctx context.Context) error {
						return c.CreateIndex(ctx, dbID(), colName, want)
					}})
				case sameIndex(cur, want):
					p.add(&Change{Resource: ResIndex, Name: ixName, Action: Noop, Detail: describeIndex(want)})
				default:
					p.add(&Change{Resource: ResIndex, Name: ixName, Action: Update, Detail: describeIndex(cur) + " -> " + describeIndex(want) + " (drop and create)", apply: func(ctx context.Context) error {
						if err := c.DropIndex(ctx, dbID(), colName, want.Name); err != nil {
							return err
						}
						return c.CreateIndex(ctx, dbID(), colName, want)
					}})
				}
			}
			for _, ix := range st.Indexes[db.ID][colName] {
				if wanted[ix.Name] {
					continue
				}
				ix := ix
				p.orphan(&Change{Resource: ResIndex, Name: full + "/" + ix.Name, Detail: describeIndex(ix), apply: func(ctx context.Context) error {
					return c.DropIndex(ctx, dbID(), colName, ix.Name)
				}})
			}
		}
		for _, col := range st.Collections[db.ID] {
			if _, ok := cols[col.Name]; ok {
				continue
			}
			colName := col.Name
			p.orphan(&Change{Resource: ResCollection, Name: name + "/" + colName, Detail: "drops the collection and its documents", apply: func(ctx context.Context) error {
				return c.DropCollection(ctx, dbID(), colName)
			}})
		}
	}
	seen := map[string]bool{}
	for _, db := range sortedDatabases(st.Databases, m) {
		if _, ok := m.Databases[db.Name]; ok && !seen[db.Name] {
			seen[db.Name] = true
			continue
		}
		id := db.ID
		p.orphan(&Change{Resource: ResDatabase, Name: db.Name, Detail: id + " (deletes the database and its data)", apply: func(ctx context.Context) error {
			return c.DeleteDatabase(ctx, id)
		}})
	}
}

// sortedDatabases orders by name then id, keeping the managed one (the
// first of its name in the platform list) first among duplicates.
func sortedDatabases(dbs []platform.Database, m *manifest.Manifest) []platform.Database {
	out := append([]platform.Database(nil), dbs...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		if _, managed := m.Databases[out[i].Name]; managed {
			return false // keep platform order: the first one is managed
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func countDatabases(dbs []platform.Database, name string) int {
	n := 0
	for _, d := range dbs {
		if d.Name == name {
			n++
		}
	}
	return n
}

// orphan adds a resource that is not in the manifest: deleted with --prune.
func (p *Plan) orphan(c *Change) {
	if p.Prune {
		c.Action = Delete
	} else {
		c.Action = Orphan
		c.apply = nil
	}
	p.add(c)
}

// ---- lambdas ----

func (p *Plan) values(env string) manifest.Values {
	return manifest.Values{Env: env, DBs: p.ids.DBs, Buckets: p.ids.Buckets, Config: p.config}
}

// locate adds the source file to a syntax error of a lambda with include.
func locate(l manifest.Lambda, code string, err error) error {
	if err == nil {
		return nil
	}
	e := platform.AsError(err)
	at := manifest.LocateError(l, code, e.Message)
	if at == "" {
		return err
	}
	out := *e
	out.Message += " (that is " + at + ")"
	return &out
}

func (p *Plan) planLambdas(c *platform.Client, m *manifest.Manifest, st *State, env string) error {
	byName := map[string][]platform.Lambda{}
	for _, l := range st.Lambdas {
		byName[l.Name] = append(byName[l.Name], l)
	}
	managed := map[string]bool{}
	for _, ml := range m.Lambdas {
		ml := ml
		managed[ml.Name] = true
		src, err := m.Source(ml)
		if err != nil {
			return platform.Errorf("invalid_manifest", "", "lambda %s: %v", ml.Name, err)
		}
		code, pending, err := manifest.Render(src, p.values(env))
		if err != nil {
			return platform.Errorf("invalid_template", "placeholders: ${db.<name>}, ${bucket.<name>}, ${env}; write $${...} for a literal", "lambda %s (%s): %v", ml.Name, ml.File, err)
		}
		method := strings.ToUpper(ml.Method)
		render := func() (string, error) {
			out, _, err := manifest.Render(src, p.values(env))
			return out, err
		}
		existing := byName[ml.Name]
		if len(existing) == 0 {
			p.add(&Change{Resource: ResLambda, Name: ml.Name, Action: Create, Detail: method + " " + ml.Path, apply: func(ctx context.Context) error {
				code, err := render()
				if err != nil {
					return err
				}
				lang := ml.Lang()
				_, err = c.CreateLambda(ctx, platform.LambdaInput{Name: &ml.Name, Method: &method, Path: &ml.Path, Code: &code, Language: &lang})
				return locate(ml, code, err)
			}})
		} else {
			cur := existing[0]
			var diffs []string
			if !strings.EqualFold(cur.Method, method) {
				diffs = append(diffs, "method "+cur.Method+" -> "+method)
			}
			if cur.Path != ml.Path {
				diffs = append(diffs, "path "+cur.Path+" -> "+ml.Path)
			}
			curLang := cur.Language
			if curLang == "" {
				curLang = manifest.DefaultLanguage
			}
			if curLang != ml.Lang() {
				diffs = append(diffs, "language "+curLang+" -> "+ml.Lang())
			}
			if cur.Code != code {
				d := "code"
				if len(pending) > 0 {
					d = "code (ids of " + strings.Join(pending, ", ") + " pending)"
				}
				diffs = append(diffs, d)
			}
			if len(diffs) == 0 {
				p.add(&Change{Resource: ResLambda, Name: ml.Name, Action: Noop, Detail: method + " " + ml.Path})
			} else {
				id := cur.ID
				p.add(&Change{Resource: ResLambda, Name: ml.Name, Action: Update, Detail: strings.Join(diffs, ", "), apply: func(ctx context.Context) error {
					code, err := render()
					if err != nil {
						return err
					}
					in := platform.LambdaInput{}
					if !strings.EqualFold(cur.Method, method) {
						in.Method = &method
					}
					if cur.Path != ml.Path {
						in.Path = &ml.Path
					}
					if curLang != ml.Lang() {
						lang := ml.Lang()
						in.Language = &lang
					}
					if cur.Code != code || in.Language != nil {
						in.Code = &code
					}
					if in == (platform.LambdaInput{}) {
						return nil
					}
					_, err = c.ModifyLambda(ctx, id, in)
					return locate(ml, code, err)
				}})
			}
			if len(existing) > 1 {
				p.warn("lambda %q: %d lambdas with that name, the extra ones are orphans", ml.Name, len(existing))
			}
			for _, dup := range existing[1:] {
				id := dup.ID
				p.orphan(&Change{Resource: ResLambda, Name: ml.Name, Detail: "duplicate " + id + " (" + dup.Method + " " + dup.Path + ")", apply: func(ctx context.Context) error {
					return c.DeleteLambda(ctx, id)
				}})
			}
		}
	}
	orphans := append([]platform.Lambda(nil), st.Lambdas...)
	sort.SliceStable(orphans, func(i, j int) bool {
		if orphans[i].Name != orphans[j].Name {
			return orphans[i].Name < orphans[j].Name
		}
		return orphans[i].ID < orphans[j].ID
	})
	for _, l := range orphans {
		if managed[l.Name] {
			continue
		}
		id := l.ID
		p.orphan(&Change{Resource: ResLambda, Name: l.Name, Detail: id + " (" + l.Method + " " + l.Path + ")", apply: func(ctx context.Context) error {
			return c.DeleteLambda(ctx, id)
		}})
	}
	return nil
}
