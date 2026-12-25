// Package cli implements the hola commands.
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/jscheck"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// Version is set at build time (-ldflags "-X github.com/holacloud/hola/internal/cli.Version=...").
var Version = "dev"

// Exit codes.
const (
	ExitOK           = 0
	ExitError        = 1 // platform or unexpected error
	ExitUsage        = 2 // bad flags, invalid manifest
	ExitAuth         = 3 // missing/invalid credentials, wrong project
	ExitConfirm      = 4 // confirmation needed (use --yes)
	ExitNetwork      = 5 // platform not reachable
	ExitPlanChanges  = 10
	ExitCanceled     = 130 // Ctrl+C
	exitCodeNotFound = ExitError
)

// App is one invocation of the CLI.
type App struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// TTY tells whether the user can answer prompts (stdin and stdout are
	// terminals).
	TTY bool

	json bool
}

// Main runs the CLI with the process stdio and returns the exit code.
func Main(args []string) int {
	tty := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	a := &App{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, TTY: tty}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return a.Run(ctx, args)
}

type command struct {
	name    string
	summary string
	run     func(a *App, ctx context.Context, args []string) error
}

func commands() []command {
	return []command{
		{"init", "write a minimal hola.yaml", (*App).cmdInit},
		{"validate", "check hola.yaml and the files it points to", (*App).cmdValidate},
		{"login", "authorize this terminal in the browser, or store an API key", (*App).cmdLogin},
		{"logout", "remove stored API keys", (*App).cmdLogout},
		{"whoami", "show the project of the API key", (*App).cmdWhoami},
		{"projects", "create a project (approved in the browser)", (*App).cmdProjects},
		{"plan", "show what deploy would change", (*App).cmdPlan},
		{"deploy", "apply hola.yaml to an environment", (*App).cmdDeploy},
		{"logs", "show the logs of the project", (*App).cmdLogs},
		{"pull", "export the project into hola.yaml and files", (*App).cmdPull},
		{"secrets", "store, list or delete the secrets of the project", (*App).cmdSecrets},
		{"open", "print the URL of the project", (*App).cmdOpen},
		{"dev", "run a local hola.cloud and redeploy on changes", (*App).cmdDev},
		{"mcp", "run the MCP server for AI agents (stdio)", (*App).cmdMcp},
		{"docs", "print the guide for AI agents", (*App).cmdDocs},
		{"version", "print the version", (*App).cmdVersion},
	}
}

func (a *App) usage() string {
	var b strings.Builder
	b.WriteString("hola: hola.cloud projects as code\n\nUsage: hola <command> [flags]\n\nCommands:\n")
	for _, c := range commands() {
		fmt.Fprintf(&b, "  %-9s %s\n", c.name, c.summary)
	}
	b.WriteString("\nCommon flags: --json (machine output), --env <name>, -m <hola.yaml>\nRun `hola <command> -h` for the flags of a command.\n")
	return b.String()
}

// Run executes args (without the program name).
func (a *App) Run(ctx context.Context, args []string) int {
	// global flags may come before the command
	var pre []string
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		f := args[0]
		pre = append(pre, f)
		args = args[1:]
		switch strings.TrimLeft(f, "-") {
		case "env", "m", "manifest":
			if len(args) > 0 {
				pre = append(pre, args[0])
				args = args[1:]
			}
		}
	}
	for _, f := range pre {
		if f == "--json" || f == "-json" {
			a.json = true
		}
		if f == "-h" || f == "--help" || f == "-help" {
			fmt.Fprint(a.Stdout, a.usage())
			return ExitOK
		}
		if f == "--version" || f == "-version" {
			args = []string{"version"}
		}
	}
	if len(args) == 1 && args[0] == "version" {
		kept := pre[:0:0]
		for _, f := range pre {
			if f != "--version" && f != "-version" {
				kept = append(kept, f)
			}
		}
		pre = kept
	}
	for _, f := range args {
		if f == "--json" || f == "-json" || f == "--json=true" {
			a.json = true
		}
	}
	if len(args) == 0 {
		fmt.Fprint(a.Stderr, a.usage())
		return a.fail(platform.Errorf("usage", "run `hola -h`", "missing command"))
	}
	name, rest := args[0], append(pre, args[1:]...)
	if name == "help" {
		fmt.Fprint(a.Stdout, a.usage())
		return ExitOK
	}
	for _, c := range commands() {
		if c.name == name {
			err := c.run(a, ctx, rest)
			if errors.Is(err, flag.ErrHelp) {
				return ExitOK
			}
			if err != nil {
				return a.fail(err)
			}
			return ExitOK
		}
	}
	return a.fail(platform.Errorf("usage", "run `hola -h` to list the commands", "unknown command %q", name))
}

