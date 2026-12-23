// Package credentials stores project API keys per platform domain in
// ~/.config/hola/credentials.json (mode 0600).
package credentials

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/holacloud/hola/internal/platform"
)

// File is the credentials file.
type File struct {
	Version int                `json:"version"`
	Domains map[string]*Domain `json:"domains"`
	// Directories are the projects of the folders where hola login was run,
	// by real absolute path. Versions of hola before them drop the field
	// when they save the file.
	Directories map[string]Directory `json:"directories,omitempty"`
}

// Domain holds the keys of one platform domain: a default key (the last
// login) and one key per project id.
type Domain struct {
	Default  *Key            `json:"default,omitempty"`
	Projects map[string]*Key `json:"projects,omitempty"`
}

// Key is an API key and the project it belongs to.
type Key struct {
	APIKey    string `json:"api_key"`
	APISecret string `json:"api_secret"`
	ProjectID string `json:"project_id,omitempty"`
	// Source is SourceBrowser for the keys hola login created for this
	// machine, which hola logout revokes. Others may be in use elsewhere.
	Source string `json:"source,omitempty"`
}

// SourceBrowser: a key created by hola login in the browser.
const SourceBrowser = "browser"

// Dir returns the configuration directory: $HOLA_CONFIG_DIR, else
// $XDG_CONFIG_HOME/hola, else ~/.config/hola.
func Dir() (string, error) {
	if d := os.Getenv("HOLA_CONFIG_DIR"); d != "" {
		return d, nil
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "hola"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "hola"), nil
}

// Path returns the credentials file path.
func Path() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "credentials.json"), nil
}

// Load reads the credentials file (empty when missing).
func Load() (*File, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	f := &File{Version: 1, Domains: map[string]*Domain{}}
	data, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, f); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if f.Domains == nil {
		f.Domains = map[string]*Domain{}
	}
	return f, nil
}

// Save writes the file atomically with mode 0600 (directory 0700).
func (f *File) Save() error {
	p, err := Path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".credentials-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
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
	return os.Rename(tmp.Name(), p)
}

// Set stores the key for its project and makes it the default of the domain.
func (f *File) Set(domain string, k Key) {
	domain = strings.ToLower(domain)
	d := f.Domains[domain]
	if d == nil {
		d = &Domain{}
		f.Domains[domain] = d
	}
	key := k
	d.Default = &key
	if k.ProjectID != "" {
		if d.Projects == nil {
			d.Projects = map[string]*Key{}
		}
		pk := k
		d.Projects[k.ProjectID] = &pk
	}
}

// Remove deletes the keys of a project (or every key of the domain when
// projectID is empty). It reports whether something was removed.
func (f *File) Remove(domain, projectID string) bool {
	d := f.Domains[strings.ToLower(domain)]
	if d == nil {
		return false
	}
	if projectID == "" {
		delete(f.Domains, strings.ToLower(domain))
		return true
	}
	removed := false
	if _, ok := d.Projects[projectID]; ok {
		delete(d.Projects, projectID)
		removed = true
	}
	if d.Default != nil && d.Default.ProjectID == projectID {
		d.Default = nil
		// another project key becomes the default
		if ids := sortedIDs(d.Projects); len(ids) > 0 {
			k := *d.Projects[ids[0]]
			d.Default = &k
		}
		removed = true
	}
	if d.Default == nil && len(d.Projects) == 0 {
		delete(f.Domains, strings.ToLower(domain))
	}
	return removed
}

func sortedIDs(m map[string]*Key) []string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// otherDomains lists the other domains with stored keys (with a key of
// projectID, when it is given and some has it).
func (f *File) otherDomains(domain, projectID string) []string {
	var all, ofProject []string
	for name, d := range f.Domains {
		if d == nil || name == strings.ToLower(domain) || (d.Default == nil && len(d.Projects) == 0) {
			continue
		}
		all = append(all, name)
		if projectID != "" && d.Projects[projectID] != nil {
			ofProject = append(ofProject, name)
		}
	}
	if len(ofProject) > 0 {
		all = ofProject
	}
	sort.Strings(all)
	return all
}

// Domains lists the domains with stored keys.
func Domains() []string {
	f, err := Load()
	if err != nil {
		return nil
	}
	return f.otherDomains("", "")
}

// Source tells where the credentials came from.
type Source string

const (
	SourceEnv  Source = "env"
	SourceFile Source = "file"
	SourceNone Source = ""
)

// Resolve finds the key for a domain and project: HOLA_API_KEY and
// HOLA_API_SECRET first, then the key stored for the project, then the
// default key of the domain.
func Resolve(domain, projectID string) (platform.Credentials, Source, error) {
	if k, s := os.Getenv("HOLA_API_KEY"), os.Getenv("HOLA_API_SECRET"); k != "" || s != "" {
		if k == "" || s == "" {
			return platform.Credentials{}, SourceNone, platform.Errorf("missing_credentials", "set both HOLA_API_KEY and HOLA_API_SECRET", "only one of HOLA_API_KEY / HOLA_API_SECRET is set")
		}
		return platform.Credentials{APIKey: k, APISecret: s}, SourceEnv, nil
	}
	f, err := Load()
	if err != nil {
		return platform.Credentials{}, SourceNone, err
	}
	if d := f.Domains[strings.ToLower(domain)]; d != nil {
		if k := d.Projects[projectID]; projectID != "" && k != nil {
			return platform.Credentials{APIKey: k.APIKey, APISecret: k.APISecret}, SourceFile, nil
		}
		if d.Default != nil && (projectID == "" || d.Default.ProjectID == "" || d.Default.ProjectID == projectID) {
			return platform.Credentials{APIKey: d.Default.APIKey, APISecret: d.Default.APISecret}, SourceFile, nil
		}
	}
	hint := fmt.Sprintf("run `hola login` (domain %s) or set HOLA_API_KEY and HOLA_API_SECRET", domain)
	if projectID != "" {
		hint = fmt.Sprintf("run `hola login` and choose %s (domain %s) or set HOLA_API_KEY and HOLA_API_SECRET", projectID, domain)
	}
	if others := f.otherDomains(domain, projectID); len(others) > 0 {
		hint = fmt.Sprintf("there is a key stored for %s: use `domain: %s` in the environment of hola.yaml, HOLA_DOMAIN=%s, or --domain %s in login and whoami. For %s, %s",
			strings.Join(others, ", "), others[0], others[0], others[0], domain, hint)
	}
	return platform.Credentials{}, SourceNone, platform.Errorf("missing_credentials", hint, "no API key for %s", domain)
}
