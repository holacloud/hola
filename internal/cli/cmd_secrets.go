package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"golang.org/x/term"

	"github.com/holacloud/hola/internal/deploy"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/plan"
	"github.com/holacloud/hola/internal/platform"
)

const secretsUsage = `Usage:
  hola secrets set <NAME> [--from-env VAR]   store the value of a secret (stdin, or the variable VAR)
  hola secrets list                          secrets of the project: present or missing (names only)
  hola secrets unset <NAME>                  delete a secret of the project

Secret values never live in hola.yaml, in the plan or in any output. Glue
stores them per project, encrypted, write-only: lambdas read them with
hola.secret("NAME") (within 30 s), containers get them as environment
variables at their next deployment (hola deploy). NAME must be listed in
secrets: of hola.yaml.
Common flags: --json, --env <name>, -m <hola.yaml>.
`

// maxSecretSize is Glue's limit for a value (32 KiB).
const maxSecretSize = 32 << 10

func (a *App) cmdSecrets(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("secrets", &c)
	fromEnv := fs.String("from-env", "", "set: read the value from this environment variable instead of stdin")
	fs.Usage = func() { fmt.Fprint(a.Stderr, secretsUsage) }
	// flags may come before or after the subcommand and its argument
	var pos []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return err
			}
			return platform.Errorf("usage", "run `hola secrets -h`", "%v", err)
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if c.json {
		a.json = true
	}
	if len(pos) == 0 {
		fmt.Fprint(a.Stderr, secretsUsage)
		return platform.Errorf("usage", "run `hola secrets -h`", "missing subcommand: set, list or unset")
	}
	sub, names := pos[0], pos[1:]
	switch sub {
	case "set", "unset":
		if len(names) != 1 {
			return platform.Errorf("usage", "run `hola secrets -h`", "hola secrets %s takes one NAME", sub)
		}
	case "list":
		if len(names) != 0 {
			return platform.Errorf("usage", "run `hola secrets -h`", "hola secrets list takes no arguments")
		}
	default:
		return platform.Errorf("usage", "run `hola secrets -h`", "unknown subcommand %q (set, list, unset)", sub)
	}
	if *fromEnv != "" && sub != "set" {
		return platform.Errorf("usage", "", "--from-env is only for set")
	}

	t, err := a.target(ctx, &c)
	if err != nil {
		return err
	}
	m := t.Manifest
	if t.Selection.Folder != "" && sub != "list" && !a.json {
		fmt.Fprintf(a.Stderr, "Project %s on %s (the project of the folder %s, by hola login)\n", t.ProjectID, t.Endpoint.Domain, printable(t.Selection.Folder))
	}
	switch sub {
	case "set":
		name := names[0]
		if !contains(m.Secrets, name) {
			return platform.Errorf("unknown_secret", "add it to secrets: in hola.yaml first", "%s is not in secrets: (have: %s)", name, strings.Join(m.Secrets, ", "))
		}
		value, err := a.secretValue(name, *fromEnv)
		if err != nil {
			return err
		}
		return a.secretsSet(ctx, t, name, value)
	case "unset":
		return a.secretsUnset(ctx, t, names[0])
	}
	return a.secretsList(ctx, t)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// secretValue reads the value: from an environment variable, from the
// terminal without echo, or from stdin (one trailing newline removed).
func (a *App) secretValue(name, fromEnv string) (string, error) {
	var value string
	switch {
	case fromEnv != "":
		v, ok := os.LookupEnv(fromEnv)
		if !ok {
			return "", platform.Errorf("usage", "export it first, or pipe the value to stdin", "environment variable %s is not set", fromEnv)
		}
		value = v
	case a.TTY && a.Stdin == os.Stdin:
		fmt.Fprintf(a.Stderr, "Value of %s (not echoed): ", name)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(a.Stderr)
		if err != nil {
			return "", err
		}
		value = string(b)
	default:
		b, err := io.ReadAll(io.LimitReader(a.Stdin, maxSecretSize+1))
		if err != nil {
			return "", err
		}
		if len(b) > maxSecretSize {
			return "", platform.Errorf("usage", "", "the value is larger than %d bytes", maxSecretSize)
		}
		b = bytes.TrimSuffix(b, []byte("\n"))
		b = bytes.TrimSuffix(b, []byte("\r"))
		value = string(b)
	}
	if value == "" {
		return "", platform.Errorf("usage", "pipe the value: printf %s \"$VALUE\" | hola secrets set NAME, or use --from-env VAR", "empty value for %s", name)
	}
	if strings.ContainsRune(value, 0) {
		return "", platform.Errorf("usage", "", "the value of %s contains a NUL character", name)
	}
	return value, nil
}

