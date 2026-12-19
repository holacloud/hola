package devcloud

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/holacloud/hola/internal/platform"
)

func code(err error) string {
	var pe *platform.Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func TestNewPorts(t *testing.T) {
	p, err := NewPorts(DefaultPortBase)
	if err != nil {
		t.Fatal(err)
	}
	if p.Glue != 18000 || p.InceptionDB != 18001 || p.Files != 18002 || p.Lambdas != 18003 || p.LambdasSvc != 18004 || p.Logs != 18005 {
		t.Fatalf("layout: %+v", p)
	}
	seen := map[int]bool{}
	for _, port := range p.Listening() {
		if seen[port] || port < p.Base || port >= p.Base+PortSpan {
			t.Fatalf("port %d out of the range or repeated", port)
		}
		seen[port] = true
	}
	if ep := p.Endpoint(); ep.Domain != "localhost" || ep.Scheme != "http" || ep.Port != "18000" || ep.URL("lambda") != "http://lambda.localhost:18000" {
		t.Fatalf("endpoint: %+v", ep)
	}
	for _, bad := range []int{80, 1023, 18991, 19000, 19500, 19999, 65530} {
		if _, err := NewPorts(bad); code(err) != "usage" {
			t.Errorf("base %d: want usage error, got %v", bad, err)
		}
	}
	for _, ok := range []int{1024, 18100, 18990, 20000} {
		if _, err := NewPorts(ok); err != nil {
			t.Errorf("base %d: %v", ok, err)
		}
	}
}

func TestCheckFree(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port
	p := Ports{Base: busy, Glue: busy}
	if err := p.CheckFree(); code(err) != "port_in_use" || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("want port_in_use, got %v", err)
	}
	ln.Close()
	if err := p.CheckFree(); err != nil {
		t.Fatalf("free port: %v", err)
	}
}

func TestLabel(t *testing.T) {
	for in, want := range map[string]string{
		"secuenciador": "secuenciador", "Mi Web_2": "mi-web-2", "--x--": "x", "": "app", "ñ": "app",
		strings.Repeat("a", 70): strings.Repeat("a", 63),
	} {
		if got := Label(in); got != want {
			t.Errorf("Label(%q) = %q, want %q", in, got, want)
		}
	}
	if AppHost("Shop") != "shop.localhost" {
		t.Fatal(AppHost("Shop"))
	}
	for host, want := range map[string]bool{"localhost": true, "a.localhost": true, "A.LOCALHOST.": true, "127.0.0.1": true, "::1": true, "localhost.evil.com": false, "10.0.0.1": false, "hola.cloud": false} {
		if IsLoopbackHost(host) != want {
			t.Errorf("IsLoopbackHost(%q) != %v", host, want)
		}
	}
}

