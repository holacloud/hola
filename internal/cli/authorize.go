package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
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
	deviceKeyRetry  = 3 * time.Second // between checks of a key without network
)

// authorized is the project a person gave access to; its key is stored.
type authorized struct {
	platform.DeviceProject
	KeyName string // empty when reused
	Reused  bool   // this machine already had a working key
	Path    string // credentials file
	Folder  string // associated folder, if any
}

func (r *authorized) fields(domain string) map[string]any {
	out := map[string]any{"domain": domain, "project_id": r.ID, "reused": r.Reused, "path": r.Path}
	for k, v := range map[string]string{"project_name": r.Name, "host": r.Host, "key_name": r.KeyName, "folder": r.Folder} {
		if v != "" {
			out[k] = v
		}
	}
	return out
}

// authorization is what authorize asks for.
type authorization struct {
	platform.DeviceRequest
	noBrowser bool
	// newKey creates a key even if this machine has one that works, which is
	// revoked afterwards.
	newKey bool
	folder folderChoice
}

// authorize asks a person to approve req in their browser, waits, and stores
// an API key of the project they chose: the one this machine already has, if
// it works, else a new one. The key is never printed. With --json it writes
// one event per line; the instructions of the text mode go to stderr.
func (a *App) authorize(ctx context.Context, ep platform.Endpoint, req authorization) (*authorized, error) {
	req.Host, _ = os.Hostname()
	req.OS, req.Version = runtime.GOOS, BuildVersion()
	dev := deploy.NewClient(ep, platform.Credentials{}).Device()

	// Before bothering anybody: the key must have a place to go
	if _, err := credentials.Load(); err != nil {
		return nil, err
	}
	code, err := dev.Start(ctx, req.DeviceRequest)
	if err != nil {
		return nil, a.interrupted(ctx, err)
	}
	opened := !req.noBrowser && openBrowser(code.VerificationURLComplete)
	a.showCode(ep, code, opened)

	// ctx may be over (Ctrl+C) when these are needed
	farewell := func(f func(context.Context, string) error) error {
		c, stop := context.WithTimeout(context.WithoutCancel(ctx), deviceFarewell)
		defer stop()
		return f(c, code.DeviceCode)
	}
	giveUp := func(err error) error {
		switch platform.AsError(err).Code {
		case "access_denied", "expired_token", "already_used":
		default: // Ctrl+C, no network...: nobody should approve it now
			_ = farewell(dev.Cancel)
		}
		return a.interrupted(ctx, err)
	}
	poll := &poller{a: a, code: code, interval: time.Duration(code.Interval) * devicePollUnit,
		deadline: time.Now().Add(time.Duration(code.ExpiresIn)*devicePollUnit + deviceGrace)}
	grant, err := poll.wait(ctx, dev.Poll)
	if err != nil {
		return nil, giveUp(err)
	}
	res := &authorized{DeviceProject: platform.DeviceProject{ID: grant.Project.ID, Name: printable(grant.Project.Name), Host: printable(grant.Project.Host)}}
	res.Folder = req.folder.forProject(ep.Domain, res.ID)

	previous, err := storedKey(ep.Domain, res.ID)
	if err != nil {
		return nil, giveUp(err)
	}
	if previous != nil && !req.newKey {
		// Checked before a new one exists. Without network nobody knows:
		// that is not a reason to create another key
		works, err := a.keyWorks(ctx, ep, previous, 5)
		if err != nil {
			return nil, giveUp(err)
		}
		if works {
			if res.Path, err = storeKey(ep.Domain, *previous, res.Folder); err != nil {
				return nil, giveUp(platform.Errorf("credentials_error", "fix the file or its directory and run the command again", "the login could not be stored: %v", err))
			}
			_ = farewell(dev.Reuse) // without it, the request just expires
			res.Reused = true
			a.warnEnvKey()
			return res, nil
		}
		previous = nil // not valid: nothing to revoke
	}

	poll.interval = 0
	grant, err = poll.wait(ctx, dev.Key)
	if err != nil {
		return nil, giveUp(err)
	}
	key := credentials.Key{APIKey: grant.APIKey, APISecret: grant.APISecret, ProjectID: res.ID, Source: credentials.SourceBrowser}
	res.KeyName = printable(grant.KeyName)
	if res.Path, err = storeKey(ep.Domain, key, res.Folder); err != nil {
		if farewell(dev.Cancel) != nil {
			return nil, platform.Errorf("credentials_error", fmt.Sprintf("delete the key %q in %s, fix the file or its directory and run the command again", res.KeyName, keysPage(ep, res.ID)), "the key could not be stored: %v", err)
		}
		return nil, platform.Errorf("credentials_error", "fix the file or its directory and run the command again", "the key could not be stored, so it was deleted: %v", err)
	}
	// From here on it is done. Without the ack the platform only forgets the
	// request a bit later.
	_ = farewell(dev.Ack)

	a.checkKey(ctx, ep, grant)
	if previous != nil && previous.APIKey != key.APIKey {
		a.retire(ctx, ep, previous)
	}
	a.warnEnvKey()
	return res, nil
}

