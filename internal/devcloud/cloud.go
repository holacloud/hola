package devcloud

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/holacloud/hola/internal/platform"
)

// Options of a local cloud.
type Options struct {
	ProjectDir string // directory of hola.yaml: data in <dir>/.hola/dev
	Project    string // logical name (hola.yaml project): app host <name>.localhost
	PortBase   int
	BinDir     string // --platform-bin
	// Progress gets a line per step (may be nil).
	Progress func(step string)
}

// Cloud is a running local cloud.
type Cloud struct {
	Options
	Layout  Layout
	Ports   Ports
	Secrets *Secrets
	State   *State
	sup     *Supervisor
}

// AppHost is the host of the dev project: <project>.localhost.
func AppHost(project string) string { return Label(project) + "." + Domain }

// Label turns a project name into a DNS label (lowercase letters, digits and
// dashes, at most 63).
func Label(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		ok := r >= 'a' && r <= 'z' || r >= '0' && r <= '9'
		if ok {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 63 {
		s = strings.Trim(s[:63], "-")
	}
	if s == "" {
		s = "app"
	}
	return s
}

// New prepares a local cloud (nothing runs yet).
func New(o Options) (*Cloud, error) {
	if o.PortBase == 0 {
		o.PortBase = DefaultPortBase
	}
	ports, err := NewPorts(o.PortBase)
	if err != nil {
		return nil, err
	}
	c := &Cloud{Options: o, Layout: LayoutFor(o.ProjectDir), Ports: ports}
	c.sup = NewSupervisor(c.Layout)
	return c, nil
}

func (c *Cloud) progress(format string, args ...any) {
	if c.Progress != nil {
		c.Progress(fmt.Sprintf(format, args...))
	}
}

// Exited reports services that end unexpectedly.
func (c *Cloud) Exited() <-chan Exit { return c.sup.Exited }

// Start starts and seeds the platform and writes the state file. On error
// the services already started are stopped.
func (c *Cloud) Start(ctx context.Context) (st *State, err error) {
	if st, err := c.Layout.Running(); err == nil {
		return nil, platform.Errorf("dev_running", "deploy to it with `hola dev --once` or `hola deploy --env dev`, or stop it (Ctrl+C) first",
			"a local cloud already runs for this project (pid %d, %s)", st.PID, st.URL)
	}
	if err := c.Layout.Ensure(); err != nil {
		return nil, err
	}
	c.Layout.RemoveState() // stale
	bins, err := FindBinaries(c.BinDir)
	if err != nil {
		return nil, err
	}
	if err := c.Ports.CheckFree(); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			c.Stop()
		}
	}()

	sec, err := c.Layout.LoadSecrets()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(c.Layout.Data("inceptiondb/system")); errors.Is(err, fs.ErrNotExist) {
		// fresh data: whatever the secrets say was seeded is gone
		sec = &Secrets{Version: 1, Services: map[string]ServiceCreds{}}
	}
	c.Secrets = sec
	save := func() error { return c.Layout.SaveSecrets(sec) }
	if sec.IdentityPrivate == "" {
		if sec.IdentityPrivate, sec.IdentityPublic, err = GenerateIdentityKey(); err != nil {
			return nil, err
		}
		if err := save(); err != nil {
			return nil, err
		}
	}
	if err := ensureSecretsKey(c.Layout.SecretsKeyFile()); err != nil {
		return nil, err
	}
	seed := newSeeder(c.Ports, sec, save)
	idEnv := func(aud string) []string {
		return []string{"HOLA_IDENTITY_KEYS=" + sec.IdentityPublic, "HOLA_IDENTITY_AUDIENCE=" + aud}
	}
	inc := func(svc string) []string {
		cr := sec.Services[svc]
		return []string{"-inception.base", seed.inception(), "-inception.databaseid", cr.DB, "-inception.apikey", cr.Key, "-inception.apisecret", cr.Secret}
	}
	for _, d := range []string{"inceptiondb/system", "inceptiondb/service", "files", "instantlogs"} {
		if err := os.MkdirAll(c.Layout.Data(d), 0o700); err != nil {
			return nil, err
		}
	}
	data := c.Layout.DataDir()

	c.progress("starting inceptiondb-saas on :%d", c.Ports.InceptionDB)
	if err := c.sup.Start(ctx, Service{Name: "inceptiondb-saas", Bin: bins["inceptiondb-saas"], Dir: data,
		Args: []string{"-httpaddr", addr(c.Ports.InceptionDB), "-systemdir", c.Layout.Data("inceptiondb/system"), "-servicedir", c.Layout.Data("inceptiondb/service")},
		Env:  idEnv("inceptiondb." + Domain), Ports: []int{c.Ports.InceptionDB}}); err != nil {
		return nil, err
	}
	if err := retry(ctx, 15*time.Second, func() error { return seed.bootstrapDBs(ctx) }); err != nil {
		return nil, seedError("platform databases", err)
	}

	glue := strconv.Itoa(c.Ports.Glue)
	c.progress("starting glue2 on :%d", c.Ports.Glue)
	// Dev login: -devmode with GLUE_ENV=local, Glue bound to 127.0.0.1 only
	// and every platform host under *.localhost.
	if err := c.sup.Start(ctx, Service{Name: "glue2", Bin: bins["glue2"], Dir: data,
		Args: append([]string{"-addr", addr(c.Ports.Glue), "-devmode", "-proxy.authorigin", "http://auth.localhost.io:" + glue,
			"-showbanner=false", "-admins", `["` + DevUser + `"]`, "-identity.privatekey", sec.IdentityPrivate,
			"-proxy.lambdaserver", "http://" + addr(c.Ports.LambdasSvc),
			"-proxy.filesserver", "http://" + addr(c.Ports.Files), "-proxy.filesaudience", "files." + Domain,
			"-proxy.runserver", "http://" + addr(c.Ports.Run),
			"-logs.eventsurl", "http://" + addr(c.Ports.Logs) + "/v1/ingest/events"}, inc("glue")...),
		// SECRETS_KEYFILE (env, so older glue2 binaries ignore it): project
		// secrets encryption key
		Env: []string{"GLUE_ENV=local", "SECRETS_KEYFILE=" + c.Layout.SecretsKeyFile()}, Ports: []int{c.Ports.Glue}}); err != nil {
		return nil, err
	}
	if err := retry(ctx, 15*time.Second, func() error { return seed.platformRoutes(ctx) }); err != nil {
		return nil, seedError("platform routes", err)
	}
	project := Label(c.Project)
	c.progress("seeding the dev project %s", project)
	if err := retry(ctx, 15*time.Second, func() error { return seed.tenant(ctx, project) }); err != nil {
		return nil, seedError("dev project", err)
	}
	host := AppHost(c.Project)
	hostChanged, err := seed.appHost(ctx, host)
	if err != nil {
		return nil, seedError("app host", err)
	}

	c.progress("starting instantlogs-saas, files and lambdas")
	if err := c.sup.Start(ctx, Service{Name: "instantlogs-saas", Bin: bins["instantlogs-saas"], Dir: data,
		Args: append([]string{"-addr", addr(c.Ports.Logs), "-data", c.Layout.Data("instantlogs")}, inc("logs")...),
		Env:  idEnv("instantlogs." + Domain + ",127.0.0.1"), Ports: []int{c.Ports.Logs}}); err != nil {
		return nil, err
	}
	if err := c.sup.Start(ctx, Service{Name: "files", Bin: bins["files"], Dir: data,
		Args: append([]string{"-addr", addr(c.Ports.Files), "-basedir", c.Layout.Data("files")}, inc("files")...),
		Env:  idEnv("files." + Domain), Ports: []int{c.Ports.Files}}); err != nil {
		return nil, err
	}
	// lambdas: console.log to the project logger and hola.fetch (workload
	// credentials) through Glue with the platform service key; lambdas may
	// fetch *.localhost (ALLOW_LOCAL_FETCH: the platform is on the loopback).
	if err := c.sup.Start(ctx, Service{Name: "lambdas", Bin: bins["lambdas"], Dir: data,
		Args: append([]string{"-addr", addr(c.Ports.Lambdas), "-serviceaddr", addr(c.Ports.LambdasSvc), "-showbanner=false"}, inc("lambdas")...),
		Env: append(idEnv("lambda."+Domain),
			"HOLA_LOGS_URL=http://instantlogs."+Domain+":"+glue+"/v1/ingest/events",
			"HOLA_SERVICE_API_KEY="+sec.ServiceKey.APIKey, "HOLA_SERVICE_API_SECRET="+sec.ServiceKey.APISecret,
			"HOLA_DOMAIN="+Domain, "HOLA_PLATFORM_SCHEME=http", "HOLA_PLATFORM_PORT="+glue, "ALLOW_LOCAL_FETCH=1"),
		Ports: []int{c.Ports.Lambdas, c.Ports.LambdasSvc}}); err != nil {
		return nil, err
	}

	// Glue reloads projects every 2s: wait until the API key works through it
	client := c.Client()
	if err := retry(ctx, 30*time.Second, func() error {
		me, err := client.Me(ctx)
		if err == nil && me.ProjectID != sec.ProjectID {
			err = fmt.Errorf("the dev API key is of %q, not %s", me.ProjectID, sec.ProjectID)
		}
		return err
	}); err != nil {
		return nil, seedError("API key check", err)
	}

	if hostChanged {
		// Glue serves the new host after its next reload of the projects
		select {
		case <-time.After(RouterReload):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	c.State = &State{
		Version: 1, PID: os.Getpid(), StartedAt: time.Now().UTC(), Ports: c.Ports,
		Project: project, ProjectID: sec.ProjectID, Host: host,
		URL: c.Ports.Endpoint().URL(host) + "/",
	}
	if err := c.Layout.SaveState(c.State); err != nil {
		return nil, err
	}
	return c.State, nil
}

// APIKey is the API key of the dev project (after Start).
func (c *Cloud) APIKey() platform.Credentials { return *c.Secrets.APIKey }

// Client is a platform client with the dev API key.
func (c *Cloud) Client() *platform.Client {
	return NewClient(c.Ports.Endpoint(), *c.Secrets.APIKey)
}

// NewClient returns a platform client for the local cloud: it always dials
// the loopback (see LoopbackTransport).
func NewClient(ep platform.Endpoint, creds platform.Credentials) *platform.Client {
	cl := platform.New(ep, creds)
	UseLoopback(cl)
	return cl
}

// UseLoopback makes a client with the default transport dial the loopback.
func UseLoopback(cl *platform.Client) {
	if cl.HTTP == nil {
		cl.HTTP = &http.Client{Timeout: 60 * time.Second}
	}
	if cl.HTTP.Transport != nil {
		return // a test transport
	}
	t := LoopbackTransport()
	cl.HTTP.Transport = t
	if cl.StreamHTTP == nil {
		cl.StreamHTTP = &http.Client{Transport: t}
	}
}

// Stop stops every service and removes the state file.
func (c *Cloud) Stop() {
	c.sup.Stop()
	if c.State != nil {
		if st, err := c.Layout.LoadState(); err == nil && st.PID == c.State.PID {
			c.Layout.RemoveState()
		}
	}
}

func seedError(step string, err error) error {
	var pe *platform.Error
	if errors.As(err, &pe) && pe.Code == "service_failed" {
		return err
	}
	return platform.Errorf("dev_seed_failed", "see the logs in .hola/dev/logs; `rm -rf .hola/dev` starts the local cloud from scratch", "%s: %v", step, err)
}

// retry calls f until it succeeds, ctx ends or timeout passes.
func retry(ctx context.Context, timeout time.Duration, f func() error) error {
	deadline := time.Now().Add(timeout)
	for {
		err := f()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// ensureSecretsKey creates Glue's secrets key (32 random bytes, base64,
// 0600) once; it is kept with the local data.
func ensureSecretsKey(path string) error {
	if _, err := os.Stat(path); err == nil {
		return os.Chmod(path, 0o600)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(key)+"\n"), 0o600)
}