func TestLayoutStateAndSecrets(t *testing.T) {
	l := LayoutFor(t.TempDir())
	if err := l.Ensure(); err != nil {
		t.Fatal(err)
	}
	gi, err := os.ReadFile(filepath.Join(l.Root, ".gitignore"))
	if err != nil || !strings.Contains(string(gi), "\n*\n") {
		t.Fatalf(".gitignore: %q %v", gi, err)
	}
	if st, err := os.Stat(l.Root); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("root mode: %v %v", st.Mode(), err)
	}

	sec, err := l.LoadSecrets()
	if err != nil || sec.Services == nil || sec.APIKey != nil {
		t.Fatalf("empty secrets: %+v %v", sec, err)
	}
	sec.APIKey = &platform.Credentials{APIKey: "k", APISecret: "s"}
	if err := l.SaveSecrets(sec); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(l.SecretsFile()); st.Mode().Perm() != 0o600 {
		t.Fatalf("secrets mode %v", st.Mode())
	}
	again, _ := l.LoadSecrets()
	if again.APIKey == nil || again.APIKey.APISecret != "s" {
		t.Fatalf("reload: %+v", again)
	}

	// not running: no state file
	if _, err := l.Running(); code(err) != "dev_not_running" {
		t.Fatalf("no state: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	st := &State{PID: os.Getpid(), Ports: Ports{Base: port, Glue: port}, ProjectID: "project-x"}
	if err := l.SaveState(st); err != nil {
		t.Fatal(err)
	}
	got, err := l.Running()
	if err != nil || got.ProjectID != "project-x" || got.Endpoint().Port != st.Endpoint().Port {
		t.Fatalf("running: %+v %v", got, err)
	}
	// a dead hola dev (stale state file)
	st.PID = 1 << 30
	_ = l.SaveState(st)
	if _, err := l.Running(); code(err) != "dev_not_running" {
		t.Fatalf("dead pid: %v", err)
	}
	// Glue not answering
	st.PID = os.Getpid()
	_ = l.SaveState(st)
	ln.Close()
	if _, err := l.Running(); code(err) != "dev_not_running" {
		t.Fatalf("closed port: %v", err)
	}
	l.RemoveState()
	if _, err := os.Stat(l.StateFile()); !os.IsNotExist(err) {
		t.Fatal("state not removed")
	}
}

func TestSignUserToken(t *testing.T) {
	priv, pub, err := GenerateIdentityKey()
	if err != nil {
		t.Fatal(err)
	}
	kid, pubB64, _ := strings.Cut(pub, ":")
	if !strings.HasPrefix(priv, kid+":") {
		t.Fatalf("kids differ: %s %s", priv, pub)
	}
	now := time.Unix(1700000000, 0)
	tok, err := signUserToken(priv, "user-platform-ops", "inceptiondb.localhost", now)
	if err != nil {
		t.Fatal(err)
	}
	// hola1.<payload>.<sig>, signature over "hola1.<payload>"
	i := strings.LastIndex(tok, ".")
	if !strings.HasPrefix(tok, "hola1.") || i < 6 {
		t.Fatalf("format: %s", tok)
	}
	key, _ := base64.StdEncoding.DecodeString(pubB64)
	sig, _ := b64url.DecodeString(tok[i+1:])
	if !ed25519.Verify(ed25519.PublicKey(key), []byte(tok[:i]), sig) {
		t.Fatal("bad signature")
	}
	payload, _ := b64url.DecodeString(strings.TrimPrefix(tok[:i], "hola1."))
	var id map[string]any
	if err := json.Unmarshal(payload, &id); err != nil {
		t.Fatal(err)
	}
	if id["kid"] != kid || id["kind"] != "user" || id["sub"] != "user-platform-ops" || id["aud"] != "inceptiondb.localhost" || id["iss"] != "glue" ||
		id["iat"].(float64) != 1700000000 || id["exp"].(float64) != 1700000300 {
		t.Fatalf("payload: %v", id)
	}
	if _, err := signUserToken("bad", "u", "a", now); err == nil {
		t.Fatal("malformed key accepted")
	}
}

func TestFindBinaries(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	dir := t.TempDir()
	for _, b := range Binaries[:2] {
		if err := os.WriteFile(filepath.Join(dir, b.Name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_, err := FindBinaries(dir)
	if code(err) != "platform_binaries_missing" || !strings.Contains(err.Error(), "lambdas") || strings.Contains(err.Error(), "glue2,") {
		t.Fatalf("missing: %v", err)
	}
	if !strings.Contains(platform.AsError(err).Hint, "hola dev install") {
		t.Fatalf("hint: %v", platform.AsError(err).Hint)
	}
	for _, b := range Binaries {
		_ = os.WriteFile(filepath.Join(dir, b.Name), []byte("#!/bin/sh\n"), 0o755)
	}
	t.Setenv("HOLA_DEV_BIN", dir)
	found, err := FindBinaries("")
	if err != nil || found["glue2"] != filepath.Join(dir, "glue2") || len(found) != len(Binaries) {
		t.Fatalf("HOLA_DEV_BIN: %v %v", found, err)
	}
	// PATH is the last resort (no explicit directory)
	t.Setenv("HOLA_DEV_BIN", "")
	t.Setenv("PATH", dir)
	if found, err := FindBinaries(""); err != nil || found["files"] != filepath.Join(dir, "files") {
		t.Fatalf("PATH: %v %v", found, err)
	}
	// the default install directory comes before PATH
	def := DefaultBinDir()
	_ = os.MkdirAll(def, 0o755)
	_ = os.WriteFile(filepath.Join(def, "glue2"), []byte("#!/bin/sh\n"), 0o755)
	if found, _ := FindBinaries(""); found["glue2"] != filepath.Join(def, "glue2") || found["files"] != filepath.Join(dir, "files") {
		t.Fatalf("default dir first: %v", found)
	}
}

func TestInstallChecksSource(t *testing.T) {
	if err := Install(context.Background(), "", t.TempDir(), nil); code(err) != "usage" {
		t.Fatalf("no src: %v", err)
	}
	if err := Install(context.Background(), t.TempDir(), t.TempDir(), nil); code(err) != "usage" && code(err) != "go_not_found" {
		t.Fatalf("empty src: %v", err)
	}
}

func TestRedactArgs(t *testing.T) {
	got := strings.Join(redactArgs([]string{"-addr", "x", "-inception.apisecret", "S", "-identity.privatekey", "P", "-inception.apikey", "K"}), " ")
	if strings.Contains(got, "S ") || strings.HasSuffix(got, "K") || strings.Contains(got, " P") || !strings.Contains(got, "-addr x") {
		t.Fatalf("redacted: %s", got)
	}
}
