package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/holacloud/hola/internal/credentials"
	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// location is what the current folder says: platform, project and hola.yaml.
type location struct {
	deploy.Selection
	Dir         string // folder of hola.yaml, else the current one
	Env         string // environment of hola.yaml ("" without one)
	EnvProject  string // its project_id
	EnvDomain   string
	hasManifest bool
}

// locate finds the platform domain and project: see deploy.Select. With
// --domain, hola.yaml only tells which folder it is.
func (a *App) locate(c *common, domainFlag string) location {
	at := location{Dir: filepath.Dir(c.manifest)}
	m, err := manifest.Load(c.manifest)
	at.hasManifest = err == nil
	if !at.hasManifest {
		if _, err := os.Stat(c.manifest); err != nil {
			at.Dir = "."
		}
	}
	var env *manifest.Environment
	if at.hasManifest && domainFlag == "" {
		if name, e, err := m.ResolveEnv(c.env); err == nil {
			env, at.Env, at.EnvProject = &e, name, e.ProjectID
		}
	}
	at.Selection = deploy.Select(at.Dir, domainFlag, env)
	at.EnvDomain = at.Endpoint.Domain
	return at
}

// folderChoice is the folder a login associates with the project.
type folderChoice struct {
	dir                   string // real path; "" when it can not be associated
	envProject, envDomain string // hola.yaml, which wins over the folder
}

func (at location) folder() folderChoice {
	real, err := credentials.RealDir(at.Dir)
	if err != nil || !credentials.CanAssociate(real) {
		return folderChoice{}
	}
	return folderChoice{dir: real, envProject: at.EnvProject, envDomain: at.EnvDomain}
}

// forProject returns the folder to associate with a project: none when
// hola.yaml names another project of the platform, which would always win.
func (f folderChoice) forProject(domain, projectID string) string {
	if f.envProject != "" && f.envProject != projectID && f.envDomain == domain {
		return ""
	}
	return f.dir
}

// tellFolder says what happened with the folder after a login.
func (a *App) tellFolder(at location, projectID, folder string) {
	if at.EnvProject != "" && at.EnvProject != projectID {
		a.warnf("the environment %s of hola.yaml is %s, not the project you chose: change its project_id to work on this one", at.Env, at.EnvProject)
		return
	}
	if a.json {
		return
	}
	if folder != "" {
		a.printf("Folder %s and its subfolders now use this project\n", printable(folder))
	} else {
		a.printf("This folder is not associated with the project (it is your home directory or contains it): run hola login in the folder of a project\n")
	}
}

const loginUsage = `Usage: hola login [--domain d] [--browser] [--new-key]

Shows a page and a code: a person approves in the browser, choosing a project,
and an API key of that project is stored here (never printed). It works over
SSH (open the page on any machine) and without a terminal.
The folder of hola.yaml, or else the current one, is associated with the
project: commands in it and in its subfolders use it.

This machine has one key per project: a login reuses the one it has while it
works. When the folder already has a project with a working key there is
nothing to do and no browser is opened:
  hola login --browser    choose another project
  hola login --new-key    a new key; the previous one of this machine is revoked
With --json: one event per line (authorize, logged_in, error).

For CI and scripts, with a key of the console (no browser):
  hola login --api-key <key> --api-secret-stdin
  HOLA_API_KEY=... HOLA_API_SECRET=... hola login

Flags:
`

