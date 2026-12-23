package credentials

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirectories(t *testing.T) {
	home, err := RealDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	for dir, want := range map[string]bool{"/": false, filepath.Dir(home): false, home: false, filepath.Join(home, "a"): true, home + "-other": true} {
		if CanAssociate(dir) != want {
			t.Errorf("CanAssociate(%s) = %v", dir, !want)
		}
	}
	f := &File{}
	a, ab := filepath.Join(home, "a"), filepath.Join(home, "a", "b")
	f.Associate(a, "Hola.Test", "one")
	f.Associate(ab, "hola.test", "two")
	f.Associate(home, "hola.test", "by hand") // ignored
	for dir, want := range map[string]string{a: "one", ab: "two", filepath.Join(ab, "c", "d"): "two", filepath.Join(home, "ab"): "", home: "", a + "b": ""} {
		if _, d, _ := f.Closest(dir); d.ProjectID != want {
			t.Errorf("Closest(%s) = %+v, want %q", dir, d, want)
		}
	}
	if n := f.Dissociate("hola.test", "one"); n != 1 || len(f.Directories) != 2 {
		t.Fatal(n, f.Directories)
	}
	// Links, also in the middle, and folders that do not exist yet
	if err := os.MkdirAll(ab, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	if got, err := RealDir(filepath.Join(home, "link", "b", "new", "x")); err != nil || got != filepath.Join(ab, "new", "x") {
		t.Fatal(got, err)
	}
}

// Files written before the folders and the source of the keys keep working,
// and the file never has a key twice for a folder.
func TestOldFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOLA_CONFIG_DIR", dir)
	old := `{"version":1,"domains":{"hola.cloud":{"default":{"api_key":"k","api_secret":"s","project_id":"p"},"projects":{"p":{"api_key":"k","api_secret":"s","project_id":"p"}}}}}`
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Load()
	if err != nil || f.Key("hola.cloud", "p").APIKey != "k" || f.Key("hola.cloud", "p").Source != "" || len(f.Keys("hola.cloud", "")) != 1 {
		t.Fatalf("%+v %v", f, err)
	}
	f.Associate("/x/y", "hola.cloud", "p")
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "credentials.json"))
	if i := strings.Index(string(b), `"directories"`); i < 0 || strings.Contains(string(b[i:]), "api_") {
		t.Fatal(string(b))
	}
}
