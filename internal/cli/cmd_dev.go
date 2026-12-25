package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/devcloud"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/plan"
	"github.com/holacloud/hola/internal/platform"
)

// Watch timings (variables for the tests).
var (
	devPollInterval = 250 * time.Millisecond
	devDebounce     = 300 * time.Millisecond
)

// devCloud is the local cloud as hola dev uses it (devcloud.Cloud; the
// tests use a fake).
type devCloud interface {
	Start(ctx context.Context) (*devcloud.State, error)
	Stop()
	Exited() <-chan devcloud.Exit
	APIKey() platform.Credentials
}

var newDevCloud = func(o devcloud.Options) (devCloud, error) { return devcloud.New(o) }

// devEvents prints the events of hola dev: text lines, or with --json one
// JSON object per line ({"event": ..., "ts": ...}).
type devEvents struct {
	a  *App
	mu sync.Mutex
}

func (e *devEvents) emit(event string, fields map[string]any, text string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.a.json {
		out := map[string]any{"event": event, "ts": time.Now().UTC().Format(time.RFC3339Nano)}
		for k, v := range fields {
			out[k] = v
		}
		b, _ := jsonLine(out)
		e.a.Stdout.Write(b)
		return
	}
	if text != "" {
		fmt.Fprintln(e.a.Stdout, text)
	}
}

// fail reports an error as an event and returns the exit code to use.
func (e *devEvents) fail(phase string, err error) error {
	pe := platform.AsError(err)
	if e.a.json {
		e.emit("error", map[string]any{"phase": phase, "error": pe}, "")
	} else {
		e.mu.Lock()
		fmt.Fprintf(e.a.Stderr, "error: %s\n", pe.Error())
		if pe.Hint != "" {
			fmt.Fprintf(e.a.Stderr, "hint: %s\n", pe.Hint)
		}
		e.mu.Unlock()
	}
	return exitError{exitCode(pe)}
}

