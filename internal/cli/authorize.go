package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/holacloud/hola/internal/credentials"
	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/platform"
)

// Waits of the browser authorization (shorter in tests).
var (
	devicePollUnit  = time.Second      // unit of the interval the platform gives
	deviceGrace     = 2 * time.Minute  // past the expiry, to collect an approval of the last moment
	deviceFarewell  = 5 * time.Second  // to cancel or acknowledge after Ctrl+C
	deviceMaxPause  = 30 * time.Second // between retries without network
	deviceKeySettle = 500 * time.Millisecond
)

// authorized is the project a person gave access to; its key is stored.
type authorized struct {
	ProjectID, ProjectName, Host string
	KeyName                      string
	Path                         string // credentials file
}

func (r *authorized) fields(domain string) map[string]any {
	return map[string]any{
		"domain": domain, "project_id": r.ProjectID, "project_name": r.ProjectName, "host": r.Host,
		"key_name": r.KeyName, "path": r.Path,
	}
}

// authorize asks a person to approve req in their browser, waits, and stores
// the API key it gets. The key is never printed. With --json it writes one
// event per line; the instructions of the text mode go to stderr.
func (a *App) authorize(ctx context.Context, ep platform.Endpoint, req platform.DeviceRequest, noBrowser bool) (*authorized, error) {
	req.Host, _ = os.Hostname()
	req.OS, req.Version = runtime.GOOS, BuildVersion()
	client := deploy.NewClient(ep, platform.Credentials{})
	dev := client.Device()

	// Before bothering anybody: the key must have a place to go
	if _, err := credentials.Load(); err != nil {
		return nil, err
	}
	code, err := dev.Start(ctx, req)
	if err != nil {
		return nil, a.interrupted(ctx, err)
	}
	opened := !noBrowser && openBrowser(code.VerificationURLComplete)
	a.showCode(ep, code, opened)

	cancel := func() error {
		// ctx may be over (Ctrl+C)
		c, stop := context.WithTimeout(context.WithoutCancel(ctx), deviceFarewell)
		defer stop()
		return dev.Cancel(c, code.DeviceCode)
	}
	grant, err := a.waitGrant(ctx, dev, code)
	if err != nil {
		switch platform.AsError(err).Code {
		case "access_denied", "expired_token", "already_used":
		default: // Ctrl+C, no network...: nobody should approve it now
			_ = cancel()
		}
		return nil, a.interrupted(ctx, err)
	}
	path, err := storeKey(ep.Domain, credentials.Key{APIKey: grant.APIKey, APISecret: grant.APISecret, ProjectID: grant.Project.ID})
	if err != nil {
		e := platform.Errorf("credentials_error", "fix the file or its directory and run the command again", "the key could not be stored, so it was deleted: %v", err)
		if cancel() != nil {
			e = platform.Errorf("credentials_error", fmt.Sprintf("delete the key %q in the console > project > API keys, fix the file or its directory and run the command again", printable(grant.KeyName)), "the key could not be stored: %v", err)
		}
		return nil, e
	}
	// From here on it is done. Without the ack the platform only forgets the
	// request a bit later.
	done, stop := context.WithTimeout(context.WithoutCancel(ctx), deviceFarewell)
	defer stop()
	_ = dev.Ack(done, code.DeviceCode)

	a.checkKey(ctx, ep, grant)
	if os.Getenv("HOLA_API_KEY") != "" || os.Getenv("HOLA_API_SECRET") != "" {
		a.warnf("HOLA_API_KEY/HOLA_API_SECRET are set and win over the stored key: unset them to use it")
	}
	return &authorized{ProjectID: grant.Project.ID, ProjectName: printable(grant.Project.Name), Host: printable(grant.Project.Host),
		KeyName: printable(grant.KeyName), Path: path}, nil
}

func storeKey(domain string, k credentials.Key) (string, error) {
	f, err := credentials.Load()
	if err != nil {
		return "", err
	}
	f.Set(domain, k)
	if err := f.Save(); err != nil {
		return "", err
	}
	return credentials.Path()
}

// checkKey warns when the new key does not work (it may need a moment to
// reach every server of the platform).
func (a *App) checkKey(ctx context.Context, ep platform.Endpoint, grant *platform.DeviceGrant) {
	c := deploy.NewClient(ep, platform.Credentials{APIKey: grant.APIKey, APISecret: grant.APISecret})
	var err error
	for i := 0; i < 4; i++ {
		if i > 0 && !sleep(ctx, deviceKeySettle) {
			return
		}
		cctx, stop := context.WithTimeout(ctx, 10*time.Second)
		_, err = c.Me(cctx)
		stop()
		if err == nil {
			return
		}
	}
	a.warnf("the key is stored but could not be checked: %v (try `hola whoami`)", platform.AsError(err))
}

// interrupted turns the error of a cancelled context into "interrupted".
func (a *App) interrupted(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return platform.Errorf("interrupted", "", "canceled: this terminal got no access")
	}
	return err
}