// loginKnown is hola login where there is nothing to do: the folder has a
// project and this machine a key of it that works.
func (a *App) loginKnown(ctx context.Context, at location) (done bool, err error) {
	switch at.Source {
	case deploy.FromManifest, deploy.FromFolder, deploy.FromProjEnv:
	default:
		return false, nil
	}
	ep := at.Endpoint
	key, err := storedKey(ep.Domain, at.ProjectID)
	if err != nil || key == nil {
		return false, err
	}
	works, err := a.keyWorks(ctx, ep, key, 2)
	if err != nil {
		return false, a.interrupted(ctx, err)
	}
	if !works {
		a.note("the key of this machine for " + at.ProjectID + " is not valid anymore: a new one is needed")
		return false, nil
	}
	res := &authorized{DeviceProject: platform.DeviceProject{ID: at.ProjectID}, Reused: true, Folder: at.Folder}
	if at.Source == deploy.FromManifest {
		res.Folder = at.folder().forProject(ep.Domain, at.ProjectID)
	}
	if res.Path, err = storeKey(ep.Domain, *key, res.Folder); err != nil {
		return false, err
	}
	if a.json {
		f := res.fields(ep.Domain)
		f["project_source"] = at.Source
		a.event("logged_in", f)
		return true, nil
	}
	from := string(at.Source)
	if at.Source == deploy.FromFolder {
		from = "the folder " + printable(at.Folder)
	}
	a.printf("Already logged in to %s: project %s (from %s), with a key that works\n", ep.Domain, at.ProjectID, from)
	a.printf("To choose another project: hola login --browser. For a new key: hola login --new-key\n")
	return true, nil
}

// loginBrowser is hola login without a key: somebody approves it in a browser.
func (a *App) loginBrowser(ctx context.Context, at location, noBrowser, newKey bool) error {
	ep := at.Endpoint
	res, err := a.authorize(ctx, ep, authorization{DeviceRequest: platform.DeviceRequest{Action: "login", ProjectID: at.ProjectID},
		noBrowser: noBrowser, newKey: newKey, folder: at.folder()})
	if err != nil {
		return err
	}
	if a.json {
		a.event("logged_in", res.fields(ep.Domain))
	} else {
		name := res.ID
		if res.Name != "" {
			name = res.Name + " (" + res.ID + ")"
		}
		a.printf("Logged in to %s: project %s\n", ep.Domain, name)
		if res.Reused {
			a.printf("This machine already had a key of it that works: no other was created\n")
		} else {
			a.printf("API key %q stored in %s\n", res.KeyName, res.Path)
		}
	}
	a.tellFolder(at, res.ID, res.Folder)
	return nil
}

