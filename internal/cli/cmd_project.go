package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/holacloud/hola/internal/credentials"
	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/devcloud"
	"github.com/holacloud/hola/internal/jscheck"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/plan"
	"github.com/holacloud/hola/internal/platform"
	"github.com/holacloud/hola/internal/pull"
)

const initTemplate = `# hola.yaml: the %[1]s project as code (https://hola.cloud)
# Reference: hola validate, hola plan, hola deploy (README of the hola CLI).
project: %[1]s

environments:
  %[2]s:
    project_id: %[3]s%[4]s

# static: { dir: public/, path: /, spa: false, bucket: site }

# lambdas:
#   - { name: hello, method: GET, path: /api/hello, file: api/hello.js }   # include: [lib/util.js]

# databases:
#   main:
#     collections:
#       items: { indexes: [ { name: by-id, field: id, type: map } ] }

# buckets: [uploads]
# queues: [jobs]
# kv: [sessions]
# config: { GREETING: hola }            # not secret: container env and ${config.GREETING}
# secrets: [API_TOKEN]                  # names only: hola secrets set API_TOKEN
# containers:
#   - { name: api, build: svc/, path: /svc, port: 8080 }
`

func (a *App) cmdInit(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("init", &c)
	project := fs.String("project", "", "logical name of the project (default: directory name)")
	projectID := fs.String("project-id", "", "project id of the environment (default: the project of the API key, if any)")
	domain := fs.String("domain", "", "platform domain of the environment (default hola.cloud)")
	force := fs.Bool("force", false, "overwrite an existing manifest")
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	path := c.manifest
	if _, err := os.Stat(path); err == nil && !*force {
		return platform.Errorf("file_exists", "use --force to overwrite it", "%s already exists", path)
	}
	env := c.env
	if env == "" {
		env = "prod"
	}
	if *project == "" {
		abs, _ := filepath.Abs(filepath.Dir(path))
		*project = strings.ToLower(filepath.Base(abs))
	}
	note := ""
	if *projectID == "" {
		sel := deploy.Select(filepath.Dir(path), *domain, nil)
		ep := sel.Endpoint
		if creds, _, err := credentials.Resolve(ep.Domain, sel.ProjectID); err == nil {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if me, err := deploy.NewClient(ep, creds).Me(ctx); err == nil && me.ProjectID != "" {
				*projectID = me.ProjectID
				note = "   # project of the API key"
				if sel.Folder != "" {
					note = "   # project of the folder (hola login)"
					if *domain == "" && os.Getenv("HOLA_DOMAIN") == "" && ep.Domain != platform.DefaultDomain {
						*domain = ep.Domain
					}
				}
			}
		}
	}
	if *projectID == "" && *domain == "" {
		// keys of another platform only: the environment would be for the
		// wrong one
		ep := platform.ResolveEndpoint("")
		if _, _, err := credentials.Resolve(ep.Domain, ""); err != nil {
			if others := credentials.Domains(); len(others) > 0 {
				a.warnf("this environment is for %s, but the stored keys are for %s: use `hola init --domain %s` for that platform", ep.Domain, strings.Join(others, ", "), others[0])
			}
		}
	}
	if *projectID == "" {
		*projectID = `""`
		note = "   # empty: the project of your API key (hola login) or $HOLA_PROJECT_ID"
	}
	if *domain != "" {
		note += "\n    domain: " + *domain
	}
	content := fmt.Sprintf(initTemplate, *project, env, *projectID, note)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	if a.json {
		a.emitJSON(map[string]any{"path": path, "project": *project, "env": env, "project_id": strings.Trim(*projectID, `"`)})
		return nil
	}
	a.printf("wrote %s (environment %s)\n", path, env)
	return nil
}

