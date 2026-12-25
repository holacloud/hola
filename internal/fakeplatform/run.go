package fakeplatform

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/holacloud/hola/internal/image"
)

// RunService is a run service of the fake (secret values are kept to check
// them in tests; the API never returns them).
type RunService struct {
	Repository     string
	Suspended      bool
	Desired        map[string]any
	Deployments    []*RunDeployment
	Active         string
	Secrets        map[string]string
	SecretsPending bool
}

// RunDeployment of the fake: running at once unless FailDeploys.
type RunDeployment struct {
	ID, Reference, Digest, Status, Error string
	Config                               map[string]any
	CreatedAt                            time.Time
}

type storedManifest struct {
	body      []byte
	mediaType string
}

func defaultRunConfig() map[string]any {
	return map[string]any{"internal_port": 8080.0, "cpus": 0.5, "memory_bytes": float64(512 << 20), "image_quota_bytes": 0.0,
		"env": map[string]any{}, "files": []any{}, "volumes": []any{}, "startup_timeout_seconds": 60.0, "stability_seconds": 3.0, "drain_seconds": 30.0}
}

func copyMap(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	json.Unmarshal(b, &out)
	return out
}

func (s *RunService) json() map[string]any {
	deps := []map[string]any{}
	for _, d := range s.Deployments {
		deps = append(deps, map[string]any{"id": d.ID, "digest": d.Digest, "reference": d.Reference, "config": d.Config, "status": d.Status, "error": d.Error, "created_at": d.CreatedAt})
	}
	names := []string{}
	for k := range s.Secrets {
		names = append(names, k)
	}
	sort.Strings(names)
	project, _, _ := strings.Cut(s.Repository, "/")
	return map[string]any{"repository": s.Repository, "suspended": s.Suspended, "project_id": project, "desired_config": s.Desired,
		"active_deployment_id": s.Active, "deployments": deps, "events": []any{}, "secret_env": names, "secrets_pending": s.SecretsPending}
}

func (f *Fake) runService(repo string) *RunService {
	for _, s := range f.RunServices {
		if s.Repository == repo {
			return s
		}
	}
	return nil
}

func (f *Fake) newRunService(repo string) *RunService {
	s := &RunService{Repository: repo, Desired: defaultRunConfig(), Secrets: map[string]string{}}
	f.RunServices = append(f.RunServices, s)
	return s
}

// queue adds a deployment of reference with the desired config.
func (f *Fake) queue(s *RunService, reference, digest string) *RunDeployment {
	d := &RunDeployment{ID: fmt.Sprintf("%032x", f.seqNext()), Reference: reference, Digest: digest, Config: copyMap(s.Desired), CreatedAt: time.Now().UTC()}
	s.Deployments = append(s.Deployments, d)
	if f.FailDeploys {
		d.Status, d.Error = "failed", "container exited: boom"
		return d
	}
	for _, old := range s.Deployments {
		if old.Status == "running" {
			old.Status = "retired"
		}
	}
	d.Status = "running"
	s.Active = d.ID
	s.SecretsPending = false
	return d
}

func (f *Fake) seqNext() int {
	f.seq++
	return f.seq
}