func (a *App) cmdLogin(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("login", &c)
	domain := fs.String("domain", "", "platform domain (default: environment of hola.yaml, $HOLA_DOMAIN or hola.cloud)")
	key := fs.String("api-key", "", "API key (default $HOLA_API_KEY)")
	secret := fs.String("api-secret", "", "API secret (default $HOLA_API_SECRET; prefer --api-secret-stdin)")
	secretStdin := fs.Bool("api-secret-stdin", false, "read the API secret from stdin")
	noVerify := fs.Bool("no-verify", false, "store the key without checking it")
	withKey := fs.Bool("with-key", false, "ask for an API key instead of using the browser")
	browser := fs.Bool("browser", false, "choose a project in the browser, even if this folder has one or HOLA_API_KEY or CI are set")
	newKey := fs.Bool("new-key", false, "create a new key in the browser and revoke the previous one of this machine")
	noBrowser := fs.Bool("no-browser", false, "print the URL to authorize this terminal, without opening it")
	fs.Usage = func() { fmt.Fprint(a.Stderr, loginUsage); fs.PrintDefaults() }
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	at := a.locate(&c, *domain)
	ep := at.Endpoint
	keyGiven := *key != "" || *secret != "" || *secretStdin || *noVerify || *withKey
	inBrowser := *browser || *newKey
	if inBrowser && keyGiven {
		return platform.Errorf("usage", "run `hola login -h`", "--browser and --new-key do not go with the flags of the API key")
	}
	if !keyGiven && (inBrowser || (os.Getenv("HOLA_API_KEY") == "" && os.Getenv("HOLA_API_SECRET") == "")) {
		if !inBrowser {
			if done, err := a.loginKnown(ctx, at); done || err != nil {
				return a.finish(err)
			}
		}
		if inBrowser || !unattended() {
			err := a.loginBrowser(ctx, at, *noBrowser, *newKey)
			if err == nil || platform.AsError(err).Code != "device_login_unavailable" || !a.TTY || a.json {
				return a.finish(err)
			}
			a.warnf("%v: using an API key (console > project > API keys)", err)
		}
	}
	if *key == "" {
		*key = os.Getenv("HOLA_API_KEY")
	}
	if *secret == "" && !*secretStdin {
		*secret = os.Getenv("HOLA_API_SECRET")
	}
	if *secretStdin {
		line, err := bufio.NewReader(a.Stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		*secret = strings.TrimSpace(line)
	}
	if (*key == "" || *secret == "") && a.TTY && !a.json {
		r := bufio.NewReader(a.Stdin)
		if *key == "" {
			fmt.Fprintf(a.Stderr, "API key for %s: ", ep.Domain)
			line, _ := r.ReadString('\n')
			*key = strings.TrimSpace(line)
		}
		if *secret == "" {
			fmt.Fprint(a.Stderr, "API secret: ")
			if f, ok := a.Stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
				b, err := term.ReadPassword(int(f.Fd()))
				fmt.Fprintln(a.Stderr)
				if err != nil {
					return err
				}
				*secret = strings.TrimSpace(string(b))
			} else {
				line, _ := r.ReadString('\n')
				*secret = strings.TrimSpace(line)
			}
		}
	}
	if *key == "" || *secret == "" {
		return platform.Errorf("missing_credentials", "pass --api-key and --api-secret-stdin (or set HOLA_API_KEY and HOLA_API_SECRET); create keys in the console > project > API keys, or run `hola login` where a person can use a browser", "API key and secret are required")
	}
	k := credentials.Key{APIKey: *key, APISecret: *secret}
	if !*noVerify {
		me, err := deploy.NewClient(ep, platform.Credentials{APIKey: *key, APISecret: *secret}).Me(ctx)
		if err != nil {
			return err
		}
		if me.ProjectID == "" {
			return platform.Errorf("project_required", "use a project API key", "the key is not a project API key (kind %s)", me.Kind)
		}
		k.ProjectID = me.ProjectID
	}
	previous, err := storedKey(ep.Domain, k.ProjectID)
	if err != nil {
		return err
	}
	if previous != nil && previous.APIKey == k.APIKey {
		k.Source = previous.Source
	}
	folder := ""
	if k.ProjectID != "" {
		folder = at.folder().forProject(ep.Domain, k.ProjectID)
	}
	path, err := storeKey(ep.Domain, k, folder)
	if err != nil {
		return err
	}
	if previous != nil && previous.APIKey != k.APIKey && previous.Source == credentials.SourceBrowser {
		a.warnf("the key hola login had created for this machine is not used anymore but is still active: delete it in %s", keysPage(ep, k.ProjectID))
	}
	if a.json {
		out := map[string]any{"domain": ep.Domain, "project_id": k.ProjectID, "path": path}
		if folder != "" {
			out["folder"] = folder
		}
		a.emitJSON(out)
	} else if k.ProjectID != "" {
		a.printf("Logged in to %s with a key of %s (stored in %s)\n", ep.Domain, k.ProjectID, path)
	} else {
		a.printf("Stored the key for %s in %s (not verified)\n", ep.Domain, path)
	}
	if k.ProjectID != "" {
		a.tellFolder(at, k.ProjectID, folder)
	}
	return nil
}

const logoutUsage = `Usage: hola logout [--domain d] [--project-id id | --all]

Closes the project of this folder (hola.yaml, or the folder of hola login):
deletes its key from this machine and forgets the folders associated with it.
  --project-id id   another project
  --all             every project of the platform domain
Keys created by hola login in the browser are also revoked on the platform. A
key you typed is only deleted here, because it may be in use somewhere else
(CI).
`