func (a *App) warnEnvKey() {
	if os.Getenv("HOLA_API_KEY") != "" || os.Getenv("HOLA_API_SECRET") != "" {
		a.warnf("HOLA_API_KEY/HOLA_API_SECRET are set and win over the stored key: unset them to use it")
	}
}

// retire revokes the key that another one has replaced on this machine.
func (a *App) retire(ctx context.Context, ep platform.Endpoint, k *credentials.Key) {
	switch r := a.revoke(ctx, ep, k); r.Status {
	case keyRevoked, keyInactive:
	case keyKept:
		a.warnf("the previous key of %s was not created by hola login, so it is still active: if nothing else uses it, delete it in %s", k.ProjectID, keysPage(ep, k.ProjectID))
	default:
		a.warnf("the previous key of this machine is still active (%s): delete it in %s", r.Reason, keysPage(ep, k.ProjectID))
	}
}

func storedKey(domain, projectID string) (*credentials.Key, error) {
	f, err := credentials.Load()
	if err != nil {
		return nil, err
	}
	return f.Key(domain, projectID), nil
}

// storeKey saves the key as the default of the domain and associates folder,
// if there is one.
func storeKey(domain string, k credentials.Key, folder string) (string, error) {
	f, err := credentials.Load()
	if err != nil {
		return "", err
	}
	f.Set(domain, k)
	if folder != "" && k.ProjectID != "" {
		f.Associate(folder, domain, k.ProjectID)
	}
	if err := f.Save(); err != nil {
		return "", err
	}
	return credentials.Path()
}

