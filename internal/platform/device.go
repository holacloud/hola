package platform

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

// Browser authorization (Glue's device login, on auth.<domain>): the CLI
// shows a code, a person approves it in the browser for one of their projects
// and the CLI collects an API key of that project.

const serviceAuth = "auth"

// DeviceRequest is what the person sees before approving.
type DeviceRequest struct {
	Action      string `json:"action"` // login, create_project
	Host        string `json:"host,omitempty"`
	OS          string `json:"os,omitempty"`
	Version     string `json:"version,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`   // preselected
	ProjectName string `json:"project_name,omitempty"` // create_project
}

// DeviceCode is a started request. DeviceCode is a secret: whoever has it
// collects the key.
type DeviceCode struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURL         string `json:"verification_url"`
	VerificationURLComplete string `json:"verification_url_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// DeviceProject is the project of an approved request.
type DeviceProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Host string `json:"host"`
}

// DeviceGrant is the answer to a poll (without key) and to Key.
type DeviceGrant struct {
	Status    string        `json:"status"` // pending, approved
	APIKey    string        `json:"api_key"`
	APISecret string        `json:"api_secret"`
	KeyName   string        `json:"key_name"`
	Project   DeviceProject `json:"project"`
}

// DeviceClient calls the device login of the endpoint of c.
type DeviceClient struct{ c *Client }

// Device returns the device login client: no credentials, short timeouts and
// no redirects (nothing here answers one, and the body carries a secret).
func (c *Client) Device() *DeviceClient {
	d := *c
	d.Credentials, d.Token = Credentials{}, nil
	h := *c.HTTP
	h.Timeout = 20 * time.Second
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	d.HTTP = &h
	return &DeviceClient{c: &d}
}

var projectIDFormat = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

var userCodeFormat = regexp.MustCompile(`^[A-Z0-9]{2,12}(-[A-Z0-9]{2,12})?$`)

// Start starts a request. A platform without this feature gives the error
// device_login_unavailable.
func (d *DeviceClient) Start(ctx context.Context, r DeviceRequest) (*DeviceCode, error) {
	out := &DeviceCode{}
	req := Request{Service: serviceAuth, Method: http.MethodPost, Path: "/auth/device", Body: r}
	status, err := d.c.Do(ctx, req, out)
	// An older Glue answers 404, 405 or an error with status 200
	unavailable := status == http.StatusNotFound || status == http.StatusMethodNotAllowed || (status >= 200 && status < 400)
	if err != nil && !unavailable {
		return nil, err
	}
	if err != nil || out.DeviceCode == "" || !userCodeFormat.MatchString(out.UserCode) {
		return nil, &Error{Code: "device_login_unavailable", Message: d.c.Endpoint.Domain + " does not support the login with the browser yet", Status: status,
			Hint: "create an API key in the console > project > API keys and run `hola login --api-key <key> --api-secret-stdin`"}
	}
	// Never send the person (or their browser) anywhere but the platform
	base := d.c.Endpoint.URL(serviceAuth)
	if !sameOrigin(base, out.VerificationURL) {
		out.VerificationURL = base + "/device"
	}
	if !sameOrigin(base, out.VerificationURLComplete) {
		out.VerificationURLComplete = out.VerificationURL + "#code=" + out.UserCode
	}
	if out.Interval < 1 || out.Interval > 60 {
		out.Interval = 5
	}
	if out.ExpiresIn < 1 || out.ExpiresIn > 3600 {
		out.ExpiresIn = 600
	}
	return out, nil
}

var plainURL = regexp.MustCompile(`^https?://[!-~]+$`)

func sameOrigin(base, u string) bool {
	a, err1 := url.Parse(base)
	b, err2 := url.Parse(u)
	return err1 == nil && err2 == nil && plainURL.MatchString(u) && b.User == nil && a.Scheme == b.Scheme && a.Host == b.Host
}

func (d *DeviceClient) call(ctx context.Context, path string, body map[string]any, out any) error {
	_, err := d.c.Do(ctx, Request{Service: serviceAuth, Method: http.MethodPost, Path: path, Body: body}, out)
	return err
}

func (d *DeviceClient) grant(ctx context.Context, path, code string) (*DeviceGrant, error) {
	out := &DeviceGrant{}
	if err := d.call(ctx, path, map[string]any{"device_code": code}, out); err != nil {
		return nil, err
	}
	if out.Status == "approved" && !projectIDFormat.MatchString(out.Project.ID) {
		return nil, Errorf("bad_response", "", "the platform approved the login without a valid project")
	}
	return out, nil
}

// Poll asks whether the request was approved, and for which project. No key
// exists yet.
func (d *DeviceClient) Poll(ctx context.Context, code string) (*DeviceGrant, error) {
	return d.grant(ctx, "/auth/device/token", code)
}

// Key creates the API key of an approved request. Repeating it after a lost
// answer gives the same key.
func (d *DeviceClient) Key(ctx context.Context, code string) (*DeviceGrant, error) {
	out, err := d.grant(ctx, "/auth/device/key", code)
	if err == nil && out.Status == "approved" && (out.APIKey == "" || out.APISecret == "") {
		return nil, Errorf("bad_response", "", "the platform approved the login without a key")
	}
	return out, err
}

// Ack tells the platform that the key is stored: it can not be collected
// again.
func (d *DeviceClient) Ack(ctx context.Context, code string) error {
	return d.call(ctx, "/auth/device/ack", map[string]any{"device_code": code}, nil)
}

// Reuse ends an approved request without creating a key: this machine keeps
// the one it has.
func (d *DeviceClient) Reuse(ctx context.Context, code string) error {
	return d.call(ctx, "/auth/device/ack", map[string]any{"device_code": code, "reuse": true}, nil)
}

// Cancel gives up the request; a key already created for it is deleted.
func (d *DeviceClient) Cancel(ctx context.Context, code string) error {
	return d.call(ctx, "/auth/device/cancel", map[string]any{"device_code": code}, nil)
}

// RevokeKey deletes from the platform the API key of the client, the only one
// it can delete. The error unauthenticated means that it was not valid
// already.
func (c *Client) RevokeKey(ctx context.Context) error {
	d := c.Device()
	d.c.Credentials = c.Credentials
	var out struct {
		Status string `json:"status"`
	}
	if err := d.call(ctx, "/auth/device/revoke", map[string]any{}, &out); err != nil {
		return err
	}
	if out.Status != "revoked" { // a Glue without it answers something else
		return Errorf("device_login_unavailable", "", "%s can not revoke keys from here yet", c.Endpoint.Domain)
	}
	return nil
}