func runError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (f *Fake) serveRun(w http.ResponseWriter, r *http.Request, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	if strings.HasPrefix(p, "/v2/") {
		f.serveRegistry(w, r, body)
		return
	}
	if !f.RunAPI {
		writeJSON(w, 401, map[string]any{"error": map[string]string{"code": "unauthenticated", "message": "authentication required"}})
		return
	}
	if p == "/api/services" && r.Method == "GET" {
		out := []map[string]any{}
		for _, s := range f.RunServices {
			out = append(out, s.json())
		}
		writeJSON(w, 200, map[string]any{"services": out})
		return
	}
	if p == "/api/plan" && r.Method == "GET" {
		switch {
		case f.RunPlanStatus != 0:
			writeJSON(w, f.RunPlanStatus, map[string]any{"code": "plan_unavailable", "message": "plan unavailable"})
		case f.RunPlan == nil:
			writeJSON(w, 403, map[string]any{"error": map[string]string{"code": "forbidden", "message": "repository is required"}})
		default:
			writeJSON(w, 200, f.RunPlan)
		}
		return
	}
	repo := r.URL.Query().Get("repository")
	var req struct {
		Repository string          `json:"repository"`
		Config     json.RawMessage `json:"config"`
		Secret     map[string]string
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			runError(w, 400, err.Error())
			return
		}
		if req.Repository != "" {
			repo = req.Repository
		}
	}
	if !strings.HasPrefix(repo, f.ProjectID+"/") {
		writeJSON(w, 403, map[string]any{"error": map[string]string{"code": "forbidden", "message": "repository of another project"}})
		return
	}
	s := f.runService(repo)
	if s == nil && !(p == "/api/service/create" && r.Method == "POST") {
		runError(w, 404, "service or deployment not found")
		return
	}
	switch {
	case p == "/api/service" && r.Method == "GET":
		writeJSON(w, 200, s.json())
	case p == "/api/service/create" && r.Method == "POST":
		if s != nil {
			runError(w, 409, "conflict: service already exists")
			return
		}
		writeJSON(w, 200, f.newRunService(repo).json())
	case p == "/api/service/config" && r.Method == "PUT":
		var cfg map[string]any
		if err := json.Unmarshal(req.Config, &cfg); err != nil || cfg == nil {
			runError(w, 400, "config is required")
			return
		}
		if port, _ := cfg["internal_port"].(float64); port < 1 || port > 65535 {
			runError(w, 400, "internal_port must be between 1 and 65535")
			return
		}
		env, _ := cfg["env"].(map[string]any)
		for k := range env {
			if _, ok := s.Secrets[k]; ok {
				runError(w, 409, fmt.Sprintf("conflict: %q is a secret", k))
				return
			}
		}
		s.Desired = cfg
		writeJSON(w, 200, s.json())
	case p == "/api/service/deploy" && r.Method == "POST":
		if s.Suspended {
			runError(w, 409, "service is suspended; resume it before deploying")
			return
		}
		if len(s.Deployments) == 0 {
			runError(w, 409, "conflict: service has no image; push one first")
			return
		}
		last := s.Deployments[len(s.Deployments)-1]
		for _, d := range s.Deployments {
			if d.ID == s.Active {
				last = d
			}
		}
		d := f.queue(s, last.Reference, last.Digest)
		writeJSON(w, 200, map[string]any{"id": d.ID, "reference": d.Reference, "status": d.Status, "config": d.Config})
	case p == "/api/service/stop" && r.Method == "POST":
		s.Suspended = true
		for _, d := range s.Deployments {
			if d.Status == "running" || d.Status == "queued" || d.Status == "starting" {
				d.Status = "stopped"
			}
		}
		writeJSON(w, 200, s.json())
	case p == "/api/service/resume" && r.Method == "POST":
		s.Suspended = false
		writeJSON(w, 200, s.json())
	case p == "/api/service/secrets" && r.Method == "PUT":
		if len(req.Secret) == 0 {
			runError(w, 400, "secret is required")
			return
		}
		env, _ := s.Desired["env"].(map[string]any)
		for k := range req.Secret {
			if !envNameRe.MatchString(k) {
				runError(w, 400, fmt.Sprintf("invalid secret key %q", k))
				return
			}
			if _, ok := env[k]; ok {
				runError(w, 409, fmt.Sprintf("conflict: %q is an environment variable; remove it from env first", k))
				return
			}
		}
		for k, v := range req.Secret {
			s.Secrets[k] = v
		}
		s.SecretsPending = s.Active != ""
		writeJSON(w, 200, s.json())
	case p == "/api/service/secrets" && r.Method == "DELETE":
		key := r.URL.Query().Get("key")
		if _, ok := s.Secrets[key]; ok {
			delete(s.Secrets, key)
			s.SecretsPending = s.Active != ""
		}
		writeJSON(w, 200, s.json())
	default:
		runError(w, 404, "service or deployment not found")
	}
}

