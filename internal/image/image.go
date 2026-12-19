// Package image gets container images to run's registry without `docker
// push`: the image is built (or pulled) with the docker CLI, exported with
// `docker save` (OCI layout) and its blobs and manifest are uploaded to
// run.<domain>/v2 with the project API key (HTTP Basic through Glue). No
// docker login, no change to the user's docker configuration.
//
// Tags are content addressed so that deploys are idempotent: build-<hash of
// the build context>, img-<hash of the image reference>.
package image

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/holacloud/hola/internal/platform"
)

// BuildTag is the tag of an image built from a directory: build-<16 hex of
// the hash of the build context>.
func BuildTag(dir string) (string, error) {
	h, err := ContextHash(dir)
	if err != nil {
		return "", err
	}
	return "build-" + h[:16], nil
}

// ImageTag is the tag of an image taken from a reference: img-<16 hex of the
// hash of the reference>. A mutable tag (latest) that changes content is not
// detected: use versions or digests.
func ImageTag(ref string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(ref)))
	return "img-" + hex.EncodeToString(sum[:])[:16]
}

// ContextHash hashes the build context: every file not excluded by
// .dockerignore (and not under .git), with its path and mode.
func ContextHash(dir string) (string, error) {
	ignore := readIgnore(filepath.Join(dir, ".dockerignore"))
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == ".git" || (rel != "Dockerfile" && rel != ".dockerignore" && ignore.match(rel)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, rel := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		st, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%o\x00", rel, st.Mode()&(fs.ModeType|0o111))
		switch {
		case st.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return "", err
			}
			io.WriteString(h, target)
		case st.Mode().IsRegular():
			f, err := os.Open(p)
			if err != nil {
				return "", err
			}
			_, err = io.Copy(h, f)
			f.Close()
			if err != nil {
				return "", err
			}
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type ignoreRule struct {
	pattern string
	negate  bool
}

type ignoreRules []ignoreRule

// readIgnore reads the patterns of a .dockerignore (comments, ! negations,
// leading / and ./ are handled; ** matches any number of directories).
func readIgnore(p string) ignoreRules {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var rules ignoreRules
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := ignoreRule{}
		if strings.HasPrefix(line, "!") {
			r.negate = true
			line = strings.TrimSpace(line[1:])
		}
		line = strings.TrimPrefix(path.Clean("/"+line), "/")
		if line == "" {
			continue
		}
		r.pattern = line
		rules = append(rules, r)
	}
	return rules
}

// match tells whether rel (or one of its parent directories) is excluded.
func (rules ignoreRules) match(rel string) bool {
	excluded := false
	for _, r := range rules {
		if matchPattern(r.pattern, rel) {
			excluded = !r.negate
		}
	}
	return excluded
}

func matchPattern(pattern, rel string) bool {
	// a pattern matches the path or any parent directory of it
	for p := rel; p != "." && p != ""; p = path.Dir(p) {
		if globMatch(strings.Split(pattern, "/"), strings.Split(p, "/")) {
			return true
		}
		if !strings.Contains(p, "/") {
			break
		}
	}
	return false
}

func globMatch(pat, segs []string) bool {
	if len(pat) == 0 {
		return len(segs) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(segs); i++ {
			if globMatch(pat[1:], segs[i:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 {
		return false
	}
	ok, err := path.Match(pat[0], segs[0])
	return err == nil && ok && globMatch(pat[1:], segs[1:])
}

// ---- docker ----

// Source of an image to export.
type Source struct {
	Build string // absolute directory with a Dockerfile
	Image string // image reference
	Tag   string // tag for the built image (hola-build/<name>:<tag>)
	Name  string // container name
}

// Docker builds or pulls images and exports them (`docker save`).
type Docker interface {
	Export(ctx context.Context, src Source) (io.ReadCloser, error)
}

// CLI is Docker through the docker command line.
type CLI struct {
	// Command is the docker binary (default $HOLA_DOCKER or docker).
	Command string
	// Log receives the output of docker build/pull (nil: kept only for
	// errors).
	Log io.Writer
}

func (d *CLI) command() string {
	if d.Command != "" {
		return d.Command
	}
	if c := os.Getenv("HOLA_DOCKER"); c != "" {
		return c
	}
	return "docker"
}

// tail keeps the last bytes of an output for error messages.
type tail struct{ buf []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > 4096 {
		t.buf = t.buf[len(t.buf)-4096:]
	}
	return len(p), nil
}

func (d *CLI) run(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, d.command(), args...)
	t := &tail{}
	var out io.Writer = t
	if d.Log != nil {
		out = io.MultiWriter(t, d.Log)
	}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return platform.Errorf("docker_not_found", "install docker (or set HOLA_DOCKER) to deploy containers with build or image; tag deploys need no docker", "%s not found", d.command())
		}
		return platform.Errorf("docker_failed", "fix the image or the Dockerfile; the output of docker is in the message", "docker %s: %v: %s", args[0], err, strings.TrimSpace(string(t.buf)))
	}
	return nil
}

// Export builds (or pulls) the image and returns the output of docker save.
func (d *CLI) Export(ctx context.Context, src Source) (io.ReadCloser, error) {
	ref := src.Image
	if src.Build != "" {
		ref = "hola-build/" + src.Name + ":" + src.Tag
		if err := d.run(ctx, "build", "-t", ref, src.Build); err != nil {
			return nil, err
		}
	} else if err := d.run(ctx, "image", "inspect", "--format", "{{.Id}}", ref); err != nil {
		if e := platform.AsError(err); e.Code == "docker_not_found" {
			return nil, err
		}
		if err := d.run(ctx, "pull", ref); err != nil {
			return nil, err
		}
	}
	cmd := exec.CommandContext(ctx, d.command(), "save", ref)
	t := &tail{}
	cmd.Stderr = t
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, platform.Errorf("docker_not_found", "install docker (or set HOLA_DOCKER)", "%v", err)
	}
	return &waitCloser{ReadCloser: out, cmd: cmd, stderr: t}, nil
}

type waitCloser struct {
	io.ReadCloser
	cmd    *exec.Cmd
	stderr *tail
}

func (w *waitCloser) Close() error {
	io.Copy(io.Discard, w.ReadCloser)
	w.ReadCloser.Close()
	if err := w.cmd.Wait(); err != nil {
		return platform.Errorf("docker_failed", "", "docker save: %v: %s", err, strings.TrimSpace(string(w.stderr.buf)))
	}
	return nil
}

// ---- OCI layout -> registry ----

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	Platform  *struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	} `json:"platform,omitempty"`
}

