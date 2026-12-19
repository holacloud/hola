package image

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextHashAndIgnore(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(content), 0o644)
	}
	write("Dockerfile", "FROM scratch\n")
	write("main.go", "package main")
	write(".dockerignore", "# comment\nnode_modules\n**/*.log\n!keep.log\n/tmp\n")
	h1, err := ContextHash(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"node_modules/x/y.js", "a/b/c.log", "x.log", "tmp/z", ".git/HEAD"} {
		write(f, "ignored")
	}
	if h2, _ := ContextHash(dir); h2 != h1 {
		t.Fatal("ignored files changed the hash")
	}
	write("keep.log", "kept")
	h3, _ := ContextHash(dir)
	if h3 == h1 {
		t.Fatal("a negated pattern must be part of the context")
	}
	write("main.go", "package main // v2")
	if h4, _ := ContextHash(dir); h4 == h3 {
		t.Fatal("a source change must change the hash")
	}
	tag, _ := BuildTag(dir)
	if !strings.HasPrefix(tag, "build-") || len(tag) != len("build-")+16 {
		t.Fatalf("tag %s", tag)
	}
	if ImageTag("nginx:1.27") == ImageTag("nginx:1.28") || !strings.HasPrefix(ImageTag("x"), "img-") {
		t.Fatal("image tags")
	}
}

func TestLayoutWithoutIndex(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	data := []byte("{}")
	tw.WriteHeader(&tar.Header{Name: "manifest.json", Size: int64(len(data)), Mode: 0o644, Typeflag: tar.TypeReg})
	tw.Write(data)
	tw.Close()
	l, err := Extract(&buf)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, _, _, err := l.Manifest(); err == nil || !strings.Contains(err.Error(), "Docker 25") {
		t.Fatalf("legacy docker save: %v", err)
	}
}

// TestDockerExportIntegration exports a real image with the docker CLI:
// HOLA_DOCKER_IT=<local image, e.g. alpine:3.25> go test ./internal/image/
func TestDockerExportIntegration(t *testing.T) {
	ref := os.Getenv("HOLA_DOCKER_IT")
	if ref == "" {
		t.Skip("HOLA_DOCKER_IT not set")
	}
	rc, err := (&CLI{}).Export(t.Context(), Source{Image: ref})
	if err != nil {
		t.Fatal(err)
	}
	l, err := Extract(rc)
	if cerr := rc.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	body, mediaType, m, err := l.Manifest()
	if err != nil || len(body) == 0 || mediaType == "" || len(m.Layers) == 0 {
		t.Fatalf("manifest: %v %s %+v", err, mediaType, m)
	}
}
