package credentials

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Directory is the project a folder works on. It is a pointer: the key is the
// one stored for that project.
type Directory struct {
	Domain    string `json:"domain"`
	ProjectID string `json:"project_id"`
}

// RealDir is the absolute path of dir without symbolic links. The part of
// the path that does not exist yet is kept as it is.
func RealDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	rest := ""
	for p := abs; ; {
		real, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(real, rest), nil
		}
		parent := filepath.Dir(p)
		if !errors.Is(err, fs.ErrNotExist) || parent == p {
			return "", err
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// CanAssociate reports whether a (real) folder may have a project: not /, nor
// the home directory, nor a parent of it, which would catch every project of
// the person.
func CanAssociate(dir string) bool {
	if filepath.Dir(dir) == dir {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return true
	}
	if real, err := RealDir(home); err == nil {
		home = real
	}
	return !within(home, dir)
}

// within reports whether path is dir or is inside it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Associate makes a (real) folder and its subfolders work on a project.
func (f *File) Associate(dir, domain, projectID string) {
	if f.Directories == nil {
		f.Directories = map[string]Directory{}
	}
	f.Directories[dir] = Directory{Domain: strings.ToLower(domain), ProjectID: projectID}
}

// Closest returns the association of a (real) folder or of its closest
// ancestor that has one.
func (f *File) Closest(dir string) (string, Directory, bool) {
	for {
		if d, ok := f.Directories[dir]; ok && d.Domain != "" && d.ProjectID != "" && CanAssociate(dir) {
			return dir, d, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", Directory{}, false
		}
		dir = parent
	}
}

// Dissociate forgets the folders of a project (of every project of the domain
// when projectID is empty) and returns how many there were.
func (f *File) Dissociate(domain, projectID string) int {
	n := 0
	for dir, d := range f.Directories {
		if strings.EqualFold(d.Domain, domain) && (projectID == "" || d.ProjectID == projectID) {
			delete(f.Directories, dir)
			n++
		}
	}
	return n
}

// Key returns the key stored for a project, nil when there is none.
func (f *File) Key(domain, projectID string) *Key {
	d := f.Domains[strings.ToLower(domain)]
	if d == nil || projectID == "" {
		return nil
	}
	if k := d.Projects[projectID]; k != nil {
		return k
	}
	if d.Default != nil && d.Default.ProjectID == projectID {
		return d.Default
	}
	return nil
}

// Keys returns the keys of a domain, once each (only the one of projectID,
// when it is given).
func (f *File) Keys(domain, projectID string) []Key {
	d := f.Domains[strings.ToLower(domain)]
	if d == nil {
		return nil
	}
	var out []Key
	seen := map[string]bool{}
	add := func(k *Key) {
		if k != nil && !seen[k.APIKey] && (projectID == "" || k.ProjectID == projectID) {
			seen[k.APIKey] = true
			out = append(out, *k)
		}
	}
	for _, id := range sortedIDs(d.Projects) {
		add(d.Projects[id])
	}
	add(d.Default)
	return out
}
