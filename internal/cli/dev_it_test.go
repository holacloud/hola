package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/holacloud/hola/internal/devcloud"
)

// TestDevIntegration starts the real platform binaries: set HOLA_DEV_IT=1
// and HOLA_DEV_BIN=<dir with glue2, inceptiondb-saas, instantlogs-saas,
// lambdas, files> (`hola dev install --bin <dir>`). Ports from
// HOLA_DEV_IT_PORT_BASE (default 18200).
func TestDevIntegration(t *testing.T) {
	if os.Getenv("HOLA_DEV_IT") != "1" {
		t.Skip("set HOLA_DEV_IT=1 and HOLA_DEV_BIN to run the local cloud")
	}
	if os.Getenv("HOLA_DEV_BIN") == "" {
		t.Fatal("HOLA_DEV_BIN: directory with the platform binaries")
	}
	base := 18200
	if v := os.Getenv("HOLA_DEV_IT_PORT_BASE"); v != "" {
		base, _ = strconv.Atoi(v)
	}
	ports, err := devcloud.NewPorts(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOLA_CONFIG_DIR", t.TempDir())
	for _, k := range []string{"HOLA_API_KEY", "HOLA_API_SECRET", "HOLA_ENV", "HOLA_DOMAIN", "HOLA_PLATFORM_SCHEME", "HOLA_PLATFORM_PORT"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	copyDir(t, examplesDir(t, "secuenciador"), dir)
	http := &http.Client{Timeout: 20 * time.Second, Transport: devcloud.LoopbackTransport()}

	start := func() (context.CancelFunc, <-chan map[string]any, <-chan int, string) {
		ctx, cancel := context.WithCancel(context.Background())
		events, done := startDevIn(t, dir, ctx, "--port-base", strconv.Itoa(base))
		url := waitEventFor(t, events, "url", 90*time.Second)["url"].(string)
		waitEvent(t, events, "watching")
		return cancel, events, done, url
	}
	stop := func(cancel context.CancelFunc, events <-chan map[string]any, done <-chan int) {
		cancel()
		waitEventFor(t, events, "stopped", 60*time.Second)
		if code := <-done; code != 0 {
			t.Fatalf("hola dev exit %d", code)
		}
		for _, p := range ports.Listening() {
			if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(p), time.Second); err == nil {
				c.Close()
				t.Fatalf("port %d still open after hola dev stopped", p)
			}
		}
	}
	get := func(url string) (int, string) {
		resp, err := http.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	grid := `[[1,0,0,0,1,0,0,0,1,0,0,0,1,0,0,0]` + strings.Repeat(`,[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0]`, 7) + `]`
	save := func(url, name string) map[string]any {
		resp, err := http.Post(url+"api/patterns", "application/json", bytes.NewBufferString(`{"name":"`+name+`","bpm":120,"swing":10,"grid":`+grid+`}`))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != 201 || out["id"] == nil {
			t.Fatalf("save: %d %v", resp.StatusCode, out)
		}
		return out
	}

	cancel, events, done, url := start()
	if !strings.HasPrefix(url, "http://secuenciador.localhost:"+strconv.Itoa(ports.Glue)+"/") {
		t.Fatalf("url %s", url)
	}
	if code, body := get(url); code != 200 || !strings.Contains(body, "<title>Secuenciador") {
		t.Fatalf("page: %d %.200s", code, body)
	}
	id := save(url, "it-1")["id"].(string)
	if code, body := get(url + "api/patterns/" + id); code != 200 || !strings.Contains(body, `"name":"it-1"`) {
		t.Fatalf("load: %d %s", code, body)
	}

	// edits are redeployed
	index := filepath.Join(dir, "public", "index.html")
	_ = os.WriteFile(index, []byte(strings.Replace(readFile(t, index), "<title>", "<title>v2 ", 1)), 0o644)
	js := filepath.Join(dir, "api", "save.js")
	_ = os.WriteFile(js, []byte(strings.Replace(readFile(t, js), "reply(201, { id: doc.id });", "reply(201, { id: doc.id, v: 2 });", 1)), 0o644)
	dep := waitEventFor(t, events, "deployed", 30*time.Second)
	if n := len(dep["applied"].([]any)); n < 1 {
		t.Fatalf("redeploy: %v", dep)
	}
	if !strings.Contains(toJSON(dep["applied"]), "index.html") || !strings.Contains(toJSON(dep["applied"]), "secuenciador-save") {
		// the two writes may land in two debounced batches
		waitEventFor(t, events, "deployed", 30*time.Second)
	}
	if _, body := get(url); !strings.Contains(body, "<title>v2 Secuenciador") {
		t.Fatalf("page not redeployed: %.200s", body)
	}
	if out := save(url, "it-2"); out["v"] != float64(2) {
		t.Fatalf("lambda not redeployed: %v", out)
	}

	// the other commands reach the running local cloud with --env dev
	out, stderr, code := runIn(t, dir, "plan", "--env", "dev", "--exit-code")
	if code != 0 {
		t.Fatalf("plan --env dev: %d %s %s", code, out, stderr)
	}
	out, _, code = runIn(t, dir, "open", "--env", "dev")
	if code != 0 || strings.TrimSpace(out) != url {
		t.Fatalf("open --env dev: %d %q", code, out)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		out, stderr, code = runIn(t, dir, "logs", "--env", "dev", "--source", "lambda", "--json")
		if code == 0 && strings.Contains(out, "pattern saved") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("logs --env dev: %d %s %s", code, out, stderr)
		}
		time.Sleep(500 * time.Millisecond)
	}
	stop(cancel, events, done)
	if _, err := os.Stat(devcloud.LayoutFor(dir).StateFile()); !os.IsNotExist(err) {
		t.Fatal("state file left behind")
	}
	if _, _, code := runIn(t, dir, "plan", "--env", "dev"); code != ExitNetwork {
		t.Fatalf("plan --env dev after stop: exit %d", code)
	}

	// restart: same project, same data
	sec1, _ := devcloud.LayoutFor(dir).LoadSecrets()
	cancel, events, done, url = start()
	sec2, _ := devcloud.LayoutFor(dir).LoadSecrets()
	if sec1.ProjectID != sec2.ProjectID || sec1.APIKey.APIKey != sec2.APIKey.APIKey {
		t.Fatal("restart seeded a new project")
	}
	if code, body := get(url + "api/patterns/" + id); code != 200 || !strings.Contains(body, `"name":"it-1"`) {
		t.Fatalf("data lost on restart: %d %s", code, body)
	}
	stop(cancel, events, done)
	if st, _ := os.Stat(devcloud.LayoutFor(dir).SecretsFile()); st.Mode().Perm() != 0o600 {
		t.Fatalf("secrets mode %v", st.Mode())
	}
}