func (a *App) cmdDev(ctx context.Context, args []string) error {
	for i, arg := range args {
		if arg == "install" {
			return a.cmdDevInstall(ctx, append(append([]string{}, args[:i]...), args[i+1:]...))
		}
		if !strings.HasPrefix(arg, "-") {
			break
		}
	}
	var c common
	fs := a.flags("dev", &c)
	portBase := fs.Int("port-base", devcloud.DefaultPortBase, "first port of the local cloud (it uses 10 ports; never 19000-19999)")
	binDir := fs.String("platform-bin", "", "directory with the platform binaries (default $HOLA_DEV_BIN, "+devcloud.DefaultBinDir()+", then PATH)")
	once := fs.Bool("once", false, "deploy once to the local cloud already running (started by another hola dev) and exit")
	prune := fs.Bool("prune", false, "delete resources of the dev project that are not in the manifest")
	noWatch := fs.Bool("no-watch", false, "start and deploy, but do not redeploy on changes")
	fs.Usage = func() {
		fmt.Fprint(a.Stderr, "Usage: hola dev [flags]      local hola.cloud for hola.yaml, redeployed on changes\n       hola dev --once      deploy to the running local cloud\n       hola dev install     build the platform binaries from $HOLA_SRC\n\n")
		fs.PrintDefaults()
	}
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	if c.env != "" && c.env != devcloud.Env {
		return platform.Errorf("usage", "hola dev always targets the local cloud (env dev)", "--env %s is not supported by hola dev", c.env)
	}
	ev := &devEvents{a: a}
	m, err := a.loadManifestFor(c.manifest, devcloud.Env)
	if err != nil {
		return ev.fail("manifest", err)
	}
	layout := devcloud.LayoutFor(m.Dir)

	if *once {
		st, err := layout.Running()
		if err != nil {
			return ev.fail("start", err)
		}
		sec, err := layout.LoadSecrets()
		if err != nil || sec.APIKey == nil {
			return ev.fail("start", platform.Errorf("dev_not_running", "restart `hola dev`", "the local cloud has no API key"))
		}
		d := &devDeployer{a: a, ev: ev, path: c.manifest, st: st, key: *sec.APIKey, prune: *prune}
		if err := d.deploy(ctx, nil); err != nil {
			return exitError{exitCode(platform.AsError(err))}
		}
		ev.emit("url", map[string]any{"url": st.URL, "host": st.Host, "project_id": st.ProjectID, "env": devcloud.Env}, "App: "+st.URL)
		return nil
	}

	// SIGHUP (terminal closed) stops the services too
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
	defer stop()

	ports, err := devcloud.NewPorts(*portBase)
	if err != nil {
		return ev.fail("start", err)
	}
	cloud, err := newDevCloud(devcloud.Options{
		ProjectDir: m.Dir, Project: m.Project, PortBase: *portBase, BinDir: *binDir,
		Progress: func(step string) { ev.emit("progress", map[string]any{"step": step}, "  "+step) },
	})
	if err != nil {
		return ev.fail("start", err)
	}
	ev.emit("starting", map[string]any{"project": m.Project, "dir": layout.Root, "ports": ports},
		fmt.Sprintf("hola dev: local hola.cloud for %s (data in %s, git-ignored)", m.Project, relPath(layout.Root)))
	st, err := cloud.Start(ctx)
	if err != nil {
		if ctx.Err() != nil {
			ev.emit("stopped", nil, "stopped")
			return nil
		}
		return ev.fail("start", err)
	}
	defer func() {
		ev.emit("stopping", nil, "stopping the local cloud...")
		cloud.Stop()
		ev.emit("stopped", nil, "stopped")
	}()
	ev.emit("started", map[string]any{"env": devcloud.Env, "project_id": st.ProjectID, "endpoint": st.Endpoint(), "ports": st.Ports, "pid": st.PID, "logs_dir": layout.LogsDir()},
		fmt.Sprintf("Local cloud ready: env dev, project %s, Glue on :%d", st.ProjectID, st.Ports.Glue))

	d := &devDeployer{a: a, ev: ev, path: c.manifest, st: st, key: cloud.APIKey(), prune: *prune}
	_ = d.deploy(ctx, nil) // errors are events: fix the files and save
	ev.emit("url", map[string]any{"url": st.URL, "host": st.Host, "project_id": st.ProjectID, "env": devcloud.Env, "logs": "hola logs --env dev -f"},
		fmt.Sprintf("\n  App:  %s\n  Logs: hola logs --env dev -f   (service logs: %s)\n", st.URL, relPath(layout.LogsDir())))

	var changes <-chan devcloud.Batch
	if !*noWatch {
		changes = devcloud.Watch(ctx, d.watchList, devPollInterval, devDebounce)
		ev.emit("watching", map[string]any{"paths": d.relList()}, "Watching "+strings.Join(d.relList(), ", ")+" (Ctrl+C stops)")
	} else {
		ev.emit("watching", map[string]any{"paths": []string{}}, "Not watching files (Ctrl+C stops)")
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case ex := <-cloud.Exited():
			text := ex.LogTail
			return ev.fail("service", platform.Errorf("service_exited", "see "+ex.Log+"; restart hola dev", "%s exited unexpectedly (%v); stopping the local cloud\n%s", ex.Name, ex.Err, text))
		case batch := <-changes:
			rel := make([]string, len(batch.Paths))
			for i, p := range batch.Paths {
				rel[i] = relPath(p)
			}
			ev.emit("changed", map[string]any{"paths": rel}, "changed: "+strings.Join(rel, ", "))
			_ = d.deploy(ctx, rel)
			close(batch.Done)
		}
	}
}

// devDeployer deploys the manifest to the local cloud with the code of
// `hola deploy` (plan + apply) and keeps the list of files to watch.
type devDeployer struct {
	a     *App
	ev    *devEvents
	path  string
	st    *devcloud.State
	key   platform.Credentials
	prune bool

	mu    sync.Mutex
	watch []string
}

