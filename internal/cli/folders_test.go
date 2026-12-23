package cli

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/holacloud/hola/internal/credentials"
)

func mkdir(t *testing.T, parts ...string) string {
	t.Helper()
	d := filepath.Join(parts...)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func edit(t *testing.T, change func(*credentials.File)) {
	t.Helper()
	f, err := credentials.Load()
	if err != nil {
		t.Fatal(err)
	}
	change(f)
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
}

func load(t *testing.T) *credentials.File {
	t.Helper()
	f, err := credentials.Load()
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// setupFolders: a home with a login done in home/shop.
func setupFolders(t *testing.T) (*deviceEnv, string) {
	e := setupDevice(t)
	home, err := credentials.RealDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	e.dev.onRevoke(func(w http.ResponseWriter, r *http.Request) { reply(w, 200, map[string]any{"status": "revoked"}) })
	t.Chdir(mkdir(t, home, "shop"))
	return e, home
}

func (e *deviceEnv) login(args ...string) int {
	e.dev.n = 0
	return e.exec(context.Background(), append([]string{"login", "--json"}, args...)...)
}

func (e *deviceEnv) last() map[string]any {
	ev := e.events()
	return ev[len(ev)-1]
}

func (e *deviceEnv) whoami(args ...string) map[string]any {
	e.t.Helper()
	e.exec(context.Background(), append([]string{"whoami", "--json"}, args...)...)
	return decode(e.t, e.out.String())
}

func TestLoginAssociatesTheFolder(t *testing.T) {
	e, home := setupFolders(t)
	shop := filepath.Join(home, "shop")
	if code := e.login("--domain", "hola.test"); code != 0 || e.last()["folder"] != shop {
		t.Fatal(e.out.String(), e.err.String())
	}
	f := load(t)
	if d := f.Directories[shop]; len(f.Directories) != 1 || d.Domain != "hola.test" || d.ProjectID != projectID {
		t.Fatalf("%+v", f.Directories)
	}
	// Without --domain nor hola.yaml: the folder says both, also in subfolders
	// and through symbolic links
	deep := mkdir(t, shop, "a", "b")
	link := filepath.Join(home, "link")
	if err := os.Symlink(deep, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{shop, deep, link} {
		t.Chdir(dir)
		if w := e.whoami(); w["domain"] != "hola.test" || w["project_source"] != "folder" || w["project_folder"] != shop || w["project_id"] != projectID {
			t.Fatalf("%s: %v", dir, w)
		}
	}
	// Outside, the default domain has no key
	t.Chdir(home)
	if w := e.whoami(); w["code"] != "missing_credentials" {
		t.Fatal(w)
	}
	// The home directory is never associated
	if code := e.login("--domain", "hola.test", "--browser"); code != 0 || e.last()["folder"] != nil || len(load(t).Directories) != 1 {
		t.Fatal(e.out.String())
	}
}

func TestLoginInASubfolderOfTheManifest(t *testing.T) {
	e, home := setupFolders(t)
	shop, sub := filepath.Join(home, "shop"), mkdir(t, home, "shop", "web")
	writeManifest(t, shop, "project: x\nenvironments:\n  prod: { domain: hola.test }\n")
	t.Chdir(sub)
	if code := e.login("-m", "../hola.yaml"); code != 0 || e.last()["folder"] != shop {
		t.Fatal(e.out.String(), e.err.String())
	}
}

// Who wins: flags and variables, hola.yaml, the closest folder, the default.
func TestProjectPrecedence(t *testing.T) {
	e, home := setupFolders(t)
	outer, inner := filepath.Join(home, "shop"), mkdir(t, home, "shop", "api")
	k := func(id string) credentials.Key {
		return credentials.Key{APIKey: e.fake.Key.APIKey, APISecret: e.fake.Key.APISecret, ProjectID: id}
	}
	edit(t, func(f *credentials.File) {
		f.Set("hola.test", k("project-outer"))
		f.Set("hola.test", k(projectID))
		f.Set("hola.test", k("project-default"))
		f.Associate(outer, "hola.test", "project-outer")
		f.Associate(inner, "hola.test", projectID)
	})
	source := func(want, project string, args ...string) {
		t.Helper()
		w := e.whoami(args...)
		if w["project_source"] != want || (project != "" && w["env_project_id"] != project) {
			t.Errorf("source %v, want %s (%s): %v", w["project_source"], want, project, w)
		}
	}
	manifestFile := func(env string) {
		t.Helper()
		writeManifest(t, inner, "project: x\nenvironments:\n  prod: "+env+"\n")
	}

	t.Chdir(inner)
	source("folder", "")
	manifestFile("{ domain: hola.test }")
	source("folder", projectID) // hola.yaml does not say
	manifestFile("{ project_id: project-outer, domain: hola.test }")
	source("hola.yaml", "project-outer")
	if !strings.Contains(e.err.String(), "using hola.yaml") || !strings.Contains(e.out.String(), "using hola.yaml") {
		t.Error("no warning:", e.err.String())
	}
	manifestFile("{ project_id: " + projectID + " }") // the domain is missing
	if w := e.whoami(); w["project_source"] != "hola.yaml" || w["domain"] != "hola.test" || e.err.Len() != 0 {
		t.Error(w, e.err.String())
	}
	manifestFile("{ project_id: project-outer, domain: other.test }") // another platform: nothing to disagree about
	e.whoami()
	if strings.Contains(e.err.String(), "using hola.yaml") {
		t.Error(e.err.String())
	}
	manifestFile("{ domain: hola.test }")
	t.Setenv("HOLA_PROJECT_ID", "project-outer")
	source("HOLA_PROJECT_ID", "project-outer")
	t.Setenv("HOLA_PROJECT_ID", "")
	if w := e.whoami("--domain", "other.test"); w["code"] != "missing_credentials" {
		t.Error("--domain of another platform:", w)
	}
	t.Setenv("HOLA_DOMAIN", "other.test")
	if w := e.whoami(); w["code"] != "missing_credentials" {
		t.Error("HOLA_DOMAIN of another platform:", w)
	}
	t.Setenv("HOLA_DOMAIN", "hola.test")
	source("folder", projectID)
	t.Setenv("HOLA_API_KEY", e.fake.Key.APIKey)
	t.Setenv("HOLA_API_SECRET", e.fake.Key.APISecret)
	source("HOLA_API_KEY", projectID)
	t.Setenv("HOLA_API_KEY", "")
	t.Setenv("HOLA_API_SECRET", "")
	t.Chdir(outer)
	if w := e.whoami(); w["project_source"] != "folder" { // the fake says projectID
		t.Error(w)
	}
	t.Chdir(home)
	source("default", "")
}

// The plan says which project, and why, when hola.yaml does not.
func TestPlanAndDeployShowTheProjectOfTheFolder(t *testing.T) {
	e, home := setupFolders(t)
	shop := filepath.Join(home, "shop")
	if e.login("--domain", "hola.test") != 0 {
		t.Fatal(e.out.String())
	}
	writeManifest(t, shop, "project: x\nenvironments:\n  prod: {}\nconfig: { A: b }\n")
	if code := e.exec(context.Background(), "plan"); code != 0 || !strings.Contains(e.out.String(), projectID+" on hola.test") || !strings.Contains(e.out.String(), "project of the folder "+shop) {
		t.Fatal(e.out.String(), e.err.String())
	}
	if code := e.exec(context.Background(), "deploy", "--json"); code != 0 {
		t.Fatal(e.out.String())
	}
	if d := decode(t, e.out.String()); d["project_id"] != projectID || d["project_source"] != "folder" || d["plan"].(map[string]any)["project_folder"] != shop {
		t.Fatal(e.out.String())
	}
	// A key of another project than the one of the folder never deploys
	edit(t, func(f *credentials.File) {
		f.Associate(shop, "hola.test", "project-other")
		f.Domains["hola.test"].Projects["project-other"] = &credentials.Key{APIKey: e.fake.Key.APIKey, APISecret: e.fake.Key.APISecret, ProjectID: "project-other"}
	})
	e.fake.ResetCalls()
	if code := e.exec(context.Background(), "deploy", "--json"); code != ExitAuth || decode(t, e.out.String())["code"] != "project_mismatch" || len(e.fake.MutatingCalls()) != 0 {
		t.Fatal(code, e.out.String())
	}
	// nor the default one, when there is none for the project of the folder
	edit(t, func(f *credentials.File) { f.Associate(shop, "hola.test", "project-without-key") })
	if code := e.exec(context.Background(), "deploy", "--json"); code != ExitAuth || decode(t, e.out.String())["code"] != "missing_credentials" {
		t.Fatal(code, e.out.String())
	}
}

func TestLoginReusesTheKey(t *testing.T) {
	e, home := setupFolders(t)
	if e.login("--domain", "hola.test") != 0 || e.last()["reused"] != false {
		t.Fatal(e.out.String())
	}
	// Same folder: nothing to do
	starts := len(e.dev.starts)
	if code := e.login(); code != 0 || e.last()["reused"] != true || e.last()["project_source"] != "folder" || len(e.dev.starts) != starts {
		t.Fatal(e.out.String())
	}
	if code := e.exec(context.Background(), "login"); code != 0 || !strings.Contains(e.out.String(), "hola login --browser") || !strings.Contains(e.out.String(), "--new-key") {
		t.Fatal(e.out.String())
	}
	// Another folder, the same project: the browser, but no new key
	other := mkdir(t, home, "other")
	t.Chdir(other)
	if code := e.login("--domain", "hola.test"); code != 0 || e.last()["reused"] != true || e.dev.called("/auth/device/key") != 1 || e.dev.reused != 1 {
		t.Fatal(e.out.String(), e.dev.calls)
	}
	f := load(t)
	if f.Directories[other].ProjectID != projectID || len(f.Directories) != 2 || f.Key("hola.test", projectID).Source != credentials.SourceBrowser {
		t.Fatalf("%+v", f.Directories)
	}
	// It is reused even if it was typed, and stays as such
	edit(t, func(f *credentials.File) { f.Domains["hola.test"].Projects[projectID].Source = "" })
	if code := e.login("--browser"); code != 0 || e.dev.called("/auth/device/key") != 1 || load(t).Key("hola.test", projectID).Source != "" {
		t.Fatal(e.out.String())
	}
}

func TestLoginWithARevokedKeyGetsANewOne(t *testing.T) {
	e, home := setupFolders(t)
	shop := filepath.Join(home, "shop")
	edit(t, func(f *credentials.File) {
		f.Set("hola.test", credentials.Key{APIKey: "old", APISecret: "old-secret", ProjectID: projectID})
		f.Associate(shop, "hola.test", projectID)
	})
	if code := e.login(); code != 0 || e.last()["reused"] != false || e.dev.called("/auth/device/key") != 1 {
		t.Fatal(e.out.String())
	}
	if k := load(t).Key("hola.test", projectID); k.APIKey != e.fake.Key.APIKey || k.Source != credentials.SourceBrowser {
		t.Fatal("not replaced")
	}
	if e.dev.called("/auth/device/revoke") != 0 || strings.Contains(e.err.String(), "still active") {
		t.Fatal("nothing to revoke:", e.err.String())
	}
}

// No network is not an invalid key.
func TestLoginWithoutNetworkKeepsTheKey(t *testing.T) {
	e, _ := setupFolders(t)
	if e.login("--domain", "hola.test") != 0 {
		t.Fatal(e.out.String())
	}
	starts := len(e.dev.starts)
	e.fake.Close()
	if code := e.login(); code != ExitNetwork || e.last()["code"] != "network_error" || len(e.dev.starts) != starts {
		t.Fatal(code, e.out.String())
	}
	if load(t).Key("hola.test", projectID) == nil {
		t.Fatal("the key is gone")
	}
}

func TestLoginNewKey(t *testing.T) {
	for _, c := range []struct {
		name, source, answer string
		revoked              int
		warning              string
	}{
		{"browser", credentials.SourceBrowser, "revoked", 1, ""},
		{"typed", "", "revoked", 0, "not created by hola login"},
		{"fails", credentials.SourceBrowser, "", 1, "is still active"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, _ := setupFolders(t)
			edit(t, func(f *credentials.File) {
				f.Set("hola.test", credentials.Key{APIKey: "old", APISecret: "old-secret", ProjectID: projectID, Source: c.source})
			})
			sent := ""
			e.dev.onRevoke(func(w http.ResponseWriter, r *http.Request) {
				sent = r.Header.Get("Api-Key") + ":" + r.Header.Get("Api-Secret")
				if load(t).Key("hola.test", projectID).APIKey == "old" {
					t.Error("revoked before the new one is stored")
				}
				if c.answer == "" {
					replyError(w, 503, "unavailable")
					return
				}
				reply(w, 200, map[string]any{"status": c.answer})
			})
			if code := e.login("--new-key", "--domain", "hola.test"); code != 0 || e.last()["reused"] != false {
				t.Fatal(e.out.String())
			}
			if e.dev.called("/auth/device/revoke") != c.revoked || (c.revoked == 1 && sent != "old:old-secret") {
				t.Fatal("revoked", sent, e.dev.calls)
			}
			if w := e.err.String(); (c.warning == "") != (w == "") || !strings.Contains(w, c.warning) || strings.Contains(w+e.out.String(), "old-secret") {
				t.Fatal(w)
			}
		})
	}
	e, _ := setupFolders(t)
	if code := e.login("--new-key", "--with-key"); code != ExitUsage {
		t.Fatal(code)
	}
}

// hola.yaml names another project: associating the folder would be useless.
func TestLoginDoesNotContradictTheManifest(t *testing.T) {
	e, home := setupFolders(t)
	writeManifest(t, filepath.Join(home, "shop"), "project: x\nenvironments:\n  prod: { project_id: project-other, domain: hola.test }\n")
	if code := e.login(); code != 0 || e.last()["folder"] != nil || len(load(t).Directories) != 0 || !strings.Contains(e.err.String(), "change its project_id") {
		t.Fatal(e.out.String(), e.err.String())
	}
}

func TestLogoutRevokes(t *testing.T) {
	e, home := setupFolders(t)
	if e.login("--domain", "hola.test") != 0 {
		t.Fatal(e.out.String())
	}
	edit(t, func(f *credentials.File) {
		f.Set("hola.test", credentials.Key{APIKey: "typed", APISecret: "typed-secret", ProjectID: "project-ci"})
		f.Associate(filepath.Join(home, "ci"), "hola.test", "project-ci")
		f.Set("other.test", credentials.Key{APIKey: "o", APISecret: "o-secret", ProjectID: projectID, Source: credentials.SourceBrowser})
		f.Associate(filepath.Join(home, "o"), "other.test", projectID)
	})
	var sent []string
	e.dev.onRevoke(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Header.Get("Api-Key"))
		reply(w, 200, map[string]any{"status": "revoked"})
	})
	if code := e.exec(context.Background(), "logout", "--json", "--project-id", projectID); code != 0 {
		t.Fatal(e.out.String())
	}
	out := decode(t, e.out.String())
	if len(sent) != 1 || sent[0] != e.fake.Key.APIKey || out["folders"] != 1.0 || out["keys"].([]any)[0].(map[string]any)["status"] != "revoked" {
		t.Fatal(sent, out)
	}
	f := load(t)
	if f.Key("hola.test", projectID) != nil || len(f.Directories) != 2 || f.Key("other.test", projectID) == nil {
		t.Fatalf("%+v", f)
	}
	// The typed one is only forgotten here, and it says so
	if code := e.exec(context.Background(), "logout", "--all", "--domain", "hola.test"); code != 0 || len(sent) != 1 || !strings.Contains(e.out.String(), "may be in use elsewhere (CI) and is still active") {
		t.Fatal(e.out.String(), sent)
	}
	if f := load(t); f.Domains["hola.test"] != nil || len(f.Directories) != 1 {
		t.Fatalf("%+v", f)
	}
}

