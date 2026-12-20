// Package devcloud runs a local hola.cloud for the project of the current
// directory (`hola dev`): it starts the platform services (Glue,
// inceptiondb-saas, instantlogs-saas, lambdas, files) on loopback ports,
// seeds a dev project with an API key and keeps its state in .hola/dev.
//
// It reproduces the e2e harness of the platform (e2e/up.sh, seed-*.sh) in Go.
package devcloud

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/holacloud/hola/internal/platform"
)

// Env is the implicit environment of the local cloud.
const Env = "dev"

// Domain of the local cloud: *.localhost resolves to the loopback.
const Domain = "localhost"

// DefaultPortBase is the first port of the local cloud. The 19xxx range is
// the shared e2e platform: never use it.
const DefaultPortBase = 18000

// PortSpan is how many ports a local cloud reserves from its base.
const PortSpan = 10

// Ports of the services (all on 127.0.0.1).
type Ports struct {
	Base        int `json:"base"`
	Glue        int `json:"glue"`
	InceptionDB int `json:"inceptiondb"`
	Files       int `json:"files"`
	Lambdas     int `json:"lambdas"`
	LambdasSvc  int `json:"lambdas_service"`
	Logs        int `json:"instantlogs"`
	Run         int `json:"run"` // reserved: Glue's run gateway (nothing listens)
}

// NewPorts lays out the ports from base. The range must stay out of the
// e2e platform (19000-19999) and of the privileged ports.
func NewPorts(base int) (Ports, error) {
	if base < 1024 || base+PortSpan > 65535 {
		return Ports{}, platform.Errorf("usage", "use a base between 1024 and 65525, e.g. --port-base 18000", "invalid port base %d", base)
	}
	if base+PortSpan > 19000 && base < 20000 {
		return Ports{}, platform.Errorf("usage", "the 19xxx range is the shared e2e platform: use e.g. --port-base 18000", "port base %d overlaps 19000-19999", base)
	}
	return Ports{
		Base: base, Glue: base, InceptionDB: base + 1, Files: base + 2,
		Lambdas: base + 3, LambdasSvc: base + 4, Logs: base + 5, Run: base + 6,
	}, nil
}

// Listening returns the ports that must be free before starting.
func (p Ports) Listening() []int {
	return []int{p.Glue, p.InceptionDB, p.Files, p.Lambdas, p.LambdasSvc, p.Logs}
}

// CheckFree fails with port_in_use when one of the ports is taken.
func (p Ports) CheckFree() error {
	for _, port := range p.Listening() {
		ln, err := net.Listen("tcp", addr(port))
		if err != nil {
			return platform.Errorf("port_in_use", fmt.Sprintf("another local cloud or program uses it: stop it or choose another range, e.g. --port-base %d", p.Base+100), "port %d is in use", port)
		}
		ln.Close()
	}
	return nil
}

func addr(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }

// Endpoint is how the CLI reaches the local cloud: Glue on plain http.
func (p Ports) Endpoint() platform.Endpoint {
	return platform.Endpoint{Domain: Domain, Scheme: "http", Port: strconv.Itoa(p.Glue)}
}

// Layout is the .hola/dev directory of a project.
type Layout struct {
	Root string // <project>/.hola/dev
}

// LayoutFor returns the layout of the project in dir.
func LayoutFor(projectDir string) Layout {
	return Layout{Root: filepath.Join(projectDir, ".hola", "dev")}
}

func (l Layout) StateFile() string   { return filepath.Join(l.Root, "state.json") }
func (l Layout) SecretsFile() string { return filepath.Join(l.Root, "secrets.json") }

// SecretsKeyFile is Glue's project secrets encryption key (0600).
func (l Layout) SecretsKeyFile() string { return filepath.Join(l.Root, "secrets.key") }
func (l Layout) DataDir() string        { return filepath.Join(l.Root, "data") }
func (l Layout) LogsDir() string        { return filepath.Join(l.Root, "logs") }
func (l Layout) Data(name string) string {
	return filepath.Join(l.DataDir(), name)
}
func (l Layout) Log(name string) string {
	return filepath.Join(l.LogsDir(), name+".log")
}

// Ensure creates the directories (0700) and a .gitignore that keeps all of
// .hola/dev out of git.
func (l Layout) Ensure() error {
	for _, d := range []string{l.Root, l.DataDir(), l.LogsDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	gi := filepath.Join(l.Root, ".gitignore")
	if _, err := os.Stat(gi); os.IsNotExist(err) {
		return os.WriteFile(gi, []byte("# local hola.cloud (hola dev): data, logs and keys, never commit\n*\n"), 0o644)
	}
	return nil
}

// Timeouts (variables for the tests).
var (
	// RouterReload is how long Glue takes to serve changed routers (it
	// reloads the projects every 2s).
	RouterReload = 2500 * time.Millisecond

	startTimeout = 60 * time.Second
	stopTimeout  = 8 * time.Second
)