func (a *App) secretsSet(ctx context.Context, t *deploy.Target, name, value string) error {
	if err := t.Client.SetProjectSecret(ctx, t.ProjectID, name, value); err != nil {
		return secretsError(err)
	}
	if a.json {
		a.emitJSON(map[string]any{"secret": name, "project_id": t.ProjectID, "stored": true})
		return nil
	}
	a.printf("Stored %s in project %s. Lambdas read it with hola.secret(%q); containers get it at the next hola deploy.\n", name, t.ProjectID, name)
	return nil
}

func (a *App) secretsUnset(ctx context.Context, t *deploy.Target, name string) error {
	err := t.Client.DeleteProjectSecret(ctx, t.ProjectID, name)
	deleted := err == nil
	if platform.IsStatus(err, 404) && platform.AsError(err).Code == "secret_not_found" {
		err = nil
	}
	if err != nil {
		return secretsError(err)
	}
	if a.json {
		a.emitJSON(map[string]any{"secret": name, "project_id": t.ProjectID, "deleted": deleted})
		return nil
	}
	if !deleted {
		a.printf("%s is not stored in project %s.\n", name, t.ProjectID)
		return nil
	}
	a.printf("Deleted %s from project %s. hola deploy restarts the containers without it.\n", name, t.ProjectID)
	return nil
}

// secretsError explains the errors of an old Glue without project secrets.
func secretsError(err error) error {
	e := platform.AsError(err)
	if (e.Status == 404 || e.Status == 405) && e.Code != "secret_not_found" && e.Code != "project_not_found" {
		return &platform.Error{Code: "secrets_unavailable", Message: "the platform has no project secrets: " + e.Message,
			Hint: "update Glue (projects API /v0/projects/{id}/secrets)", Status: e.Status, Service: e.Service, Request: e.Request}
	}
	return err
}

type secretStatus struct {
	Name      string `json:"name"`
	Declared  bool   `json:"declared"`
	Status    string `json:"status"` // present | missing
	UpdatedAt string `json:"updated_at,omitempty"`
	// Legacy lists the containers that still hold a per-service secret in
	// run with this name (it overrides the project secret).
	Legacy []string `json:"legacy_containers,omitempty"`
}

func (a *App) secretsList(ctx context.Context, t *deploy.Target) error {
	pc, err := t.Client.GetProjectConfig(ctx, t.ProjectID)
	if err != nil {
		return secretsError(err)
	}
	byName := map[string]*secretStatus{}
	get := func(name string) *secretStatus {
		s := byName[name]
		if s == nil {
			s = &secretStatus{Name: name, Declared: contains(t.Manifest.Secrets, name), Status: "missing"}
			byName[name] = s
		}
		return s
	}
	for _, name := range t.Manifest.Secrets {
		get(name)
	}
	for name, info := range pc.Secrets {
		s := get(name)
		s.Status = "present"
		if !info.UpdatedAt.IsZero() {
			s.UpdatedAt = info.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z")
		}
	}
	// legacy per-container secrets in run (names only)
	for _, ct := range t.Manifest.Containers {
		svc, err := t.Client.GetRunService(ctx, plan.Repository(t.ProjectID, ct.Name))
		if err != nil {
			continue // run unreachable or no service: nothing legacy to show
		}
		for _, name := range svc.SecretEnv {
			s := get(name)
			s.Legacy = append(s.Legacy, ct.Name)
			if s.Status == "missing" && !contains(t.Manifest.Secrets, name) {
				s.Status = "legacy"
			}
		}
	}
	names := manifest.SortedKeys(byName)
	out := make([]*secretStatus, 0, len(names))
	for _, n := range names {
		out = append(out, byName[n])
	}
	if a.json {
		a.emitJSON(map[string]any{"env": t.Env, "project_id": t.ProjectID, "secrets": out})
		return nil
	}
	if len(out) == 0 {
		a.printf("No secrets in project %s.\n", t.ProjectID)
		return nil
	}
	for _, s := range out {
		note := ""
		if !s.Declared {
			note = "  (not in secrets: of hola.yaml; hola deploy --prune deletes it)"
		}
		if len(s.Legacy) > 0 {
			note += "  (legacy copy in run for " + strings.Join(s.Legacy, ", ") + ": it overrides the project secret; hola deploy --prune deletes it)"
		}
		when := ""
		if s.UpdatedAt != "" {
			when = "  " + s.UpdatedAt
		}
		a.printf("  %-24s %s%s%s\n", s.Name, s.Status, when, note)
	}
	return nil
}

func sortedStrings(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