// exitError carries an exit code without message (already reported).
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit %d", e.code) }

func exitCode(e *platform.Error) int {
	switch e.Code {
	case "usage", "invalid_manifest", "invalid_template", "unknown_env", "manifest_not_found", "file_exists", "unknown_secret", "no_containers", "missing_secrets", "plan_limit":
		return ExitUsage
	case "missing_credentials", "unauthenticated", "project_mismatch", "project_required", "forbidden",
		"access_denied", "expired_token", "already_used", "person_required", "device_login_unavailable":
		return ExitAuth
	case "confirmation_required", "app_mismatch":
		return ExitConfirm
	case "interrupted":
		return ExitCanceled
	case "network_error", "dns_error", "dev_not_running":
		return ExitNetwork
	}
	return ExitError
}

func (a *App) fail(err error) int {
	var ee exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	e := platform.AsError(err)
	if a.json {
		a.emitJSON(e)
	} else {
		fmt.Fprintf(a.Stderr, "error: %s\n", e.Error())
		if e.Hint != "" {
			fmt.Fprintf(a.Stderr, "hint: %s\n", e.Hint)
		}
	}
	return exitCode(e)
}

func (a *App) emitJSON(v any) {
	enc := json.NewEncoder(a.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func (a *App) printf(format string, args ...any) {
	fmt.Fprintf(a.Stdout, format, args...)
}

func (a *App) warnf(format string, args ...any) {
	fmt.Fprintf(a.Stderr, "warning: "+format+"\n", args...)
}

// flags returns a FlagSet with the common flags.
type common struct {
	json     bool
	env      string
	manifest string
}

func (a *App) flags(name string, c *common) *flag.FlagSet {
	fs := flag.NewFlagSet("hola "+name, flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fs.BoolVar(&c.json, "json", false, "machine readable output")
	fs.StringVar(&c.env, "env", "", "environment of hola.yaml (default $HOLA_ENV or the only one)")
	fs.StringVar(&c.manifest, "m", manifest.DefaultFile, "manifest file")
	fs.StringVar(&c.manifest, "manifest", manifest.DefaultFile, "manifest file")
	return fs
}

func (a *App) parse(fs *flag.FlagSet, c *common, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return platform.Errorf("usage", "run `"+fs.Name()+" -h`", "%v", err)
	}
	if fs.NArg() > 0 {
		return platform.Errorf("usage", "run `"+fs.Name()+" -h`", "unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if c.json {
		a.json = true
	}
	return nil
}

// loadManifest reads and validates the manifest.
func (a *App) loadManifest(path string) (*manifest.Manifest, error) {
	return a.loadManifestFor(path, "")
}

// loadManifestFor reads and validates the manifest for environment env.
// For the implicit dev environment (the local cloud) the environments of
// the manifest are not checked: `hola init && hola dev` works before the
// project exists on hola.cloud.
func (a *App) loadManifestFor(path, env string) (*manifest.Manifest, error) {
	m, err := manifest.Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, platform.Errorf("manifest_not_found", "run `hola init` or pass -m <file>", "%s not found", path)
	}
	if err != nil {
		return nil, platform.Errorf("invalid_manifest", "run `hola validate`", "%v", err)
	}
	check := m
	if deploy.IsDevEnv(m, env) {
		dev := *m
		dev.Environments = map[string]manifest.Environment{"dev": {ProjectID: "project-dev"}}
		check = &dev
	}
	errs := check.Validate()
	if len(errs) == 0 {
		errs = jscheck.Lambdas(m)
	}
	if len(errs) > 0 {
		msg := errs[0]
		if len(errs) > 1 {
			msg = fmt.Sprintf("%s (and %d more)", errs[0], len(errs)-1)
		}
		return nil, platform.Errorf("invalid_manifest", "run `hola validate` to list every problem", "%s", msg)
	}
	if !a.json {
		for _, w := range m.Warnings {
			a.warnf("%s", w)
		}
	}
	return m, nil
}

// confirm asks a yes/no question on the terminal.
func (a *App) confirm(question string) bool {
	fmt.Fprintf(a.Stderr, "%s [y/N] ", question)
	line, _ := bufio.NewReader(a.Stdin).ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "y" || line == "yes"
}

func (a *App) cmdVersion(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("version", &c)
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	if a.json {
		a.emitJSON(map[string]string{"version": BuildVersion()})
		return nil
	}
	a.printf("hola %s\n", BuildVersion())
	return nil
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