func (a *App) cmdValidate(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("validate", &c)
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	m, err := manifest.Load(c.manifest)
	if errors.Is(err, os.ErrNotExist) {
		return platform.Errorf("manifest_not_found", "run `hola init` or pass -m <file>", "%s not found", c.manifest)
	}
	var errs []string
	warnings := []string{}
	if err != nil {
		errs = []string{err.Error()}
	} else {
		if errs = m.Validate(); len(errs) == 0 {
			errs = jscheck.Lambdas(m)
		}
		warnings = append(warnings, m.Warnings...)
	}
	if errs == nil {
		errs = []string{}
	}
	if a.json {
		a.emitJSON(map[string]any{"valid": len(errs) == 0, "errors": errs, "warnings": warnings})
	} else {
		for _, w := range warnings {
			a.warnf("%s", w)
		}
		for _, e := range errs {
			fmt.Fprintf(a.Stderr, "error: %s\n", e)
		}
		if len(errs) == 0 {
			switch len(warnings) {
			case 0:
				a.printf("%s is valid\n", c.manifest)
			case 1:
				a.printf("%s is valid, with 1 warning\n", c.manifest)
			default:
				a.printf("%s is valid, with %d warnings\n", c.manifest, len(warnings))
			}
		}
	}
	if len(errs) > 0 {
		return exitError{ExitUsage}
	}
	return nil
}

// target loads the manifest, resolves the environment and checks the key.
func (a *App) target(ctx context.Context, c *common) (*deploy.Target, error) {
	m, err := a.loadManifestFor(c.manifest, c.env)
	if err != nil {
		return nil, err
	}
	t, err := deploy.Resolve(m, c.env)
	if err != nil {
		return nil, err
	}
	if t.Selection.Warning != "" {
		a.warnf("%s", t.Selection.Warning)
	}
	if err := t.CheckIdentity(ctx); err != nil {
		return nil, err
	}
	return t, nil
}

type planFlags struct {
	prune       *bool
	skipRouters *bool
	verbose     *bool
}

func addPlanFlags(fs interface {
	Bool(string, bool, string) *bool
}) planFlags {
	return planFlags{
		prune:       fs.Bool("prune", false, "delete resources of the project that are not in the manifest, and stop serving their routes (buckets, queues and kv with data are kept)"),
		skipRouters: fs.Bool("skip-routers", false, "do not read or change the routers of the project"),
		verbose:     fs.Bool("verbose", false, "list unchanged resources too"),
	}
}

func (a *App) cmdPlan(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("plan", &c)
	pf := addPlanFlags(fs)
	exitOnChanges := fs.Bool("exit-code", false, fmt.Sprintf("exit with %d when there are changes", ExitPlanChanges))
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	t, err := a.target(ctx, &c)
	if err != nil {
		return err
	}
	p, err := t.Plan(ctx, deploy.PlanOptions{Prune: *pf.prune, SkipRouters: *pf.skipRouters})
	if err != nil {
		return err
	}
	if a.json {
		withManifestWarnings(p, t)
		a.emitJSON(p)
	} else {
		a.printPlan(p, *pf.verbose)
	}
	if *exitOnChanges && p.HasChanges() {
		return exitError{ExitPlanChanges}
	}
	return nil
}

// withManifestWarnings adds the warnings of the manifest (schedules, unknown
// keys) to the JSON output; in text mode loadManifest prints them.
func withManifestWarnings(p *plan.Plan, t *deploy.Target) {
	p.Warnings = append(append([]string{}, t.Manifest.Warnings...), p.Warnings...)
	if w := t.Selection.Warning; w != "" {
		p.Warnings = append([]string{w}, p.Warnings...)
	}
}

const maxOrphansListed = 10

// printRoutes lists the routes that are served only for orphans, and the
// ones that stop being served.
func (a *App) printRoutes(p *plan.Plan) {
	if p.Routes == nil {
		return
	}
	if len(p.Routes.Kept) > 0 {
		a.printf("  routes kept for resources that are not in the manifest (--prune stops serving them):\n")
		for _, r := range p.Routes.Kept {
			a.printf("      %s\n", r)
		}
	}
	if len(p.Routes.Removed) > 0 {
		a.printf("  routes that STOP being served:\n")
		for _, r := range p.Routes.Removed {
			a.printf("      %s\n", r)
		}
	}
}

var symbols = map[string]string{plan.Create: "+", plan.Update: "~", plan.Delete: "-", plan.Noop: "=", plan.Orphan: "?", plan.Skip: "!", plan.Missing: "*"}