type ociIndex struct {
	MediaType string       `json:"mediaType"`
	Manifests []descriptor `json:"manifests"`
}

type ociManifest struct {
	MediaType string       `json:"mediaType"`
	Config    descriptor   `json:"config"`
	Layers    []descriptor `json:"layers"`
}

const (
	mediaOCIIndex     = "application/vnd.oci.image.index.v1+json"
	mediaDockerList   = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaOCIManifest  = "application/vnd.oci.image.manifest.v1+json"
	maxTarEntry       = 8 << 30
	maxManifestLength = 4 << 20
)

// Layout is an extracted `docker save` (OCI layout) in a temporary dir.
type Layout struct {
	dir string
}

// Extract writes a docker save tar to a temporary directory (Close removes
// it).
func Extract(r io.Reader) (*Layout, error) {
	dir, err := os.MkdirTemp("", "hola-image-")
	if err != nil {
		return nil, err
	}
	l := &Layout{dir: dir}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			l.Close()
			return nil, fmt.Errorf("read docker save output: %w", err)
		}
		name := path.Clean("/" + h.Name)[1:]
		if h.Typeflag != tar.TypeReg || name == "" || h.Size > maxTarEntry {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			l.Close()
			return nil, err
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			l.Close()
			return nil, err
		}
		_, err = io.Copy(f, io.LimitReader(tr, h.Size))
		f.Close()
		if err != nil {
			l.Close()
			return nil, err
		}
	}
	return l, nil
}

// Close removes the files.
func (l *Layout) Close() error { return os.RemoveAll(l.dir) }

func (l *Layout) blobPath(digest string) (string, error) {
	algo, hexd, ok := strings.Cut(digest, ":")
	if !ok || algo != "sha256" || len(hexd) != 64 || strings.ContainsAny(hexd, "/.\\") {
		return "", fmt.Errorf("invalid digest %q", digest)
	}
	return filepath.Join(l.dir, "blobs", algo, hexd), nil
}

func (l *Layout) readBlob(digest string) ([]byte, error) {
	p, err := l.blobPath(digest)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if st.Size() > maxManifestLength {
		return nil, fmt.Errorf("blob %s is too large for a manifest", digest)
	}
	return os.ReadFile(p)
}