var (
	blobRe     = regexp.MustCompile(`^/v2/(.+)/blobs/(sha256:[a-f0-9]{64})$`)
	uploadRe   = regexp.MustCompile(`^/v2/(.+)/blobs/uploads/$`)
	manifestRe = regexp.MustCompile(`^/v2/(.+)/manifests/([^/]+)$`)
)

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// serveRegistry is the subset of the docker registry API hola uses
// (monolithic uploads).
func (f *Fake) serveRegistry(w http.ResponseWriter, r *http.Request, body []byte) {
	p := r.URL.Path
	repoOK := func(repo string) bool { return strings.HasPrefix(repo, f.ProjectID+"/") }
	if m := blobRe.FindStringSubmatch(p); m != nil {
		if !repoOK(m[1]) {
			w.WriteHeader(403)
			return
		}
		if _, ok := f.Blobs[m[2]]; !ok {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(200)
		return
	}
	if m := uploadRe.FindStringSubmatch(p); m != nil && r.Method == "POST" {
		if !repoOK(m[1]) {
			w.WriteHeader(403)
			return
		}
		d := r.URL.Query().Get("digest")
		if d == "" || digestOf(body) != d {
			w.WriteHeader(400)
			return
		}
		f.Blobs[d] = body
		w.WriteHeader(201)
		return
	}
	m := manifestRe.FindStringSubmatch(p)
	if m == nil || !repoOK(m[1]) {
		w.WriteHeader(404)
		return
	}
	repo, ref := m[1], m[2]
	switch r.Method {
	case "GET", "HEAD":
		sm, ok := f.Manifests[repo+":"+ref]
		if !ok {
			runError(w, 404, "manifest unknown")
			return
		}
		w.Header().Set("Content-Type", sm.mediaType)
		w.WriteHeader(200)
		if r.Method == "GET" {
			w.Write(sm.body)
		}
	case "PUT":
		var man struct {
			Config struct{ Digest string }   `json:"config"`
			Layers []struct{ Digest string } `json:"layers"`
		}
		if json.Unmarshal(body, &man) != nil || man.Config.Digest == "" {
			w.WriteHeader(400)
			return
		}
		for _, d := range append([]string{man.Config.Digest}, func() []string {
			var out []string
			for _, l := range man.Layers {
				out = append(out, l.Digest)
			}
			return out
		}()...) {
			if _, ok := f.Blobs[d]; !ok {
				runError(w, 400, "blob unknown "+d)
				return
			}
		}
		s := f.runService(repo)
		if s != nil && s.Suspended {
			runError(w, 409, "service is suspended")
			return
		}
		f.Manifests[repo+":"+ref] = storedManifest{body: body, mediaType: r.Header.Get("Content-Type")}
		if s == nil {
			s = f.newRunService(repo)
		}
		f.queue(s, ref, digestOf(body))
		w.WriteHeader(201)
	default:
		w.WriteHeader(405)
	}
}

// RunServiceByName returns the run service <project>/<name>.
func (f *Fake) RunServiceByName(name string) *RunService {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runService(f.ProjectID + "/" + name)
}

// Docker is a fake image.Docker: it exports a small OCI layout whose layer
// depends on the source (build directory hash or image reference).
type Docker struct {
	Exports []image.Source
}

// Export returns a docker save tar (OCI layout) of a synthetic image.
func (d *Docker) Export(ctx context.Context, src image.Source) (io.ReadCloser, error) {
	d.Exports = append(d.Exports, src)
	content := "image " + src.Image
	if src.Build != "" {
		h, err := image.ContextHash(src.Build)
		if err != nil {
			return nil, err
		}
		content = "build " + h
	}
	return io.NopCloser(bytes.NewReader(OCITar(content))), nil
}

// OCITar builds a docker save tar (OCI layout) with one layer holding
// content, behind an index (like Docker with the containerd store).
func OCITar(content string) []byte {
	layer := []byte("layer:" + content)
	config := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":["` + digestOf(layer) + `"]}}`)
	manifest := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"` + digestOf(config) + `","size":` + fmt.Sprint(len(config)) + `},"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":"` + digestOf(layer) + `","size":` + fmt.Sprint(len(layer)) + `}]}`)
	missing := strings.Repeat("0", 64)
	index := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:` + missing + `","size":10,"platform":{"os":"linux","architecture":"arm64"}},` +
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + digestOf(manifest) + `","size":` + fmt.Sprint(len(manifest)) + `,"platform":{"os":"linux","architecture":"amd64"}}]}`)
	top := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.index.v1+json","digest":"` + digestOf(index) + `","size":` + fmt.Sprint(len(index)) + `}]}`)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name string, data []byte) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg})
		tw.Write(data)
	}
	for _, b := range [][]byte{layer, config, manifest, index} {
		add("blobs/sha256/"+strings.TrimPrefix(digestOf(b), "sha256:"), b)
	}
	add("index.json", top)
	add("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	tw.Close()
	return buf.Bytes()
}
