package credentials

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveIsPrivateAndResolveOrder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hola")
	t.Setenv("HOLA_CONFIG_DIR", dir)
	t.Setenv("HOLA_API_KEY", "")
	t.Setenv("HOLA_API_SECRET", "")

	if _, _, err := Resolve("hola.cloud", ""); err == nil {
		t.Fatal("no credentials must fail")
	}
	f, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	f.Set("hola.cloud", Key{APIKey: "k1", APISecret: "s1", ProjectID: "project-1"})
	f.Set("hola.cloud", Key{APIKey: "k2", APISecret: "s2", ProjectID: "project-2"})
	f.Set("fulldump.net", Key{APIKey: "k3", APISecret: "s3", ProjectID: "project-3"})
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	p, _ := Path()
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v %v", st.Mode(), err)
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode())
	}

	check := func(domain, project, wantKey string, wantSrc Source) {
		t.Helper()
		c, src, err := Resolve(domain, project)
		if err != nil || c.APIKey != wantKey || src != wantSrc {
			t.Fatalf("Resolve(%s, %s) = %v %s %v, want %s", domain, project, c, src, err, wantKey)
		}
	}
	check("hola.cloud", "project-1", "k1", SourceFile) // per project
	check("hola.cloud", "", "k2", SourceFile)          // default = last login
	check("HOLA.cloud", "project-2", "k2", SourceFile)
	check("fulldump.net", "project-3", "k3", SourceFile)
	if _, _, err := Resolve("hola.cloud", "project-9"); err == nil {
		t.Fatal("the default key belongs to another project: must not be used")
	}

	t.Setenv("HOLA_API_KEY", "envk")
	t.Setenv("HOLA_API_SECRET", "envs")
	check("hola.cloud", "project-1", "envk", SourceEnv) // env wins
	t.Setenv("HOLA_API_SECRET", "")
	if _, _, err := Resolve("hola.cloud", ""); err == nil {
		t.Fatal("half of the env credentials must fail")
	}

	f, _ = Load()
	if !f.Remove("hola.cloud", "project-2") || f.Domains["hola.cloud"].Default.APIKey != "k1" {
		t.Fatalf("remove: %+v", f.Domains["hola.cloud"].Default)
	}
}
