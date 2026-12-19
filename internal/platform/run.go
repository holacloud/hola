package platform

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ---- run (containers) ----
//
// A run service is the docker repository <project-id>/<name>. Its desired
// config (port, cpus, memory, env...) is applied by the next deployment; a
// push of a manifest to the registry (/v2) or POST /api/service/deploy
// queues one. Secrets are per service and write-only (only their names are
// returned).

// RunConfig is the part of run's config hola manages. Raw keeps every field
// (files, volumes, timeouts...) so that a PUT sends them back untouched.
type RunConfig struct {
	InternalPort          int               `json:"internal_port"`
	CPUs                  float64           `json:"cpus"`
	MemoryBytes           int64             `json:"memory_bytes"`
	Env                   map[string]string `json:"env"`
	StartupTimeoutSeconds int               `json:"startup_timeout_seconds"`
	StabilitySeconds      int               `json:"stability_seconds"`

	Raw map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON keeps the raw fields.
func (c *RunConfig) UnmarshalJSON(b []byte) error {
	type plain RunConfig
	if err := json.Unmarshal(b, (*plain)(c)); err != nil {
		return err
	}
	return json.Unmarshal(b, &c.Raw)
}

// MarshalJSON writes the raw fields with the managed ones replaced.
func (c RunConfig) MarshalJSON() ([]byte, error) {
	out := map[string]any{}
	for k, v := range c.Raw {
		out[k] = v
	}
	env := c.Env
	if env == nil {
		env = map[string]string{}
	}
	out["internal_port"] = c.InternalPort
	out["cpus"] = c.CPUs
	out["memory_bytes"] = c.MemoryBytes
	out["env"] = env
	if c.StartupTimeoutSeconds != 0 {
		out["startup_timeout_seconds"] = c.StartupTimeoutSeconds
	}
	if _, ok := c.Raw["stability_seconds"]; ok || c.StabilitySeconds != 0 {
		out["stability_seconds"] = c.StabilitySeconds
	}
	return json.Marshal(out)
}

// RunDeployment of a service.
type RunDeployment struct {
	ID        string    `json:"id"`
	Digest    string    `json:"digest"`
	Reference string    `json:"reference"`
	Config    RunConfig `json:"config"`
	Status    string    `json:"status"` // queued, starting, running, failed, retired, stopped
	Error     string    `json:"error"`
	CreatedAt time.Time `json:"created_at"`
}

// RunService is a run service (secret values are never returned).
type RunService struct {
	Repository         string          `json:"repository"`
	Suspended          bool            `json:"suspended"`
	ProjectID          string          `json:"project_id"`
	DesiredConfig      RunConfig       `json:"desired_config"`
	ActiveDeploymentID string          `json:"active_deployment_id"`
	Deployments        []RunDeployment `json:"deployments"`
	SecretEnv          []string        `json:"secret_env"`
	SecretsPending     bool            `json:"secrets_pending"`
}

// Name of the service inside its project (<project-id>/<name> -> name).
func (s RunService) Name() string {
	_, name, ok := strings.Cut(s.Repository, "/")
	if !ok {
		return s.Repository
	}
	return name
}

// Deployment returns the deployment with that id.
func (s RunService) Deployment(id string) *RunDeployment {
	for i := range s.Deployments {
		if s.Deployments[i].ID == id {
			return &s.Deployments[i]
		}
	}
	return nil
}

// Current is the deployment that serves (or will serve) the service: the
// newest one queued, starting or running, else the active one.
func (s RunService) Current() *RunDeployment {
	for i := len(s.Deployments) - 1; i >= 0; i-- {
		switch s.Deployments[i].Status {
		case "queued", "starting", "running":
			return &s.Deployments[i]
		}
	}
	return nil
}

// LastFailed returns the newest deployment when it failed.
func (s RunService) LastFailed() *RunDeployment {
	if n := len(s.Deployments); n > 0 && s.Deployments[n-1].Status == "failed" {
		return &s.Deployments[n-1]
	}
	return nil
}

func (c *Client) ListRunServices(ctx context.Context) ([]RunService, error) {
	var out struct {
		Services []RunService `json:"services"`
	}
	_, err := c.Do(ctx, Request{Service: ServiceRun, Method: http.MethodGet, Path: "/api/services"}, &out)
	return out.Services, err
}

func (c *Client) GetRunService(ctx context.Context, repository string) (*RunService, error) {
	var out RunService
	_, err := c.Do(ctx, Request{Service: ServiceRun, Method: http.MethodGet, Path: "/api/service", Query: url.Values{"repository": {repository}}}, &out)
	return &out, err
}

func (c *Client) runPost(ctx context.Context, path string, body any, out any) error {
	_, err := c.Do(ctx, Request{Service: ServiceRun, Method: http.MethodPost, Path: path, Body: body}, out)
	return err
}

func (c *Client) CreateRunService(ctx context.Context, repository string) error {
	return c.runPost(ctx, "/api/service/create", map[string]string{"repository": repository}, nil)
}

func (c *Client) SetRunConfig(ctx context.Context, repository string, cfg RunConfig) error {
	_, err := c.Do(ctx, Request{Service: ServiceRun, Method: http.MethodPut, Path: "/api/service/config", Body: map[string]any{"repository": repository, "config": cfg}}, nil)
	return err
}

// DeployRunService redeploys the current image with the desired config.
func (c *Client) DeployRunService(ctx context.Context, repository string) (*RunDeployment, error) {
	var out RunDeployment
	err := c.runPost(ctx, "/api/service/deploy", map[string]string{"repository": repository}, &out)
	return &out, err
}

func (c *Client) StopRunService(ctx context.Context, repository string) error {
	return c.runPost(ctx, "/api/service/stop", map[string]string{"repository": repository}, nil)
}

func (c *Client) ResumeRunService(ctx context.Context, repository string) error {
	return c.runPost(ctx, "/api/service/resume", map[string]string{"repository": repository}, nil)
}

// SetRunSecrets upserts secrets (values are sent, never returned).
func (c *Client) SetRunSecrets(ctx context.Context, repository string, values map[string]string) error {
	_, err := c.Do(ctx, Request{Service: ServiceRun, Method: http.MethodPut, Path: "/api/service/secrets", Query: url.Values{"repository": {repository}}, Body: map[string]any{"secret": values}}, nil)
	return err
}

func (c *Client) DeleteRunSecret(ctx context.Context, repository, key string) error {
	_, err := c.Do(ctx, Request{Service: ServiceRun, Method: http.MethodDelete, Path: "/api/service/secrets", Query: url.Values{"repository": {repository}, "key": {key}}}, nil)
	return err
}

// ---- run registry (/v2, HTTP Basic with the API key through Glue) ----

// Manifest media types accepted when reading a manifest back.
var manifestAccept = strings.Join([]string{
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
}, ", ")

func registryPath(repository string) string { return "/v2/" + PathEscape(repository) }

// HasBlob tells whether the registry has a blob of the repository.
func (c *Client) HasBlob(ctx context.Context, repository, digest string) (bool, error) {
	_, _, err := c.DoRaw(ctx, Request{Service: ServiceRun, Method: http.MethodHead, Path: registryPath(repository) + "/blobs/" + digest, Basic: true})
	if IsStatus(err, 404) {
		return false, nil
	}
	return err == nil, err
}

// PutBlob uploads a blob in one request (POST uploads/?digest=).
func (c *Client) PutBlob(ctx context.Context, repository, digest string, body io.Reader, size int64) error {
	_, _, err := c.DoRaw(ctx, Request{Service: ServiceRun, Method: http.MethodPost, Path: registryPath(repository) + "/blobs/uploads/", Query: url.Values{"digest": {digest}},
		Body: body, Length: size, ContentType: "application/octet-stream", Basic: true, NoTimeout: true})
	return err
}

// GetManifest reads a manifest of the repository: its bytes and media type.
func (c *Client) GetManifest(ctx context.Context, repository, reference string) ([]byte, string, error) {
	_, h, body, err := c.DoResp(ctx, Request{Service: ServiceRun, Method: http.MethodGet, Path: registryPath(repository) + "/manifests/" + url.PathEscape(reference),
		Header: http.Header{"Accept": {manifestAccept}}, Basic: true})
	if err != nil {
		return nil, "", err
	}
	return body, h.Get("Content-Type"), nil
}

// HasManifest tells whether a tag exists in the repository.
func (c *Client) HasManifest(ctx context.Context, repository, reference string) (bool, error) {
	_, _, err := c.DoRaw(ctx, Request{Service: ServiceRun, Method: http.MethodHead, Path: registryPath(repository) + "/manifests/" + url.PathEscape(reference),
		Header: http.Header{"Accept": {manifestAccept}}, Basic: true})
	if IsStatus(err, 404) {
		return false, nil
	}
	return err == nil, err
}

// PutManifest stores a manifest under a tag: run queues a deployment of it.
func (c *Client) PutManifest(ctx context.Context, repository, reference, mediaType string, body []byte) error {
	_, _, err := c.DoRaw(ctx, Request{Service: ServiceRun, Method: http.MethodPut, Path: registryPath(repository) + "/manifests/" + url.PathEscape(reference),
		Body: body, ContentType: mediaType, Basic: true})
	return err
}