// keyWorks asks the platform whether a key is valid for its project. An
// error means that it is not known: no network, a suspended project...
func (a *App) keyWorks(ctx context.Context, ep platform.Endpoint, k *credentials.Key, attempts int) (bool, error) {
	c := deploy.NewClient(ep, platform.Credentials{APIKey: k.APIKey, APISecret: k.APISecret})
	var err error
	for i := 0; i < attempts; i++ {
		if i > 0 && !sleep(ctx, deviceKeyRetry) {
			return false, ctx.Err()
		}
		cctx, stop := context.WithTimeout(ctx, 10*time.Second)
		var me *platform.Me
		me, err = c.Me(cctx)
		stop()
		if err == nil {
			return me.ProjectID == k.ProjectID, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		e := platform.AsError(err)
		if e.Status == 401 {
			return false, nil
		}
		if e.Status != 0 && e.Status < 500 && e.Status != 429 {
			return false, err
		}
	}
	return false, err
}

// keysPage is where a person deletes the keys of a project.
func keysPage(ep platform.Endpoint, projectID string) string {
	return ep.URL("projects") + "/#projects/" + url.PathEscape(projectID) + "/apikeys"
}

// What revoke did with a key.
const (
	keyRevoked  = "revoked"
	keyInactive = "already_inactive" // the platform did not accept it anymore
	keyKept     = "kept"             // not created by hola login: maybe used elsewhere
	keyActive   = "still_active"     // could not be revoked
)

type revocation struct {
	ProjectID string `json:"project_id,omitempty"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	URL       string `json:"url,omitempty"` // where to delete it
}

// revoke deletes from the platform a key that hola login created for this
// machine. Other keys are left alone.
func (a *App) revoke(ctx context.Context, ep platform.Endpoint, k *credentials.Key) revocation {
	r := revocation{ProjectID: k.ProjectID, Status: keyKept}
	if k.Source != credentials.SourceBrowser {
		return r
	}
	cctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	err := deploy.NewClient(ep, platform.Credentials{APIKey: k.APIKey, APISecret: k.APISecret}).RevokeKey(cctx)
	switch {
	case err == nil:
		r.Status = keyRevoked
	case platform.AsError(err).Status == 401:
		r.Status = keyInactive
	default:
		r.Status, r.Reason, r.URL = keyActive, platform.AsError(err).Message, keysPage(ep, k.ProjectID)
	}
	return r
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

// poller repeats a call about a request until the person answers or the
// request expires. A network cut is waited out: every call can be repeated.
type poller struct {
	a        *App
	code     *platform.DeviceCode
	interval time.Duration // before the first call and between calls
	deadline time.Time
	offline  bool
}

func (p *poller) wait(ctx context.Context, call func(context.Context, string) (*platform.DeviceGrant, error)) (*platform.DeviceGrant, error) {
	regular := time.Duration(p.code.Interval) * devicePollUnit
	pause := p.interval
	p.interval = max(p.interval, regular)
	for {
		if pause > 0 && !sleep(ctx, pause) {
			return nil, ctx.Err()
		}
		grant, err := call(ctx, p.code.DeviceCode)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		pause = p.interval
		e := platform.AsError(err)
		switch {
		case err == nil:
			if p.offline {
				p.offline = false
				p.a.note("the platform answers again")
			}
			if grant.Status == "approved" {
				return grant, nil
			}
		case e.Status == 429:
			p.interval = min(2*p.interval, max(deviceMaxPause, regular))
			pause = p.interval
		case e.Code == "network_error" || e.Code == "dns_error" || e.Status >= 500:
			if !p.offline {
				p.offline = true
				p.a.note("the platform does not answer (" + e.Message + "); retrying")
			}
		case e.Code == "access_denied":
			return nil, platform.Errorf("access_denied", "", "%s", printable(e.Message))
		case e.Code == "expired_token", e.Code == "already_used":
			return nil, platform.Errorf(e.Code, "run the command again and approve it within a few minutes", "%s", printable(e.Message))
		default:
			return nil, err
		}
		if time.Now().After(p.deadline) {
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
key of the domain, and this folder is associated with the project. With --json: one event per line (authorize, created, error).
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
	at := a.locate(&c, *domain)
	ep := at.Endpoint
	res, err := a.authorize(ctx, ep, authorization{DeviceRequest: platform.DeviceRequest{Action: "create_project", ProjectName: strings.TrimSpace(pos[1])},
		noBrowser: *noBrowser, folder: at.folder()})
	if err != nil {
		return a.finish(err)
	}
	if a.json {
		a.event("created", res.fields(ep.Domain))
		return nil
	}
	a.printf("Created project %s (%s)\n", res.Name, res.ID)
	if res.Host != "" {
		a.printf("Host: %s\n", res.Host)
	}
	a.printf("API key %q stored in %s: it is now the default for %s\n", res.KeyName, res.Path, ep.Domain)
	a.tellFolder(at, res.ID, res.Folder)
	return nil
}
