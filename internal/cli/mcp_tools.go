package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/holacloud/hola"
	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/plan"
	"github.com/holacloud/hola/internal/platform"
)

// Tool inputs. The json/jsonschema tags are the input schema the model reads.

type validateIn struct {
	Dir string `json:"dir,omitempty" jsonschema:"directory of hola.yaml, relative to the server working directory (default: the working directory)"`
}

type planIn struct {
	Dir         string `json:"dir,omitempty" jsonschema:"directory of hola.yaml, relative to the server working directory (default: the working directory)"`
	Env         string `json:"env,omitempty" jsonschema:"environment of hola.yaml (default: HOLA_ENV or the only one)"`
	Prune       bool   `json:"prune,omitempty" jsonschema:"plan the deletion of the orphans (resources not in hola.yaml) and of their routes"`
	SkipRouters bool   `json:"skip_routers,omitempty" jsonschema:"do not read or change the routers of the project"`
}

type deployIn struct {
	Dir         string `json:"dir,omitempty" jsonschema:"directory of hola.yaml, relative to the server working directory (default: the working directory)"`
	Env         string `json:"env,omitempty" jsonschema:"environment of hola.yaml (default: HOLA_ENV or the only one)"`
	Prune       bool   `json:"prune,omitempty" jsonschema:"also delete the orphans (resources not in hola.yaml) and stop serving their routes; only when the user asked for it"`
	SkipRouters bool   `json:"skip_routers,omitempty" jsonschema:"do not read or change the routers of the project"`
	ReplaceApp  string `json:"replace_app,omitempty" jsonschema:"only when the plan has app.mismatch and the user explicitly wants to replace that app: its name (app.deployed)"`
	Confirm     bool   `json:"confirm" jsonschema:"must be true: the plan was reviewed and the user wants it applied"`
}

type logsIn struct {
	Dir       string `json:"dir,omitempty" jsonschema:"directory of hola.yaml, relative to the server working directory (default: the working directory)"`
	Env       string `json:"env,omitempty" jsonschema:"environment of hola.yaml (default: HOLA_ENV or the only one)"`
	Source    string `json:"source,omitempty" jsonschema:"only events of a source: lambda, run, glue..."`
	Grep      string `json:"grep,omitempty" jsonschema:"only events matching this regular expression"`
	RequestID string `json:"request_id,omitempty" jsonschema:"only events of a request id"`
	Limit     int    `json:"limit,omitempty" jsonschema:"last N events (default 100, max 1000)"`
	Since     string `json:"since,omitempty" jsonschema:"only events newer than this duration, e.g. 10m or 2h"`
}

type envIn struct {
	Dir string `json:"dir,omitempty" jsonschema:"directory of hola.yaml, relative to the server working directory (default: the working directory)"`
	Env string `json:"env,omitempty" jsonschema:"environment of hola.yaml (default: HOLA_ENV or the only one)"`
}

type findIn struct {
	Dir        string         `json:"dir,omitempty" jsonschema:"directory of hola.yaml, relative to the server working directory (default: the working directory)"`
	Env        string         `json:"env,omitempty" jsonschema:"environment of hola.yaml (default: HOLA_ENV or the only one)"`
	Database   string         `json:"database" jsonschema:"database name (as in hola.yaml) or id"`
	Collection string         `json:"collection" jsonschema:"collection name"`
	Filter     map[string]any `json:"filter,omitempty" jsonschema:"document filter such as {\"status\":\"done\"} or {\"n\":{\"$gt\":3}}, or an inceptiondb find body with filter/index/value/skip such as {\"index\":\"by-id\",\"value\":\"x\"}"`
	Limit      int            `json:"limit,omitempty" jsonschema:"maximum documents (default 1, max 200)"`
}