func (a *App) cmdLogout(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("logout", &c)
	domain := fs.String("domain", "", "platform domain")
	project := fs.String("project-id", "", "close this project instead of the one of the folder")
	all := fs.Bool("all", false, "close every project of the domain")
	fs.Usage = func() { fmt.Fprint(a.Stderr, logoutUsage); fs.PrintDefaults() }
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	if *all && *project != "" {
		return platform.Errorf("usage", "run `hola logout -h`", "--all and --project-id do not go together")
	}
	at := a.locate(&c, *domain)
	ep := at.Endpoint
	if !*all && *project == "" {
		// never guess: the last login of the domain may be of any folder
		if at.ProjectID == "" {
			return platform.Errorf("project_required", "choose one with --project-id, or close every project of "+ep.Domain+" with --all", "this folder has no project: nothing was closed")
		}
		if at.Warning != "" {
			a.warnf("%s", at.Warning)
		}
		*project = at.ProjectID
	}
	f, err := credentials.Load()
	if err != nil {
		return err
	}
	keys := []revocation{}
	offline := ""
	for _, k := range f.Keys(ep.Domain, *project) {
		if offline != "" && k.Source == credentials.SourceBrowser { // do not wait for each one
			keys = append(keys, revocation{ProjectID: k.ProjectID, Status: keyActive, Reason: offline, URL: keysPage(ep, k.ProjectID)})
			continue
		}
		r := a.revoke(ctx, ep, &k)
		if ctx.Err() != nil {
			// nothing deleted here yet: running it again finishes the job
			return platform.Errorf("interrupted", "run hola logout again", "canceled")
		}
		if r.Status == keyActive {
			offline = r.Reason
		}
		keys = append(keys, r)
	}
	if f, err = credentials.Load(); err != nil { // it took a while
		return err
	}
	removed := f.Remove(ep.Domain, *project)
	folders := f.Dissociate(ep.Domain, *project)
	if removed || folders > 0 {
		if err := f.Save(); err != nil {
			return err
		}
	}
	if a.json {
		out := map[string]any{"domain": ep.Domain, "removed": removed, "keys": keys, "folders": folders}
		if *project != "" {
			out["project_id"] = *project
		}
		a.emitJSON(out)
		return nil
	}
	if !removed && folders == 0 {
		if *project != "" {
			a.printf("No keys stored for %s on %s\n", *project, ep.Domain)
		} else {
			a.printf("No keys stored for %s\n", ep.Domain)
		}
		return nil
	}
	for _, r := range keys {
		name := r.ProjectID
		if name == "" {
			name = "unknown project"
		}
		switch r.Status {
		case keyRevoked:
			a.printf("%s: key revoked and deleted from this machine\n", name)
		case keyInactive:
			a.printf("%s: key deleted from this machine (it was not valid anymore)\n", name)
		case keyKept:
			a.printf("%s: key deleted from this machine only. It was not created by a login in the browser, so it may be in use elsewhere (CI) and is still active: %s\n", name, keysPage(ep, r.ProjectID))
		default:
			a.printf("%s: key deleted from this machine\n", name)
			a.warnf("the key of %s could NOT be revoked and is still active (%s): delete it in %s", name, r.Reason, r.URL)
		}
	}
	if folders > 0 {
		a.printf("Folders forgotten: %d\n", folders)
	}
	if left := len(f.Keys(ep.Domain, "")); left > 0 {
		a.printf("Other projects still open on %s: %d (hola logout --all closes them)\n", ep.Domain, left)
	}
	return nil
}