func (l *Layout) hasBlob(digest string) bool {
	p, err := l.blobPath(digest)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// Manifest finds the image manifest of the layout: index.json, through
// nested indexes, to the manifest whose blobs are present (preferring
// linux/<this architecture>).
func (l *Layout) Manifest() ([]byte, string, *ociManifest, error) {
	data, err := os.ReadFile(filepath.Join(l.dir, "index.json"))
	if err != nil {
		return nil, "", nil, fmt.Errorf("docker save produced no index.json (OCI layout): Docker 25 or later is required")
	}
	var idx ociIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, "", nil, fmt.Errorf("index.json: %w", err)
	}
	return l.resolve(idx.Manifests, 0)
}

func (l *Layout) resolve(descs []descriptor, depth int) ([]byte, string, *ociManifest, error) {
	if depth > 4 {
		return nil, "", nil, fmt.Errorf("image index nested too deep")
	}
	sort.SliceStable(descs, func(i, j int) bool { return platformRank(descs[i]) < platformRank(descs[j]) })
	for _, d := range descs {
		if !l.hasBlob(d.Digest) {
			continue
		}
		body, err := l.readBlob(d.Digest)
		if err != nil {
			return nil, "", nil, err
		}
		switch d.MediaType {
		case mediaOCIIndex, mediaDockerList:
			var idx ociIndex
			if err := json.Unmarshal(body, &idx); err != nil {
				return nil, "", nil, err
			}
			if b, mt, m, err := l.resolve(idx.Manifests, depth+1); err == nil {
				return b, mt, m, nil
			}
			continue
		}
		var m ociManifest
		if err := json.Unmarshal(body, &m); err != nil || m.Config.Digest == "" {
			continue
		}
		complete := l.hasBlob(m.Config.Digest)
		for _, layer := range m.Layers {
			complete = complete && l.hasBlob(layer.Digest)
		}
		if !complete {
			continue
		}
		mt := d.MediaType
		if mt == "" {
			mt = m.MediaType
		}
		if mt == "" {
			mt = mediaOCIManifest
		}
		return body, mt, &m, nil
	}
	return nil, "", nil, fmt.Errorf("the image has no complete manifest in the docker save output")
}

func platformRank(d descriptor) int {
	if d.Platform == nil {
		return 1
	}
	if d.Platform.OS == "linux" && d.Platform.Architecture == runtime.GOARCH {
		return 0
	}
	if d.Platform.Architecture == "unknown" {
		return 3 // attestations
	}
	return 2
}

// Upload sends the blobs the registry lacks and the manifest under tag
// (which makes run queue a deployment). progress may be nil.
func Upload(ctx context.Context, c *platform.Client, repository, tag string, l *Layout, progress func(string)) (string, error) {
	body, mediaType, m, err := l.Manifest()
	if err != nil {
		return "", err
	}
	blobs := append([]descriptor{m.Config}, m.Layers...)
	for _, b := range blobs {
		has, err := c.HasBlob(ctx, repository, b.Digest)
		if err != nil {
			return "", err
		}
		if has {
			continue
		}
		p, err := l.blobPath(b.Digest)
		if err != nil {
			return "", err
		}
		f, err := os.Open(p)
		if err != nil {
			return "", err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return "", err
		}
		if progress != nil {
			progress(fmt.Sprintf("upload %s (%d bytes)", b.Digest[:19], st.Size()))
		}
		err = c.PutBlob(ctx, repository, b.Digest, f, st.Size())
		f.Close()
		if err != nil {
			return "", err
		}
	}
	if err := c.PutManifest(ctx, repository, tag, mediaType, body); err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Push exports the image of src with docker and uploads it as
// repository:tag.
func Push(ctx context.Context, d Docker, c *platform.Client, repository, tag string, src Source, progress func(string)) error {
	rc, err := d.Export(ctx, src)
	if err != nil {
		return err
	}
	l, err := Extract(rc)
	if cerr := rc.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		if l != nil {
			l.Close()
		}
		return err
	}
	defer l.Close()
	_, err = Upload(ctx, c, repository, tag, l, progress)
	return err
}

// Retag stores the manifest of a tag already in the registry again under
// the same tag: run queues a deployment of it.
func Retag(ctx context.Context, c *platform.Client, repository, tag string) error {
	body, mediaType, err := c.GetManifest(ctx, repository, tag)
	if platform.IsStatus(err, 404) {
		return platform.Errorf("tag_not_found", "push the image first (or use build/image)", "tag %s is not in the registry of %s", tag, repository)
	}
	if err != nil {
		return err
	}
	if mediaType == "" {
		mediaType = mediaOCIManifest
	}
	return c.PutManifest(ctx, repository, tag, mediaType, body)
}
