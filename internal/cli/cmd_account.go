package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/holacloud/hola/internal/credentials"
	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// domainFor returns the platform domain: --domain, else the environment of
// the manifest (when there is one), else HOLA_DOMAIN / hola.cloud.
func (a *App) endpointFor(c *common, domainFlag string) (platform.Endpoint, string, string) {
	if domainFlag != "" {
		ep := platform.ResolveEndpoint(domainFlag)
		ep.Domain = strings.ToLower(domainFlag)
		return ep, "", ""
	}
	if m, err := manifest.Load(c.manifest); err == nil {
		if name, env, err := m.ResolveEnv(c.env); err == nil {
			return platform.ResolveEndpoint(env.Domain), name, env.ProjectFor()
		}
	}
	return platform.ResolveEndpoint(""), "", ""
}

const loginUsage = `Usage: hola login [--domain d]

Shows a page and a code: a person approves in the browser, choosing a project,
and an API key of that project is stored here (never printed). It works over
SSH (open the page on any machine) and without a terminal.
With --json: one event per line (authorize, logged_in, error).

For CI and scripts, with a key of the console (no browser):
  hola login --api-key <key> --api-secret-stdin
  HOLA_API_KEY=... HOLA_API_SECRET=... hola login

Flags:
`

// loginBrowser is hola login without a key: somebody approves it in a browser.
func (a *App) loginBrowser(ctx context.Context, ep platform.Endpoint, env, envProject string, noBrowser bool) error {
	res, err := a.authorize(ctx, ep, platform.DeviceRequest{Action: "login", ProjectID: envProject}, noBrowser)
	if err != nil {
		return err
	}
	if a.json {
		a.event("logged_in", res.fields(ep.Domain))
	} else {
		name := res.ProjectID
		if res.ProjectName != "" {
			name = res.ProjectName + " (" + res.ProjectID + ")"
		}
		a.printf("Logged in to %s: project %s\nAPI key %q stored in %s\n", ep.Domain, name, res.KeyName, res.Path)
	}
	if envProject != "" && envProject != res.ProjectID {
		a.warnf("the environment %s of hola.yaml is %s, not the project you chose", env, envProject)
	}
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
	browser := fs.Bool("browser", false, "authorize in the browser even with HOLA_API_KEY or CI set")
	noBrowser := fs.Bool("no-browser", false, "print the URL to authorize this terminal, without opening it")
	fs.Usage = func() { fmt.Fprint(a.Stderr, loginUsage); fs.PrintDefaults() }
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	ep, env, envProject := a.endpointFor(&c, *domain)
	keyGiven := *key != "" || *secret != "" || *secretStdin || *noVerify || *withKey
	if *browser && keyGiven {
		return platform.Errorf("usage", "run `hola login -h`", "--browser does not go with the flags of the API key")
	}
	if !keyGiven && (*browser || (os.Getenv("HOLA_API_KEY") == "" && os.Getenv("HOLA_API_SECRET") == "" && !unattended())) {
		err := a.loginBrowser(ctx, ep, env, envProject, *noBrowser)
		if platform.AsError(err) == nil || platform.AsError(err).Code != "device_login_unavailable" || !a.TTY || a.json {
			return a.finish(err)
		}
		a.warnf("%v: using an API key (console > project > API keys)", err)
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
	f, err := credentials.Load()
	if err != nil {
		return err
	}
	f.Set(ep.Domain, k)
	if err := f.Save(); err != nil {
		return err
	}
	path, _ := credentials.Path()
	if a.json {
		a.emitJSON(map[string]any{"domain": ep.Domain, "project_id": k.ProjectID, "path": path})
		return nil
	}
	if k.ProjectID != "" {
		a.printf("Logged in to %s with a key of %s (stored in %s)\n", ep.Domain, k.ProjectID, path)
	} else {
		a.printf("Stored the key for %s in %s (not verified)\n", ep.Domain, path)
	}
	return nil
}

func (a *App) cmdLogout(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("logout", &c)
	domain := fs.String("domain", "", "platform domain")
	project := fs.String("project-id", "", "remove only the key of this project")
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	ep, _, _ := a.endpointFor(&c, *domain)
	f, err := credentials.Load()
	if err != nil {
		return err
	}
	removed := f.Remove(ep.Domain, *project)
	if removed {
		if err := f.Save(); err != nil {
			return err
		}
	}
	if a.json {
		a.emitJSON(map[string]any{"domain": ep.Domain, "removed": removed})
		return nil
	}
	if removed {
		a.printf("Removed the keys of %s\n", ep.Domain)
	} else {
		a.printf("No keys stored for %s\n", ep.Domain)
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
	ep, env, projectID := a.endpointFor(&c, *domain)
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
	}
	// an environment without project id (nor HOLA_PROJECT_ID) is the
	// project of the key
	mismatch := env != "" && projectID != "" && projectID != me.ProjectID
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
		if mismatch {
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