type pullIn struct {
	Dir         string `json:"dir" jsonschema:"directory to export into, relative to the server working directory (\".\" for the working directory itself)"`
	Env         string `json:"env,omitempty" jsonschema:"environment of hola.yaml, or the name of the environment to create (default prod)"`
	Force       bool   `json:"force,omitempty" jsonschema:"overwrite local files and manifest entries that differ from the project"`
	SkipRouters bool   `json:"skip_routers,omitempty" jsonschema:"do not read the routers (no static site config)"`
}

func ptr[T any](v T) *T { return &v }

func readOnly(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, IdempotentHint: true}
}

func (h *mcpServer) addTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "hola_validate",
		Annotations: readOnly("Validate hola.yaml"),
		Description: "Check hola.yaml without calling the platform: syntax, unknown keys, files (lambda code and its include files, with file and line of syntax errors), static headers, ${db.x} templates in lambda code and containers[].env. " +
			"Run it after every edit of the manifest or the lambda code, before hola_plan. Returns {valid, errors, warnings}.",
	}, h.validate)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "hola_plan",
		Annotations: readOnly("Plan a deploy"),
		Description: "Show what hola_deploy would change, changing nothing; run it before every deploy and tell the user. changes[]: " +
			"orphan = not in hola.yaml (only prune deletes it), missing = secret without value (the user runs `hola secrets set NAME`). " +
			"routes.removed = paths that stop answering; routes.kept = served only for orphans. " +
			"limits.exceeded not empty: deploy fails with plan_limit. " +
			"app.mismatch: the project has ANOTHER app (app.deployed): stop and ask the user.",
	}, h.plan)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "hola_deploy",
		Annotations: &mcp.ToolAnnotations{Title: "Deploy hola.yaml", DestructiveHint: ptr(true), IdempotentHint: true},
		Description: "Apply hola.yaml to an environment: databases, indexes, buckets, queues, kv, static files, lambdas, containers (docker build/push, waits until running), routers. Idempotent. " +
			"Requires confirm: true, only after reviewing hola_plan. prune: true also deletes every orphan (not the data of buckets, queues, kv) and its routes: only when the user asked to delete. " +
			"Returns {ok, applied, plan, hosts}; afterwards hola_plan should show no changes and hola_logs shows the lambda logs.",
	}, h.deploy)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "hola_logs",
		Annotations: readOnly("Project logs"),
		Description: "Recent log events of the project (lambda console output, runs, Glue requests), oldest first; no streaming. " +
			"Use after a deploy or to debug a failing request. Filters: source (lambda, run, glue), grep (regex), request_id, since (e.g. 10m). " +
			"limit: last N events (default 100, max 1000); long messages are cut.",
	}, h.logs)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "hola_whoami",
		Annotations: readOnly("API key identity"),
		Description: "Project and kind of the configured API key, where it comes from (key_source) and whether it is the project of the environment (matches_env). " +
			"Use when a tool fails with missing_credentials, unauthenticated or project_mismatch. Never returns the key.",
	}, h.whoami)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "hola_open",
		Annotations: readOnly("Project URL"),
		Description: "URL of the deployed project (first verified host) and all its hosts. Does not open a browser.",
	}, h.open)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "hola_resources",
		Annotations: readOnly("Project resources"),
		Description: "What exists now in the project of an environment: lambdas (name, method, path), databases with collections and indexes, buckets, queues, kv (KVNode collections), project config keys and secret names (config_keys, secrets: never values), containers (run services: status, image tag, env keys and legacy per-container secret names, never values), routers and hosts. " +
			"Read-only; use it to inspect a project, find orphans or before hola_db_find.",
	}, h.resources)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "hola_db_find",
		Annotations: readOnly("Query a collection"),
		Description: "Read-only query of an inceptiondb collection of the project: returns {documents, count, more}. " +
			"database is the name in hola.yaml (or the id); filter is a document filter ({\"status\":\"done\"}) or a find body with filter/index/value/skip. limit default 1, as in the HTTP API, max 200; when more is true there are more documents: ask again with a limit.",
	}, h.dbFind)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "hola_pull",
		Annotations: &mcp.ToolAnnotations{Title: "Export the project", DestructiveHint: ptr(false)},
		Description: "Export the project into dir (inside the working directory): hola.yaml (merged with an existing one), lambda code with ${db.x} placeholders (include files apart), the static site and its headers, buckets, queues, kv, containers and secret names. " +
			"Local files that differ are kept and reported as conflicts unless force: true. Use it to start managing an existing project as code; then hola_plan should show no changes.",
	}, h.pull)
}