// Without flags it closes the project of the folder, and only that one.
func TestLogoutOfTheFolder(t *testing.T) {
	e, home := setupFolders(t)
	if e.login("--domain", "hola.test") != 0 {
		t.Fatal(e.out.String())
	}
	edit(t, func(f *credentials.File) {
		f.Set("hola.test", credentials.Key{APIKey: "typed", APISecret: "typed-secret", ProjectID: "project-ci"})
		f.Associate(filepath.Join(home, "ci"), "hola.test", "project-ci")
	})
	revoked := 0
	e.dev.onRevoke(func(w http.ResponseWriter, r *http.Request) {
		revoked++
		reply(w, 200, map[string]any{"status": "revoked"})
	})
	untouched := func() {
		t.Helper()
		if f := load(t); revoked != 0 || len(f.Directories) != 2 || f.Key("hola.test", projectID) == nil || f.Key("hola.test", "project-ci") == nil {
			t.Fatalf("%d %+v", revoked, f)
		}
	}
	if code := e.exec(context.Background(), "logout", "--all", "--project-id", projectID); code == 0 {
		t.Fatal("--all with --project-id")
	}
	untouched()
	// A folder without project: the last login is not a guess to make
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(mkdir(t, home, "elsewhere"))
	if code := e.exec(context.Background(), "logout", "--domain", "hola.test"); code == 0 || !strings.Contains(e.err.String(), "--all") {
		t.Fatal(code, e.err.String())
	}
	untouched()
	t.Chdir(mkdir(t, here, "sub"))
	if code := e.exec(context.Background(), "logout"); code != 0 || !strings.Contains(e.out.String(), "Other projects still open on hola.test: 1") {
		t.Fatal(code, e.out.String(), e.err.String())
	}
	if f := load(t); revoked != 1 || len(f.Directories) != 1 || f.Key("hola.test", projectID) != nil || f.Key("hola.test", "project-ci") == nil {
		t.Fatalf("%d %+v", revoked, f)
	}
}