func (d *devDeployer) deploy(ctx context.Context, trigger []string) error {
	start := time.Now()
	m, err := d.a.loadManifestFor(d.path, devcloud.Env)
	if err != nil {
		d.setWatch(nil)
		return d.ev.fail("deploy", err)
	}
	d.setWatch(m)
	t := deploy.DevTarget(m, d.st, d.key)
	p, err := t.Plan(ctx, deploy.PlanOptions{Prune: d.prune})
	if err != nil {
		return d.ev.fail("deploy", err)
	}
	var applied []*plan.Change
	routers := false
	err = p.Apply(ctx, func(ch *plan.Change, err error) {
		if err == nil {
			applied = append(applied, ch)
			if ch.Resource == plan.ResRouters {
				routers = true
			}
		}
	})
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		return d.ev.fail("deploy", err)
	}
	if routers && ctx.Err() == nil {
		// Glue serves new routers after its next reload
		select {
		case <-time.After(devcloud.RouterReload):
		case <-ctx.Done():
		}
	}
	var lines []string
	for _, ch := range applied {
		line := fmt.Sprintf("  %s %s %s", symbols[ch.Action], ch.Resource, ch.Name)
		if ch.Detail != "" {
			line += "  (" + ch.Detail + ")"
		}
		lines = append(lines, line)
	}
	orphans := p.Summary[plan.Orphan]
	text := fmt.Sprintf("deployed in %s: %d changes", time.Since(start).Round(10*time.Millisecond), len(applied))
	if len(applied) == 0 {
		text = "deployed: no changes"
	}
	if len(lines) > 0 {
		text += "\n" + strings.Join(lines, "\n")
	}
	if orphans > 0 && !d.prune {
		text += fmt.Sprintf("\n  ? %d orphans not in the manifest (hola dev --prune deletes them)", orphans)
	}
	if applied == nil {
		applied = []*plan.Change{}
	}
	d.ev.emit("deployed", map[string]any{
		"env": devcloud.Env, "project_id": p.ProjectID, "applied": applied, "summary": p.Summary,
		"warnings": p.Warnings, "trigger": trigger, "duration_ms": time.Since(start).Milliseconds(), "url": d.st.URL,
	}, text)
	if !d.a.json {
		for _, w := range p.Warnings {
			d.a.warnf("%s", w)
		}
	}
	return nil
}

// setWatch updates the files to watch: the manifest, the static directory
// and the lambda files (the manifest alone while it is invalid, plus what
// was watched before).
func (d *devDeployer) setWatch(m *manifest.Manifest) {
	abs, _ := filepath.Abs(d.path)
	list := []string{abs}
	if m != nil {
		if m.Static != nil && m.Static.Dir != "" {
			list = append(list, filepath.Clean(m.Abs(m.Static.Dir)))
		}
		for _, l := range m.Lambdas {
			list = append(list, filepath.Clean(m.Abs(l.File)))
			for _, inc := range l.Include {
				list = append(list, filepath.Clean(m.Abs(inc)))
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if m == nil {
		list = append(list, d.watch...)
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range list {
		if p, err := filepath.Abs(p); err == nil && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out[1:])
	d.watch = out
}

func (d *devDeployer) watchList() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.watch...)
}

func (d *devDeployer) relList() []string {
	var out []string
	for _, p := range d.watchList() {
		out = append(out, relPath(p))
	}
	return out
}

// relPath shows p relative to the working directory when it is inside.
func relPath(p string) string {
	wd, err := os.Getwd()
	if err != nil {
		return p
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.Rel(wd, abs); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return p
}

func (a *App) cmdDevInstall(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("dev install", &c)
	src := fs.String("src", os.Getenv("HOLA_SRC"), "directory with the platform repos: glue2/, inceptiondb-saas/, instantlogs-saas/, lambdas/, files/ (default $HOLA_SRC)")
	dest := fs.String("bin", "", "where to put the binaries (default $HOLA_DEV_BIN or "+devcloud.DefaultBinDir()+")")
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	if *dest == "" {
		*dest = os.Getenv("HOLA_DEV_BIN")
	}
	if *dest == "" {
		*dest = devcloud.DefaultBinDir()
	}
	if *dest == "" {
		return errors.New("no home directory: pass --bin")
	}
	built := []map[string]string{}
	err := devcloud.Install(ctx, *src, *dest, func(name, path string) {
		built = append(built, map[string]string{"name": name, "path": path})
		if !a.json {
			a.printf("built %s\n", path)
		}
	})
	if err != nil {
		return err
	}
	if a.json {
		a.emitJSON(map[string]any{"bin": *dest, "built": built})
		return nil
	}
	a.printf("Platform binaries in %s: run `hola dev` in a project.\n", *dest)
	return nil
}