func (a *App) printChange(ch *plan.Change) {
	line := fmt.Sprintf("  %s %-10s %s", symbols[ch.Action], ch.Resource, ch.Name)
	if ch.Detail != "" {
		line += "  (" + ch.Detail + ")"
	}
	if ch.Action == plan.Orphan && !ch.NoPrune {
		line += "  not in the manifest: --prune deletes it"
	}
	a.printf("%s\n", line)
}

func (a *App) printPlan(p *plan.Plan, verbose bool) {
	a.printf("Plan for %s: %s on %s\n", p.Env, p.ProjectID, p.Endpoint.Domain)
	switch deploy.ProjectSource(p.ProjectSource) {
	case deploy.FromFolder:
		a.printf("  (the project of the folder %s, by hola login)\n", printable(p.ProjectFolder))
	case deploy.FromDefault:
		a.printf("  (the project of the last hola login: hola.yaml and this folder have none)\n")
	}
	if p.App != nil && p.App.Mismatch {
		a.printf("\n  !! %s\n\n", p.App.Message())
	}
	// many orphans (a project managed by hand) are summarised
	collapse := !verbose && p.Summary[plan.Orphan] > maxOrphansListed
	hidden := 0
	orphans := map[string]int{}
	for _, ch := range p.Changes {
		if ch.Action == plan.Noop && !verbose {
			hidden++
			continue
		}
		if ch.Action == plan.Orphan && collapse {
			orphans[ch.Resource]++
			continue
		}
		a.printChange(ch)
	}
	if collapse {
		var parts []string
		for _, r := range sortedKeys(orphans) {
			parts = append(parts, fmt.Sprintf("%d %s", orphans[r], r))
		}
		a.printf("  ? %d orphans not in the manifest (%s): --verbose lists them, --prune deletes them\n", p.Summary[plan.Orphan], strings.Join(parts, ", "))
	}
	a.printRoutes(p)
	if hidden > 0 {
		a.printf("  = %d unchanged (--verbose lists them)\n", hidden)
	}
	s := p.Summary
	a.printf("%d to create, %d to update, %d to delete, %d unchanged, %d orphans\n", s[plan.Create], s[plan.Update], s[plan.Delete], s[plan.Noop], s[plan.Orphan])
	if s[plan.Missing] > 0 {
		a.printf("%d secrets without value: hola secrets set <NAME> (deploy refuses until they are set)\n", s[plan.Missing])
	}
	if p.Limits != nil && len(p.Limits.Exceeded) > 0 {
		a.printf("over the plan %s (deploy refuses until it fits):\n", p.Limits.Plan)
		for _, e := range p.Limits.Exceeded {
			a.printf("  %s\n", e.Message)
		}
	}
	for _, w := range p.Warnings {
		if p.App != nil && p.App.Mismatch && w == p.App.Message() {
			continue // already on top
		}
		a.warnf("%s", w)
	}
}

// confirmApp stops a deploy that replaces the app of the project with
// another one, unless the user names the app being replaced: --yes is not
// enough. asked is true when the user just confirmed it on the terminal.
func (a *App) confirmApp(p *plan.Plan, replace string, yes bool) (asked bool, err error) {
	if p.App == nil || !p.App.Mismatch || replace == p.App.Deployed {
		return false, nil
	}
	if replace == "" && !yes && a.TTY && !a.json {
		fmt.Fprintf(a.Stderr, "Type the name of the app to replace (%s) to continue: ", p.App.Deployed)
		line, _ := bufio.NewReader(a.Stdin).ReadString('\n')
		if strings.TrimSpace(line) == p.App.Deployed {
			return true, nil
		}
		return false, platform.Errorf("canceled", "", "deploy canceled")
	}
	return false, platform.Errorf("app_mismatch",
		fmt.Sprintf("check project_id and the API key. If you renamed the app or want to replace it, add --replace-app %q (--yes does not cover it)", p.App.Deployed),
		"%s", p.App.Message())
}

