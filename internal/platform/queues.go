package platform

import (
	"context"
	"net/http"
	"net/url"
)

// ---- queues ----

// Queue of the project. Len is nil when the service does not say how many
// messages it holds.
type Queue struct {
	Name string `json:"name"`
	Len  *int   `json:"len,omitempty"`
}

// ListQueues returns the names of the queues of the project.
func (c *Client) ListQueues(ctx context.Context) ([]string, error) {
	var out []string
	_, err := c.Do(ctx, Request{Service: ServiceQueues, Method: http.MethodGet, Path: "/v1/queues"}, &out)
	return out, err
}

func (c *Client) GetQueue(ctx context.Context, name string) (*Queue, error) {
	var out Queue
	_, err := c.Do(ctx, Request{Service: ServiceQueues, Method: http.MethodGet, Path: "/v1/queues/" + url.PathEscape(name)}, &out)
	return &out, err
}

// CreateQueue creates a queue; one that exists is not an error.
func (c *Client) CreateQueue(ctx context.Context, name string) error {
	_, err := c.Do(ctx, Request{Service: ServiceQueues, Method: http.MethodPost, Path: "/v1/queues", Body: map[string]string{"name": name}}, nil)
	if IsStatus(err, http.StatusConflict) {
		return nil
	}
	return err
}

// DeleteQueue deletes a queue and the messages it holds.
func (c *Client) DeleteQueue(ctx context.Context, name string) error {
	_, err := c.Do(ctx, Request{Service: ServiceQueues, Method: http.MethodDelete, Path: "/v1/queues/" + url.PathEscape(name)}, nil)
	return err
}

// ---- kvnode ----

// ListKV returns the names of the KVNode collections of the project.
func (c *Client) ListKV(ctx context.Context) ([]string, error) {
	var out struct {
		Collections []string `json:"collections"`
	}
	_, err := c.Do(ctx, Request{Service: ServiceKV, Method: http.MethodGet, Path: "/v1/collections"}, &out)
	return out.Collections, err
}

// KVEmpty tells whether a collection has no keys.
func (c *Client) KVEmpty(ctx context.Context, name string) (bool, error) {
	var out struct {
		Items *[]any `json:"items"`
	}
	_, err := c.Do(ctx, Request{Service: ServiceKV, Method: http.MethodGet, Path: "/v1/collections/" + url.PathEscape(name) + "/keys", Query: url.Values{"limit": {"1"}}}, &out)
	if err != nil {
		return false, err
	}
	if out.Items == nil {
		return false, Errorf("unexpected_response", "", "kvnode did not return the keys of collection %s", name)
	}
	return len(*out.Items) == 0, nil
}

// CreateKV creates a collection (one that exists stays as it is).
func (c *Client) CreateKV(ctx context.Context, name string) error {
	_, err := c.Do(ctx, Request{Service: ServiceKV, Method: http.MethodPost, Path: "/v1/collections/" + url.PathEscape(name)}, nil)
	return err
}

// DeleteKV deletes a collection and its keys.
func (c *Client) DeleteKV(ctx context.Context, name string) error {
	_, err := c.Do(ctx, Request{Service: ServiceKV, Method: http.MethodDelete, Path: "/v1/collections/" + url.PathEscape(name)}, nil)
	return err
}

// ---- plan of the account (run) ----

// RunLimits of the plan of the project (nil: not limited).
type RunLimits struct {
	Containers       *int     `json:"containers"`
	CPUs             *float64 `json:"cpus"`         // per container
	MemoryBytes      *int64   `json:"memory_bytes"` // per container
	TotalCPUs        *float64 `json:"total_cpus"`
	TotalMemoryBytes *int64   `json:"total_memory_bytes"`
	EnvVars          *int     `json:"env_vars"` // per container
}

// RunUsage is what the active containers of the account use.
type RunUsage struct {
	Containers       int     `json:"containers"`
	TotalCPUs        float64 `json:"total_cpus"`
	TotalMemoryBytes int64   `json:"total_memory_bytes"`
}

// RunPlan is GET /api/plan of run.
type RunPlan struct {
	Enabled bool `json:"enabled"`
	Plan    struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"plan"`
	Unlimited bool      `json:"unlimited"`
	Admin     bool      `json:"admin"`
	Limits    RunLimits `json:"limits"`
	Usage     RunUsage  `json:"usage"`
}

// GetRunPlan returns the plan of the account of the project, with what it
// uses.
func (c *Client) GetRunPlan(ctx context.Context) (*RunPlan, error) {
	var out RunPlan
	_, err := c.Do(ctx, Request{Service: ServiceRun, Method: http.MethodGet, Path: "/api/plan"}, &out)
	return &out, err
}
