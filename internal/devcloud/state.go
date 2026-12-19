package devcloud

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/holacloud/hola/internal/platform"
)

// State is .hola/dev/state.json: where the running local cloud is. It holds
// no secrets. `hola dev` writes it once the platform is up and removes it on
// exit; the other commands (`--env dev`) read it.
type State struct {
	PID       int       `json:"pid"` // the hola dev process
	StartedAt time.Time `json:"started_at"`
	Ports     Ports     `json:"ports"`
	Project   string    `json:"project"`
	ProjectID string    `json:"project_id"`
	Host      string    `json:"host"` // <project>.localhost
	URL       string    `json:"url"`
	Version   int       `json:"version"`
}

// Endpoint of the local Glue.
func (s *State) Endpoint() platform.Endpoint { return s.Ports.Endpoint() }

// ServiceCreds is an inceptiondb database and API key of a platform service.
type ServiceCreds struct {
	DB     string `json:"db"`
	Key    string `json:"key"`
	Secret string `json:"secret"`
}

// Secrets is .hola/dev/secrets.json (0600): what the seed created. It is
// only valid with the data under .hola/dev/data.
type Secrets struct {
	Version         int                     `json:"version"`
	IdentityPrivate string                  `json:"identity_private_key,omitempty"`
	IdentityPublic  string                  `json:"identity_public_key,omitempty"`
	Services        map[string]ServiceCreds `json:"services,omitempty"`
	// ServiceKey is the platform service key (lambdas logs and workload
	// credentials), scoped to platform-services.
	ServiceKey *platform.Credentials `json:"service_key,omitempty"`
	ProjectID  string                `json:"project_id,omitempty"`
	Project    string                `json:"project,omitempty"`
	// APIKey is the API key of the dev project: what hola deploy uses.
	APIKey *platform.Credentials `json:"api_key,omitempty"`
}

// LoadSecrets reads the secrets (empty when missing).
func (l Layout) LoadSecrets() (*Secrets, error) {
	s := &Secrets{Version: 1}
	if err := readJSON(l.SecretsFile(), s); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if s.Services == nil {
		s.Services = map[string]ServiceCreds{}
	}
	return s, nil
}

// SaveSecrets writes the secrets with mode 0600.
func (l Layout) SaveSecrets(s *Secrets) error { return writeJSON(l.SecretsFile(), s, 0o600) }

// LoadState reads the state file (fs.ErrNotExist when the cloud never ran
// or stopped cleanly).
func (l Layout) LoadState() (*State, error) {
	s := &State{}
	if err := readJSON(l.StateFile(), s); err != nil {
		return nil, err
	}
	return s, nil
}

// SaveState writes the state file.
func (l Layout) SaveState(s *State) error { return writeJSON(l.StateFile(), s, 0o600) }

// RemoveState deletes the state file.
func (l Layout) RemoveState() { _ = os.Remove(l.StateFile()) }

// Running returns the state of a live local cloud: the state file exists,
// its hola dev process is alive and Glue answers on its port.
func (l Layout) Running() (*State, error) {
	st, err := l.LoadState()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, notRunning(l)
	}
	if err != nil {
		return nil, err
	}
	if !pidAlive(st.PID) || !portOpen(st.Ports.Glue) {
		return nil, notRunning(l)
	}
	return st, nil
}

func notRunning(l Layout) error {
	return platform.Errorf("dev_not_running", "start it with `hola dev` in "+filepath.Dir(filepath.Dir(l.Root)), "the local cloud (env dev) is not running")
}

func portOpen(port int) bool {
	c, err := net.DialTimeout("tcp", addr(port), 500*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// writeJSON writes atomically with the given mode.
func writeJSON(path string, v any, mode os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