func (a *App) cmdWhoami(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("whoami", &c)
	domain := fs.String("domain", "", "platform domain")
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	at := a.locate(&c, *domain)
	ep, env, projectID := at.Endpoint, at.Env, at.ProjectID
	if at.Warning != "" {
		a.warnf("%s", at.Warning)
	}
	creds, src, err := credentials.Resolve(ep.Domain, projectID)
	if err != nil {
		return err
	}
	me, err := deploy.NewClient(ep, creds).Me(ctx)
	if err != nil {
		return err
	}
	out := map[string]any{
		"domain":     ep.Domain,
		"project_id": me.ProjectID,
		"kind":       me.Kind,
		"id":         me.ID,
		"key_source": src,
		// who decided the project: hola.yaml, folder, default...
		"project_source": at.Source,
	}
	if at.Folder != "" {
		out["project_folder"] = at.Folder
	}
	if at.Warning != "" {
		out["warning"] = at.Warning
	}
	// an environment without project id (nor HOLA_PROJECT_ID) is the
	// project of the key
	mismatch := projectID != "" && projectID != me.ProjectID
	if env != "" {
		out["env"] = env
		out["env_project_id"] = projectID
		if projectID == "" {
			out["env_project_id"] = me.ProjectID
		}
		out["matches_env"] = !mismatch
	}
	if a.json {
		a.emitJSON(out)
	} else {
		a.printf("%s on %s (%s, key from %s)\n", me.ProjectID, ep.Domain, me.Kind, src)
		switch at.Source {
		case deploy.FromFolder:
			a.printf("project from the folder %s (hola login)\n", printable(at.Folder))
		case deploy.FromDefault:
			a.printf("project from the last hola login: hola.yaml and this folder have none\n")
		default:
			a.printf("project from %s\n", at.Source)
		}
		if mismatch && env == "" {
			a.warnf("%s is %s: this key is of another project", at.Source, projectID)
		} else if mismatch {
			a.warnf("environment %s is %s: this key is of another project", env, projectID)
		}
	}
	if mismatch {
		return exitError{ExitAuth}
	}
	return nil
}

func (a *App) cmdLogs(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("logs", &c)
	follow := fs.Bool("follow", false, "keep streaming new events")
	fs.BoolVar(follow, "f", false, "same as --follow")
	source := fs.String("source", "", "only events of a source: lambda, run, glue, api...")
	grep := fs.String("grep", "", "only events matching this regular expression (server side)")
	tail := fs.Int("tail", 100, "show the last N events (0 = all)")
	since := fs.Duration("since", 0, "only events newer than this (e.g. 10m, 2h)")
	request := fs.String("request-id", "", "only events of a request id")
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	t, err := a.target(ctx, &c)
	if err != nil {
		return err
	}
	var regex []string
	if *source != "" {
		for _, r := range *source {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return platform.Errorf("usage", "e.g. --source lambda", "invalid --source %q", *source)
			}
		}
		regex = append(regex, `"source":"`+*source+`"`)
	}
	if *request != "" {
		regex = append(regex, `"request_id":"`+regexpQuote(*request)+`"`)
	}
	if *grep != "" {
		regex = append(regex, *grep)
	}
	body, err := t.Client.FilterLogs(ctx, t.ProjectID, regex, *follow)
	if err != nil {
		return err
	}
	defer body.Close()

	var cutoff time.Time
	if *since > 0 {
		cutoff = time.Now().Add(-*since)
	}
	keep := func(e *platform.LogEvent) bool {
		if *source != "" && e.Str("source") != *source {
			return false
		}
		if !cutoff.IsZero() {
			if ts, err := time.Parse(time.RFC3339Nano, e.Str("ts")); err == nil && ts.Before(cutoff) {
				return false
			}
		}
		return true
	}
	print := func(e *platform.LogEvent) {
		if a.json {
			out := map[string]any{}
			for k, v := range e.Metadata {
				out[k] = v
			}
			out["message"] = e.Message
			b, _ := jsonLine(out)
			a.Stdout.Write(b)
			return
		}
		a.printf("%s\n", formatEvent(e))
	}
	return streamEvents(ctx, body, *follow, *tail, keep, print)
}
