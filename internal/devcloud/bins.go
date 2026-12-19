package devcloud

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/holacloud/hola/internal/platform"
)

// Binary is a platform service binary and where its source lives in a
// checkout of the platform (HOLA_SRC/<Repo>, `go build <Pkg>`).
type Binary struct {
	Name string
	Repo string
	Pkg  string
}

// Binaries of the local cloud (the names of the e2e harness).
var Binaries = []Binary{
	{Name: "glue2", Repo: "glue2", Pkg: "./cmd/glue2"},
	{Name: "inceptiondb-saas", Repo: "inceptiondb-saas", Pkg: "./cmd/inceptiondb"},
	{Name: "instantlogs-saas", Repo: "instantlogs-saas", Pkg: "./cmd/instantlogsd"},
	{Name: "lambdas", Repo: "lambdas", Pkg: "./cmd/lambdas"},
	{Name: "files", Repo: "files", Pkg: "./cmd/files"},
}

// DefaultBinDir is where `hola dev install` puts the binaries:
// $XDG_DATA_HOME/hola/bin or ~/.local/share/hola/bin.
func DefaultBinDir() string {
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "hola", "bin")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "hola", "bin")
}

// FindBinaries looks every binary up in dir (--platform-bin), else
// $HOLA_DEV_BIN, else DefaultBinDir, else PATH. A directory given
// explicitly must hold all of them.
func FindBinaries(dir string) (map[string]string, error) {
	var dirs []string
	explicit := dir
	if explicit == "" {
		explicit = os.Getenv("HOLA_DEV_BIN")
	}
	if explicit != "" {
		dirs = []string{explicit}
	} else if d := DefaultBinDir(); d != "" {
		dirs = []string{d}
	}
	found := map[string]string{}
	var missing []string
	for _, b := range Binaries {
		path := ""
		for _, d := range dirs {
			p := filepath.Join(d, b.Name)
			if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				path = p
				break
			}
		}
		if path == "" && explicit == "" {
			if p, err := exec.LookPath(b.Name); err == nil {
				path = p
			}
		}
		if path == "" {
			missing = append(missing, b.Name)
			continue
		}
		found[b.Name] = path
	}
	if len(missing) > 0 {
		where := "--platform-bin, $HOLA_DEV_BIN, " + DefaultBinDir() + " or PATH"
		if explicit != "" {
			where = explicit
		}
		return nil, platform.Errorf("platform_binaries_missing",
			"build them with `HOLA_SRC=<dir with the platform repos> hola dev install`, or pass --platform-bin <dir>",
			"platform binaries not found in %s: %s", where, strings.Join(missing, ", "))
	}
	return found, nil
}

// Install builds the binaries from a checkout of the platform repos (src
// holds glue2/, inceptiondb-saas/...) into dest, with `go build` in each
// repo (CGO_ENABLED=0, the repos' own modules and vendor dirs). progress
// gets one line per binary.
func Install(ctx context.Context, src, dest string, progress func(name, path string)) error {
	if src == "" {
		return platform.Errorf("usage", "set HOLA_SRC (or --src) to the directory with glue2/, inceptiondb-saas/, instantlogs-saas/, lambdas/ and files/", "no platform source directory")
	}
	if _, err := exec.LookPath("go"); err != nil {
		return platform.Errorf("go_not_found", "install Go (https://go.dev/dl)", "go is not in PATH")
	}
	for _, b := range Binaries {
		if st, err := os.Stat(filepath.Join(src, b.Repo, "go.mod")); err != nil || st.IsDir() {
			return platform.Errorf("usage", "HOLA_SRC must hold a checkout of every platform repo", "%s is not a Go module", filepath.Join(src, b.Repo))
		}
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	for _, b := range Binaries {
		out := filepath.Join(abs, b.Name)
		cmd := exec.CommandContext(ctx, "go", "build", "-o", out, b.Pkg)
		cmd.Dir = filepath.Join(src, b.Repo)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if msg, err := cmd.CombinedOutput(); err != nil {
			return platform.Errorf("build_failed", "fix the checkout of "+b.Repo, "go build %s in %s: %v\n%s", b.Pkg, cmd.Dir, err, strings.TrimSpace(string(msg)))
		}
		if progress != nil {
			progress(b.Name, out)
		}
	}
	return nil
}

// BinariesHelp explains how to get the binaries.
func BinariesHelp() string {
	return fmt.Sprintf("hola dev needs %s; `HOLA_SRC=<platform checkout> hola dev install` builds them into %s", binaryNames(), DefaultBinDir())
}

func binaryNames() string {
	var n []string
	for _, b := range Binaries {
		n = append(n, b.Name)
	}
	return strings.Join(n, ", ")
}