func (a *App) cmdDeploy(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("deploy", &c)
	pf := addPlanFlags(fs)
	yes := fs.Bool("yes", false, "do not ask for confirmation (required to delete without a terminal)")
	fs.BoolVar(yes, "y", false, "same as --yes")
	replaceApp := fs.String("replace-app", "", "name of the app of the project to replace, when it is not the one of the manifest")
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	t, err := a.target(ctx, &c)
	if err != nil {
		return err
	}
	po := deploy.PlanOptions{Prune: *pf.prune, SkipRouters: *pf.skipRouters}
	if !a.json {
		po.Log = a.Stderr
	}
	p, err := t.Plan(ctx, po)
	if err != nil {
		return err
	}
	if a.json {
		withManifestWarnings(p, t)
	} else {
		a.printPlan(p, *pf.verbose)
	}
	confirmed, err := a.confirmApp(p, *replaceApp, *yes)
	if err != nil {
		return err
	}
	if err := p.Blocked(); err != nil && p.HasChanges() {
		return err
	}
	if !p.HasChanges() {
		if err := p.RecordApp(ctx); err != nil && !a.json {
			a.warnf("could not record the app in the project: %v", err)
		}
		if a.json {
			a.emitJSON(deployOutput(p, nil, true))
		} else {
			a.printf("No changes: %s is up to date.\n", p.Env)
		}
		return nil
	}
	if !*yes && !(confirmed && !p.HasDeletes()) {
		if a.TTY && !a.json {
			if !a.confirm(fmt.Sprintf("Apply these changes to %s (%s)?", p.Env, p.ProjectID)) {
				return platform.Errorf("canceled", "", "deploy canceled")
			}
		} else if p.HasDeletes() {
			msg := fmt.Sprintf("the plan deletes %d resources", p.Summary[plan.Delete])
			if n := p.PrunedRoutes(); n > 0 {
				msg += fmt.Sprintf(" and stops serving %d routes", n)
			}
			return platform.Errorf("confirmation_required", "add --yes to delete without a terminal", "%s", msg)
		}
	}
	planned := len(p.Warnings) // already printed
	var applied []*plan.Change
	err = p.Apply(ctx, func(ch *plan.Change, err error) {
		if err == nil {
			applied = append(applied, ch)
			if !a.json {
				a.printf("  %s %s %s: done\n", symbols[ch.Action], ch.Resource, ch.Name)
			}
		}
	})
	if !a.json {
		for _, w := range p.Warnings[planned:] {
			a.warnf("%s", w)
		}
	}
	if err != nil {
		if a.json {
			out := deployOutput(p, applied, false)
			out["error"] = platform.AsError(err)
			a.emitJSON(out)
			return exitError{exitCode(platform.AsError(err))}
		}
		return err
	}
	if a.json {
		a.emitJSON(deployOutput(p, applied, true))
		return nil
	}
	a.printf("Deployed %s: %d changes applied.\n", p.Env, len(applied))
	if n := len(t.Manifest.Schedules); n > 0 {
		a.warnf("%d schedules of hola.yaml were NOT deployed: the platform has no cron yet, nothing will call them", n)
	}
	if len(p.Hosts) > 0 {
		a.printf("Hosts: %s (custom domains: add and verify them in the console)\n", strings.Join(p.Hosts, ", "))
	}
	return nil
}

func deployOutput(p *plan.Plan, applied []*plan.Change, ok bool) map[string]any {
	if applied == nil {
		applied = []*plan.Change{}
	}
	return map[string]any{
		"ok":         ok,
		"env":        p.Env,
		"project_id": p.ProjectID,
		// who decided it: hola.yaml, folder, default...
		"project_source": p.ProjectSource,
		"endpoint":       p.Endpoint,
		"applied":        applied,
		"plan":           p,
		"hosts":          p.Hosts,
		"warnings":       p.Warnings,
	}
}