func (a *App) showCode(ep platform.Endpoint, code *platform.DeviceCode, opened bool) {
	if a.json {
		a.event("authorize", map[string]any{
			"domain": ep.Domain, "verification_url": code.VerificationURL, "verification_url_complete": code.VerificationURLComplete,
			"user_code": code.UserCode, "expires_in": code.ExpiresIn, "browser_opened": opened,
		})
		return
	}
	w := a.Stderr
	if opened {
		fmt.Fprintf(w, "Your browser is opening this page to authorize this terminal on %s:\n\n", ep.Domain)
	} else {
		fmt.Fprintf(w, "To authorize this terminal on %s, open this page in any browser:\n\n", ep.Domain)
	}
	fmt.Fprintf(w, "  %s\n\nIt must show this code:\n\n  %s\n\n", code.VerificationURLComplete, code.UserCode)
	fmt.Fprintf(w, "Waiting for the authorization (%d min, Ctrl+C cancels)...\n", (code.ExpiresIn+59)/60)
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// waitGrant polls until the person answers or the request expires. A network
// cut is waited out: asking again after a lost answer gives the same key.
func (a *App) waitGrant(ctx context.Context, dev *platform.DeviceClient, code *platform.DeviceCode) (*platform.DeviceGrant, error) {
	interval := time.Duration(code.Interval) * devicePollUnit
	deadline := time.Now().Add(time.Duration(code.ExpiresIn)*devicePollUnit + deviceGrace)
	pause := interval
	offline := false
	for {
		if !sleep(ctx, pause) {
			return nil, ctx.Err()
		}
		grant, err := dev.Poll(ctx, code.DeviceCode)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		pause = interval
		e := platform.AsError(err)
		switch {
		case err == nil:
			if offline {
				offline = false
				a.note("the platform answers again")
			}
			if grant.Status == "approved" {
				return grant, nil
			}
		case e.Status == 429:
			interval += interval
			interval = min(interval, max(deviceMaxPause, time.Duration(code.Interval)*devicePollUnit))
			pause = interval
		case e.Code == "network_error" || e.Code == "dns_error" || e.Status >= 500:
			if !offline {
				offline = true
				a.note("the platform does not answer (" + e.Message + "); retrying")
			}
		case e.Code == "access_denied":
			return nil, platform.Errorf("access_denied", "", "%s", e.Message)
		case e.Code == "expired_token", e.Code == "already_used":
			return nil, platform.Errorf(e.Code, "run the command again and approve it within a few minutes", "%s", e.Message)
		default:
			return nil, err
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			return nil, platform.Errorf("expired_token", "run the command again and approve it within a few minutes", "nobody authorized this terminal in time")
		}
	}
}

// note tells something about the wait without ending it.
func (a *App) note(text string) {
	if a.json {
		a.event("notice", map[string]any{"message": text})
		return
	}
	fmt.Fprintln(a.Stderr, text)
}

// event writes one JSON line {"event": name, ...}.
func (a *App) event(name string, fields map[string]any) {
	fields["event"] = name
	b, _ := jsonLine(fields)
	_, _ = a.Stdout.Write(b)
}

// finish reports the error of a command that writes events: in --json mode as
// one more line, {"event":"error","code","message","hint"}.
func (a *App) finish(err error) error {
	if err == nil || !a.json {
		return err
	}
	e := platform.AsError(err)
	fields := map[string]any{"code": e.Code, "message": e.Error()}
	if e.Hint != "" {
		fields["hint"] = e.Hint
	}
	a.event("error", fields)
	return exitError{exitCode(e)}
}

// printable drops control and invisible characters of a text that comes from
// the platform: it must not drive the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
}

// unattended: nobody is there to approve anything.
func unattended() bool {
	v := strings.ToLower(os.Getenv("CI"))
	return v != "" && v != "0" && v != "false"
}

const projectsUsage = `Usage:
  hola projects create <name> [--domain d] [--no-browser]   create a project and store an API key of it

A project is created by a person: the command shows a page and a code, the
person approves in the browser (and can change the name there), and the API
key of the new project is stored like with hola login. It becomes the default
key of the domain. With --json: one event per line (authorize, created, error).
`

func (a *App) cmdProjects(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("projects", &c)
	domain := fs.String("domain", "", "platform domain (default: environment of hola.yaml, $HOLA_DOMAIN or hola.cloud)")
	noBrowser := fs.Bool("no-browser", false, "only print the URL")
	fs.Usage = func() { fmt.Fprint(a.Stderr, projectsUsage) }
	// flags may come before or after the subcommand and the name
	var pos []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return err
			}
			return platform.Errorf("usage", "run `hola projects -h`", "%v", err)
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	a.json = a.json || c.json
	if len(pos) == 0 || pos[0] != "create" {
		return platform.Errorf("usage", "run `hola projects -h`", "the subcommand is: create <name>")
	}
	if len(pos) != 2 || strings.TrimSpace(pos[1]) == "" {
		return platform.Errorf("usage", "quote a name with spaces: hola projects create \"My shop\"", "hola projects create takes one name")
	}
	if unattended() {
		return a.finish(platform.Errorf("person_required", "run it in your terminal, or create the project in the console", "a project is created by a person in the browser, and this is a CI environment"))
	}
	ep, env, envProject := a.endpointFor(&c, *domain)
	res, err := a.authorize(ctx, ep, platform.DeviceRequest{Action: "create_project", ProjectName: strings.TrimSpace(pos[1])}, *noBrowser)
	if err != nil {
		return a.finish(err)
	}
	if a.json {
		a.event("created", res.fields(ep.Domain))
		return nil
	}
	a.printf("Created project %s (%s)\n", res.ProjectName, res.ProjectID)
	if res.Host != "" {
		a.printf("Host: %s\n", res.Host)
	}
	a.printf("API key %q stored in %s: it is now the default for %s\n", res.KeyName, res.Path, ep.Domain)
	if env != "" && envProject != "" {
		a.warnf("the environment %s of hola.yaml is %s, not the new project: change its project_id to deploy there", env, envProject)
	}
	return nil
}