func (h *mcpServer) validate(ctx context.Context, _ *mcp.CallToolRequest, in validateIn) (*mcp.CallToolResult, any, error) {
	path, err := h.manifestIn(in.Dir)
	if err != nil {
		return errorResult(err), nil, nil
	}
	return cliResult(ctx, "validate", "-m", path), nil, nil
}

func (h *mcpServer) plan(ctx context.Context, _ *mcp.CallToolRequest, in planIn) (*mcp.CallToolResult, any, error) {
	path, err := h.manifestIn(in.Dir)
	if err != nil {
		return errorResult(err), nil, nil
	}
	args := opt([]string{"plan", "-m", path}, "--env", in.Env)
	args = opt(args, "--prune", in.Prune)
	args = opt(args, "--skip-routers", in.SkipRouters)
	return cliResult(ctx, args...), nil, nil
}

func (h *mcpServer) deploy(ctx context.Context, _ *mcp.CallToolRequest, in deployIn) (*mcp.CallToolResult, any, error) {
	if !in.Confirm {
		return errorResult(platform.Errorf("confirmation_required", "run hola_plan, review the changes with the user, then call hola_deploy with confirm: true", "hola_deploy changes the project: confirm must be true")), nil, nil
	}
	path, err := h.manifestIn(in.Dir)
	if err != nil {
		return errorResult(err), nil, nil
	}
	h.write.Lock()
	defer h.write.Unlock()
	args := opt([]string{"deploy", "-m", path, "--yes"}, "--env", in.Env)
	args = opt(args, "--prune", in.Prune)
	args = opt(args, "--skip-routers", in.SkipRouters)
	args = opt(args, "--replace-app", in.ReplaceApp)
	return cliResult(ctx, args...), nil, nil
}

func (h *mcpServer) logs(ctx context.Context, _ *mcp.CallToolRequest, in logsIn) (*mcp.CallToolResult, any, error) {
	path, err := h.manifestIn(in.Dir)
	if err != nil {
		return errorResult(err), nil, nil
	}
	limit := in.Limit
	if limit <= 0 {
		limit = logsDefault
	}
	limit = min(limit, logsMax)
	args := opt([]string{"logs", "-m", path, "--tail", strconv.Itoa(limit)}, "--env", in.Env)
	args = opt(args, "--source", in.Source)
	args = opt(args, "--grep", in.Grep)
	args = opt(args, "--request-id", in.RequestID)
	args = opt(args, "--since", in.Since)
	ctx, cancel := context.WithTimeout(ctx, logsTimeout)
	defer cancel()
	out, code := runCLI(ctx, args...)
	if code != ExitOK {
		return jsonResult(out, true), nil, nil
	}
	res, err := boundLogs(out)
	if err != nil {
		return errorResult(err), nil, nil
	}
	return jsonResult(res, false), nil, nil
}

func (h *mcpServer) whoami(ctx context.Context, _ *mcp.CallToolRequest, in envIn) (*mcp.CallToolResult, any, error) {
	path, err := h.manifestIn(in.Dir)
	if err != nil {
		return errorResult(err), nil, nil
	}
	out, code := runCLI(ctx, opt([]string{"whoami", "-m", path}, "--env", in.Env)...)
	// the id of an API key identity is "apikey:<API key>": half of the
	// credentials, so it is not returned
	var v map[string]any
	if json.Unmarshal(out, &v) == nil {
		if _, ok := v["id"]; ok && v["kind"] != nil {
			delete(v, "id")
			return jsonResult(v, code != ExitOK), nil, nil
		}
	}
	return jsonResult(out, code != ExitOK), nil, nil
}