func TestLogoutOffline(t *testing.T) {
	e, _ := setupFolders(t)
	if e.login("--domain", "hola.test") != 0 {
		t.Fatal(e.out.String())
	}
	e.dev.onRevoke(func(w http.ResponseWriter, r *http.Request) { hangUp(w) })
	if code := e.exec(context.Background(), "logout"); code != 0 {
		t.Fatal(code, e.err.String())
	}
	if s := e.err.String(); !strings.Contains(s, "could NOT be revoked and is still active") || !strings.Contains(s, "https://projects.hola.test/#projects/"+projectID+"/apikeys") {
		t.Fatal(s)
	}
	if f := load(t); len(f.Domains) != 0 || len(f.Directories) != 0 {
		t.Fatalf("%+v", f)
	}
	// An older platform, and a key that was revoked in the console
	for _, c := range []struct {
		status int
		body   any
		want   string
	}{{200, map[string]any{"error": "Method Not Allowed"}, "still_active"}, {401, map[string]any{"error": map[string]string{"code": "unauthenticated"}}, "already_inactive"}} {
		edit(t, func(f *credentials.File) {
			f.Set("hola.test", credentials.Key{APIKey: "k", APISecret: "k-secret", ProjectID: projectID, Source: credentials.SourceBrowser})
		})
		e.dev.onRevoke(func(w http.ResponseWriter, r *http.Request) { reply(w, c.status, c.body) })
		e.exec(context.Background(), "logout", "--all", "--json", "--domain", "hola.test")
		if k := decode(t, e.out.String())["keys"].([]any)[0].(map[string]any); k["status"] != c.want {
			t.Fatal(k)
		}
	}
}

