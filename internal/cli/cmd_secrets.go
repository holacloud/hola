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
  hola secrets list                          secrets of hola.yaml: present or missing per container
  hola secrets unset <NAME>                  delete a secret from every container of hola.yaml

Secret values never live in hola.yaml, in the plan or in any output: run
stores them per container (they are injected as environment variables at
the next deployment). NAME must be listed in secrets: of hola.yaml.
Common flags: --json, --env <name>, -m <hola.yaml>.
`

const maxSecretSize = 64 << 10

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
	if len(m.Containers) == 0 {
		return platform.Errorf("no_containers", "add containers to hola.yaml: lambdas have no environment, so secrets are only for containers", "hola.yaml has no containers")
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
	var done []string
	for _, ct := range t.Manifest.Containers {
		repo := plan.Repository(t.ProjectID, ct.Name)
		if _, err := t.Client.GetRunService(ctx, repo); platform.IsStatus(err, 404) {
			// the service is created empty; hola deploy pushes its image
			if err := t.Client.CreateRunService(ctx, repo); err != nil && !platform.IsStatus(err, 409) {
				return err
			}
		} else if err != nil {
			return err
		}
		if err := t.Client.SetRunSecrets(ctx, repo, map[string]string{name: value}); err != nil {
			return err
		}
		done = append(done, ct.Name)
	}
	if a.json {
		a.emitJSON(map[string]any{"secret": name, "containers": done, "stored": true})
		return nil
	}
	a.printf("Stored %s for %s. hola deploy restarts the containers with it.\n", name, strings.Join(done, ", "))
	return nil
}

func (a *App) secretsUnset(ctx context.Context, t *deploy.Target, name string) error {
	var done []string
	for _, ct := range t.Manifest.Containers {
		repo := plan.Repository(t.ProjectID, ct.Name)
		svc, err := t.Client.GetRunService(ctx, repo)
		if platform.IsStatus(err, 404) {
			continue
		}
		if err != nil {
			return err
		}
		if !contains(svc.SecretEnv, name) {
			continue
		}
		if err := t.Client.DeleteRunSecret(ctx, repo, name); err != nil {
			return err
		}
		done = append(done, ct.Name)
	}
	if done == nil {
		done = []string{}
	}
	if a.json {
		a.emitJSON(map[string]any{"secret": name, "containers": done, "deleted": len(done) > 0})
		return nil
	}
	if len(done) == 0 {
		a.printf("%s is not stored in any container.\n", name)
		return nil
	}
	a.printf("Deleted %s from %s. hola deploy restarts the containers without it.\n", name, strings.Join(done, ", "))
	return nil
}

type secretStatus struct {
	Name       string            `json:"name"`
	Declared   bool              `json:"declared"`
	Containers map[string]string `json:"containers"` // container -> present | missing
}

func (a *App) secretsList(ctx context.Context, t *deploy.Target) error {
	byName := map[string]*secretStatus{}
	get := func(name string) *secretStatus {
		s := byName[name]
		if s == nil {
			s = &secretStatus{Name: name, Declared: contains(t.Manifest.Secrets, name), Containers: map[string]string{}}
			byName[name] = s
		}
		return s
	}
	for _, name := range t.Manifest.Secrets {
		get(name)
	}
	for _, ct := range t.Manifest.Containers {
		repo := plan.Repository(t.ProjectID, ct.Name)
		var present []string
		svc, err := t.Client.GetRunService(ctx, repo)
		if err != nil && !platform.IsStatus(err, 404) {
			return err
		}
		if err == nil {
			present = svc.SecretEnv
		}
		for _, name := range t.Manifest.Secrets {
			st := "missing"
			if contains(present, name) {
				st = "present"
			}
			get(name).Containers[ct.Name] = st
		}
		for _, name := range present {
			get(name).Containers[ct.Name] = "present"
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
	for _, s := range out {
		var parts []string
		for _, c := range sortedStrings(s.Containers) {
			parts = append(parts, c+": "+s.Containers[c])
		}
		note := ""
		if !s.Declared {
			note = "  (not in secrets: of hola.yaml; hola deploy --prune deletes it)"
		}
		a.printf("  %-24s %s%s\n", s.Name, strings.Join(parts, ", "), note)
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