func (h *mcpServer) open(ctx context.Context, _ *mcp.CallToolRequest, in envIn) (*mcp.CallToolResult, any, error) {
	path, err := h.manifestIn(in.Dir)
	if err != nil {
		return errorResult(err), nil, nil
	}
	return cliResult(ctx, opt([]string{"open", "-m", path}, "--env", in.Env)...), nil, nil
}

func (h *mcpServer) pull(ctx context.Context, _ *mcp.CallToolRequest, in pullIn) (*mcp.CallToolResult, any, error) {
	if in.Dir == "" {
		return errorResult(platform.Errorf("usage", `pass dir, e.g. "." or "exported"`, "dir is required")), nil, nil
	}
	dir, err := h.resolveDir(in.Dir)
	if err != nil {
		return errorResult(err), nil, nil
	}
	// the paths of an existing manifest are where pull writes
	if _, err := h.manifestIn(in.Dir); err != nil {
		return errorResult(err), nil, nil
	}
	h.write.Lock()
	defer h.write.Unlock()
	args := opt([]string{"pull", "--dir", dir}, "--env", in.Env)
	args = opt(args, "--force", in.Force)
	args = opt(args, "--skip-routers", in.SkipRouters)
	return cliResult(ctx, args...), nil, nil
}

// target resolves the environment of dir and checks the API key, like the
// commands that call the platform.
func (h *mcpServer) target(ctx context.Context, dir, env string) (*deploy.Target, error) {
	path, err := h.manifestIn(dir)
	if err != nil {
		return nil, err
	}
	a := &App{Stdin: nil, Stdout: discard{}, Stderr: discard{}, json: true}
	return a.target(ctx, &common{manifest: path, env: env})
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func (h *mcpServer) resources(ctx context.Context, _ *mcp.CallToolRequest, in envIn) (*mcp.CallToolResult, any, error) {
	t, err := h.target(ctx, in.Dir, in.Env)
	if err != nil {
		return errorResult(err), nil, nil
	}
	st, err := plan.ReadState(ctx, t.Client, &manifest.Manifest{}, plan.ReadOptions{ProjectID: t.ProjectID, Everything: true, NoCode: true})
	if err != nil {
		return errorResult(err), nil, nil
	}
	return jsonResult(describeResources(t, st), false), nil, nil
}

type lambdaView struct {
	Name     string `json:"name"`
	Method   string `json:"method"`
	Path     string `json:"path"`
	Language string `json:"language,omitempty"`
	ID       string `json:"id"`
}

type collectionView struct {
	Name    string           `json:"name"`
	Indexes []platform.Index `json:"indexes"`
}

type databaseView struct {
	Name        string           `json:"name"`
	ID          string           `json:"id"`
	Collections []collectionView `json:"collections"`
}

// containerView is a run service without env values (they may hold
// credentials put there by hand) and with secret names only (Secrets are
// the legacy per-container secrets stored in run).
type containerView struct {
	Name       string   `json:"name"`
	Repository string   `json:"repository"`
	Status     string   `json:"status"`
	Reference  string   `json:"reference,omitempty"`
	Suspended  bool     `json:"suspended,omitempty"`
	Port       int      `json:"port"`
	CPUs       float64  `json:"cpus"`
	Memory     string   `json:"memory"`
	EnvKeys    []string `json:"env_keys"`
	Secrets    []string `json:"secrets"`
	Error      string   `json:"last_error,omitempty"`
}

type routerView struct {
	Type   string         `json:"type"`
	Paths  []string       `json:"paths"`
	Hosts  []plan.Host    `json:"hosts"`
	Config map[string]any `json:"config,omitempty"`
}

// describeResources is the view of hola_resources. Routers that hola does
// not manage (proxy...) are listed without config or headers, which may
// hold secrets of other services.
func describeResources(t *deploy.Target, st *plan.State) map[string]any {
	lambdas := []lambdaView{}
	for _, l := range st.Lambdas {
		lambdas = append(lambdas, lambdaView{Name: l.Name, Method: l.Method, Path: l.Path, Language: l.Language, ID: l.ID})
	}
	dbs := []databaseView{}
	for _, db := range st.Databases {
		v := databaseView{Name: db.Name, ID: db.ID, Collections: []collectionView{}}
		for _, col := range st.Collections[db.ID] {
			ixs := st.Indexes[db.ID][col.Name]
			if ixs == nil {
				ixs = []platform.Index{}
			}
			v.Collections = append(v.Collections, collectionView{Name: col.Name, Indexes: ixs})
		}
		dbs = append(dbs, v)
	}
	buckets := st.Buckets
	if buckets == nil {
		buckets = []platform.Bucket{}
	}
	out := map[string]any{
		"env":        t.Env,
		"project_id": t.ProjectID,
		"domain":     t.Endpoint.Domain,
		"lambdas":    lambdas,
		"databases":  dbs,
		"buckets":    buckets,
	}
	if st.QueuesErr != nil {
		out["queues_error"] = platform.AsError(st.QueuesErr)
	} else {
		out["queues"] = st.QueueNames()
	}
	if st.KVErr != nil {
		out["kv_error"] = platform.AsError(st.KVErr)
	} else {
		out["kv"] = st.KVNames()
	}
	// project config and secrets (Glue): names only, never values
	if st.ConfigErr != nil {
		out["config_error"] = platform.AsError(st.ConfigErr)
	} else if st.ProjectConfig != nil {
		out["config_keys"] = manifest.SortedKeys(st.ProjectConfig.Config)
		out["secrets"] = manifest.SortedKeys(st.ProjectConfig.Secrets)
	}
	if st.RunErr != nil {
		out["containers_error"] = platform.AsError(st.RunErr)
	} else {
		containers := []containerView{}
		for _, svc := range st.RunServices {
			v := containerView{Name: svc.Name(), Repository: svc.Repository, Status: "no deployment", Suspended: svc.Suspended,
				Port: svc.DesiredConfig.InternalPort, CPUs: svc.DesiredConfig.CPUs, Memory: manifest.FormatMemory(svc.DesiredConfig.MemoryBytes),
				EnvKeys: manifest.SortedKeys(svc.DesiredConfig.Env), Secrets: svc.SecretEnv}
			if d := svc.Current(); d != nil {
				v.Status, v.Reference = d.Status, d.Reference
			} else if d := svc.LastFailed(); d != nil {
				v.Status, v.Reference, v.Error = d.Status, d.Reference, d.Error
			}
			if svc.Suspended {
				v.Status = "stopped"
			}
			if v.Secrets == nil {
				v.Secrets = []string{}
			}
			containers = append(containers, v)
		}
		out["containers"] = containers
	}
	if st.ProjectErr != nil {
		out["routers_error"] = platform.AsError(st.ProjectErr)
		return out
	}
	if st.Project == nil {
		return out
	}
	routers := []routerView{}
	for _, raw := range st.Project.Routers {
		var r plan.Router
		if json.Unmarshal(raw, &r) != nil {
			continue
		}
		v := routerView{Type: plan.NormalizeType(r.Type), Paths: r.Paths, Hosts: r.Hosts}
		if v.Paths == nil {
			v.Paths = []string{}
		}
		if v.Hosts == nil {
			v.Hosts = []plan.Host{}
		}
		if plan.Managed(r.Type) || v.Type == "container" {
			v.Config = r.Config
		}
		routers = append(routers, v)
	}
	out["routers"] = routers
	hosts := plan.VerifiedHosts(st.Project.Routers)
	out["hosts"] = hosts
	if len(hosts) > 0 {
		out["url"] = t.Endpoint.URL(hosts[0]) + "/"
	}
	return out
}

// findBodyKeys are the keys that make a filter argument a full find body.
var findBodyKeys = []string{"filter", "index", "mode", "skip"}

func (h *mcpServer) dbFind(ctx context.Context, _ *mcp.CallToolRequest, in findIn) (*mcp.CallToolResult, any, error) {
	if in.Database == "" || in.Collection == "" {
		return errorResult(platform.Errorf("usage", "hola_resources lists the databases and collections", "database and collection are required")), nil, nil
	}
	limit := in.Limit
	if limit <= 0 {
		limit = findDefault
	}
	limit = min(limit, findMax)
	t, err := h.target(ctx, in.Dir, in.Env)
	if err != nil {
		return errorResult(err), nil, nil
	}
	dbs, err := t.Client.ListDatabases(ctx)
	if err != nil {
		return errorResult(err), nil, nil
	}
	var db *platform.Database
	for i := range dbs {
		if dbs[i].Name == in.Database {
			db = &dbs[i]
			break
		}
	}
	for i := range dbs {
		if db == nil && dbs[i].ID == in.Database {
			db = &dbs[i]
		}
	}
	if db == nil {
		return errorResult(platform.Errorf("database_not_found", "hola_resources lists the databases; hola_deploy creates the ones of hola.yaml", "no database %q in %s", in.Database, t.ProjectID)), nil, nil
	}
	body := map[string]any{}
	full := false
	for _, k := range findBodyKeys {
		if _, ok := in.Filter[k]; ok {
			full = true
		}
	}
	if full {
		for k, v := range in.Filter {
			body[k] = v
		}
	} else if len(in.Filter) > 0 {
		body["filter"] = in.Filter
	}
	body["limit"] = limit + 1 // one more tells whether there are more
	docs, truncated, err := t.Client.Find(ctx, db.ID, in.Collection, body, limit+1, findMaxBytes)
	if e := platform.AsError(err); e != nil {
		if strings.Contains(e.Message, "collection not found") { // inceptiondb answers 500
			e.Code, e.Hint = "collection_not_found", "hola_resources lists the collections of each database"
		}
		return errorResult(e), nil, nil
	}
	more := truncated || len(docs) > limit
	if len(docs) > limit {
		docs = docs[:limit]
	}
	return jsonResult(map[string]any{
		"database":    db.Name,
		"database_id": db.ID,
		"collection":  in.Collection,
		"documents":   docs,
		"count":       len(docs),
		"more":        more,
	}, false), nil, nil
}

// ---- resources ----

func (h *mcpServer) addResources(s *mcp.Server) {
	s.AddResource(&mcp.Resource{
		URI:         "hola://manifest",
		Name:        "hola.yaml",
		Description: "The hola.yaml of the working directory (the project as code).",
		MIMEType:    "application/yaml",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		path := filepath.Join(h.root, manifest.DefaultFile)
		if err := h.inside(path, manifest.DefaultFile); err != nil {
			return nil, err
		}
		data, err := readBounded(path, manifestMaxSize)
		if errors.Is(err, os.ErrNotExist) {
			return nil, mcp.ResourceNotFoundError(req.Params.URI)
		}
		if err != nil {
			return nil, err
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "application/yaml", Text: string(data)}}}, nil
	})
	s.AddResource(&mcp.Resource{
		URI:         "hola://docs",
		Name:        "hola guide for agents",
		Description: "How to use hola: safe workflow, manifest essentials, lambdas, common errors and fixes (AGENTS.md).",
		MIMEType:    "text/markdown",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: hola.AgentsGuide}}}, nil
	})
}

func readBounded(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > max {
		return nil, platform.Errorf("too_large", "", "%s is larger than %d bytes", path, max)
	}
	data := make([]byte, st.Size())
	_, err = io.ReadFull(f, data)
	return data, err
}