func (a *App) cmdOpen(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("open", &c)
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	t, err := a.target(ctx, &c)
	if err != nil {
		return err
	}
	project, err := t.Client.GetProject(ctx, t.ProjectID)
	if err != nil {
		e := platform.AsError(err)
		if e.Hint == "" || e.Status == 401 || e.Status == 403 {
			e.Hint = "the projects API must accept the project API key (Glue with F4 routes)"
		}
		return e
	}
	hosts := plan.VerifiedHosts(project.Routers)
	if devcloud.IsLoopbackHost(t.Endpoint.Domain) {
		// the local cloud: only *.localhost hosts resolve here
		sort.SliceStable(hosts, func(i, j int) bool {
			return devcloud.IsLoopbackHost(hosts[i]) && !devcloud.IsLoopbackHost(hosts[j])
		})
	}
	if len(hosts) == 0 {
		return platform.Errorf("no_hosts", "add a host to the project in the console", "project %s has no verified hosts", t.ProjectID)
	}
	url := t.Endpoint.URL(hosts[0]) + "/"
	if a.json {
		a.emitJSON(map[string]any{"url": url, "hosts": hosts, "env": t.Env, "project_id": t.ProjectID})
		return nil
	}
	a.printf("%s\n", url)
	return nil
}

func (a *App) cmdPull(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("pull", &c)
	dir := fs.String("dir", ".", "directory of hola.yaml and the exported files")
	force := fs.Bool("force", false, "overwrite local files and manifest entries that differ from the project")
	skipRouters := fs.Bool("skip-routers", false, "do not read the routers (no static config)")
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	mpath := filepath.Join(*dir, manifest.DefaultFile)
	if c.manifest != manifest.DefaultFile {
		return platform.Errorf("usage", "pull writes <dir>/hola.yaml: use --dir", "-m is not supported by pull")
	}
	var existing *manifest.Manifest
	in := pull.Input{Dir: *dir, Force: *force, SkipRouters: *skipRouters}
	var client *platform.Client
	if m, err := manifest.Load(mpath); err == nil {
		existing = m
		name, env, err := m.ResolveEnv(c.env)
		if err != nil {
			return platform.Errorf("unknown_env", "", "%v", err)
		}
		sel := deploy.Select(*dir, "", &env)
		if sel.Warning != "" {
			a.warnf("%s", sel.Warning)
		}
		ep := sel.Endpoint
		in.Env, in.ProjectID = name, sel.ProjectID
		in.Domain = env.Domain
		if in.Domain == "" && os.Getenv("HOLA_DOMAIN") == "" {
			in.Domain = ep.Domain // the platform of the folder goes with its project
		}
		creds, _, err := credentials.Resolve(ep.Domain, in.ProjectID)
		if err != nil {
			return err
		}
		client = deploy.NewClient(ep, creds)
	} else if errors.Is(err, os.ErrNotExist) {
		in.Env = c.env
		if in.Env == "" {
			in.Env = os.Getenv("HOLA_ENV")
		}
		if in.Env == "" {
			in.Env = "prod"
		}
		sel := deploy.Select(*dir, "", nil)
		ep := sel.Endpoint
		in.Domain, in.ProjectID = ep.Domain, sel.ProjectID
		if os.Getenv("HOLA_DOMAIN") != "" {
			in.Domain = "" // local override, not part of the project
		}
		creds, _, err := credentials.Resolve(ep.Domain, in.ProjectID)
		if err != nil {
			return err
		}
		client = deploy.NewClient(ep, creds)
	} else {
		return platform.Errorf("invalid_manifest", "fix it or pull into another --dir", "%v", err)
	}
	t := &deploy.Target{Env: in.Env, ProjectID: in.ProjectID, Client: client}
	if err := t.CheckIdentity(ctx); err != nil {
		return err
	}
	in.ProjectID = t.ProjectID
	in.Existing = existing
	res, err := pull.Pull(ctx, client, in)
	if err != nil {
		return err
	}
	if a.json {
		a.emitJSON(res)
	} else {
		for _, f := range append(res.Files, res.Manifest) {
			if f.Action == "noop" {
				continue
			}
			line := fmt.Sprintf("  %-8s %s", f.Action, f.Path)
			if f.Detail != "" {
				line += "  (" + f.Detail + ")"
			}
			a.printf("%s\n", line)
		}
		for _, w := range res.Warnings {
			a.warnf("%s", w)
		}
		a.printf("Pulled %s (%s) into %s.\n", res.Env, res.ProjectID, *dir)
	}
	if res.Conflicts > 0 {
		if !a.json {
			fmt.Fprintf(a.Stderr, "error: %d conflicts: local files were kept (use --force to overwrite)\n", res.Conflicts)
		}
		return exitError{ExitError}
	}
	return nil
}