func TestInitUsesTheFolder(t *testing.T) {
	e, home := setupFolders(t)
	if e.login("--domain", "hola.test") != 0 {
		t.Fatal(e.out.String())
	}
	t.Chdir(mkdir(t, home, "shop", "web"))
	if code := e.exec(context.Background(), "init"); code != 0 {
		t.Fatal(e.err.String())
	}
	if y := readFile(t, "hola.yaml"); !strings.Contains(y, "project_id: "+projectID) || !strings.Contains(y, "domain: hola.test") {
		t.Fatal(y)
	}
}

// The name of a folder may come from a cloned repository: it must not drive
// the terminal. Neither the answers of the platform.
func TestTerminalIsNotDrivenByNames(t *testing.T) {
	e, home := setupFolders(t)
	t.Chdir(mkdir(t, home, "x\x1b[2J"))
	for _, args := range [][]string{{"login", "--domain", "hola.test"}, {"login"}, {"whoami"}} {
		if code := e.exec(context.Background(), args...); code != 0 { // exec looks for the escape
			t.Fatal(args, e.err.String())
		}
	}
	e.dev.poll = func(n int, w http.ResponseWriter) {
		reply(w, 200, map[string]any{"status": "approved", "project": map[string]any{"id": "p\x1b[2J"}})
	}
	if code := e.exec(context.Background(), "login", "--browser"); code != ExitError || !strings.Contains(e.err.String(), "valid project") {
		t.Fatal(code, e.err.String())
	}
}
