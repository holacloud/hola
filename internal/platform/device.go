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

// DeviceGrant is the answer to a poll.
type DeviceGrant struct {
	Status    string `json:"status"` // pending, approved
	APIKey    string `json:"api_key"`
	APISecret string `json:"api_secret"`
	KeyName   string `json:"key_name"`
	Project   struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Host string `json:"host"`
	} `json:"project"`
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

func (d *DeviceClient) call(ctx context.Context, path, code string, out any) error {
	_, err := d.c.Do(ctx, Request{Service: serviceAuth, Method: http.MethodPost, Path: path, Body: map[string]string{"device_code": code}}, out)
	return err
}

// Poll asks whether the request was approved. Repeating it after a lost
// answer gives the same key.
func (d *DeviceClient) Poll(ctx context.Context, code string) (*DeviceGrant, error) {
	out := &DeviceGrant{}
	if err := d.call(ctx, "/auth/device/token", code, out); err != nil {
		return nil, err
	}
	if out.Status == "approved" && (out.APIKey == "" || out.APISecret == "" || out.Project.ID == "") {
		return nil, Errorf("bad_response", "", "the platform approved the login without a key")
	}
	return out, nil
}

// Ack tells the platform that the key is stored: it can not be collected
// again.
func (d *DeviceClient) Ack(ctx context.Context, code string) error {
	return d.call(ctx, "/auth/device/ack", code, nil)
}

// Cancel gives up the request; a key already created for it is deleted.
func (d *DeviceClient) Cancel(ctx context.Context, code string) error {
	return d.call(ctx, "/auth/device/cancel", code, nil)
}
