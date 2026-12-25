// Package platform holds small clients of the hola.cloud services used by the
// CLI (projects, lambdas, inceptiondb, files, instantlogs). Every call goes
// through Glue at https://<service>.<domain> with the project API key.
package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Service host names (the first label of <service>.<domain>).
const (
	ServiceProjects    = "projects"
	ServiceLambda      = "lambda"
	ServiceInceptionDB = "inceptiondb"
	ServiceFiles       = "files"
	ServiceLogs        = "instantlogs"
	ServiceRun         = "run"
	ServiceQueues      = "queues"
	ServiceKV          = "kvnode"
)

// DefaultDomain is the public hola.cloud platform.
const DefaultDomain = "hola.cloud"

// Endpoint says where the platform is: https://<service>.<Domain>[:Port].
type Endpoint struct {
	Domain string `json:"domain"`
	Scheme string `json:"scheme"`
	Port   string `json:"port,omitempty"`
}

// ResolveEndpoint applies the environment overrides used by every hola.cloud
// tool (HOLA_DOMAIN, HOLA_PLATFORM_SCHEME, HOLA_PLATFORM_PORT) on top of the
// manifest domain (empty = hola.cloud).
func ResolveEndpoint(manifestDomain string) Endpoint {
	e := Endpoint{Domain: strings.TrimSpace(manifestDomain)}
	if d := strings.TrimSpace(os.Getenv("HOLA_DOMAIN")); d != "" {
		e.Domain = d
	}
	if e.Domain == "" {
		e.Domain = DefaultDomain
	}
	e.Domain = strings.ToLower(strings.TrimSuffix(e.Domain, "."))
	e.Scheme = strings.ToLower(strings.TrimSpace(os.Getenv("HOLA_PLATFORM_SCHEME")))
	if e.Scheme == "" {
		e.Scheme = "https"
	}
	e.Port = strings.TrimSpace(os.Getenv("HOLA_PLATFORM_PORT"))
	return e
}

// URL returns the base URL of a host (a service label or a full host name).
func (e Endpoint) URL(host string) string {
	if !strings.Contains(host, ".") {
		host = host + "." + e.Domain
	}
	if e.Port != "" {
		host = host + ":" + e.Port
	}
	return e.Scheme + "://" + host
}

// Credentials are a project API key.
type Credentials struct {
	APIKey    string `json:"api_key"`
	APISecret string `json:"api_secret"`
}

// Client calls the platform services with a project API key.
type Client struct {
	Endpoint    Endpoint
	Credentials Credentials
	HTTP        *http.Client
	// StreamHTTP is used for long lived calls (logs --follow); defaults to
	// HTTP without timeout.
	StreamHTTP *http.Client
	UserAgent  string
	// Token, when set, authenticates every call with
	// "Authorization: Bearer <token>" (a workload credential of Glue, e.g.
	// the short-lived deploy credentials of the deployer) instead of the
	// API key. It is called for each request, so it can refresh the token.
	Token func(ctx context.Context) (string, error)
}

// New returns a client with sane timeouts.
func New(e Endpoint, c Credentials) *Client {
	return &Client{
		Endpoint:    e,
		Credentials: c,
		HTTP:        &http.Client{Timeout: 60 * time.Second},
		UserAgent:   "hola-cli",
	}
}

// Request is a raw platform request.
type Request struct {
	Service string
	Method  string
	Path    string // already escaped path, may include a query
	Query   url.Values
	// Body is sent as JSON unless it is []byte or io.Reader (raw).
	Body        any
	ContentType string
	Stream      bool // use StreamHTTP and return the open response
	// Basic sends the API key as HTTP Basic credentials (docker registry)
	// instead of the Api-Key/Api-Secret headers.
	Basic bool
	// Header holds extra request headers.
	Header http.Header
	// Length is the size of an io.Reader body (0: unknown, chunked).
	Length int64
	// NoTimeout disables the timeout of the client (long uploads).
	NoTimeout bool
}

func (c *Client) newRequest(ctx context.Context, r Request) (*http.Request, error) {
	u := c.Endpoint.URL(r.Service) + r.Path
	if len(r.Query) > 0 {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + r.Query.Encode()
	}
	var body io.Reader
	contentType := r.ContentType
	switch b := r.Body.(type) {
	case nil:
	case []byte:
		body = bytes.NewReader(b)
	case io.Reader:
		body = b
	default:
		data, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
		if contentType == "" {
			contentType = "application/json"
		}
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, u, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if r.Length > 0 {
		req.ContentLength = r.Length
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if c.Token != nil {
		token, err := c.Token(ctx)
		if err != nil {
			return nil, &Error{Code: "credentials_error", Message: err.Error(), Service: r.Service, Request: c.describe(r)}
		}
		req.Header.Set("Authorization", "Bearer "+token)
	} else if c.Credentials.APIKey != "" {
		if r.Basic {
			req.SetBasicAuth(c.Credentials.APIKey, c.Credentials.APISecret)
		} else {
			req.Header.Set("Api-Key", c.Credentials.APIKey)
			req.Header.Set("Api-Secret", c.Credentials.APISecret)
		}
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	return req, nil
}

func (c *Client) describe(r Request) string {
	return r.Method + " " + r.Service + " " + strings.SplitN(r.Path, "?", 2)[0]
}

func (c *Client) networkError(r Request, err error) *Error {
	e := &Error{
		Code:    "network_error",
		Message: err.Error(),
		Service: r.Service,
		Request: c.describe(r),
		Hint:    fmt.Sprintf("can not reach %s: check HOLA_DOMAIN, HOLA_PLATFORM_SCHEME and HOLA_PLATFORM_PORT", c.Endpoint.URL(r.Service)),
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		e.Code = "dns_error"
	}
	if errors.Is(err, context.Canceled) {
		e.Code = "canceled"
		e.Hint = ""
	}
	return e
}

// Do sends the request. A response outside 2xx is returned as *Error. When
// out is not nil the body is decoded as JSON into it.
func (c *Client) Do(ctx context.Context, r Request, out any) (int, error) {
	status, body, err := c.DoRaw(ctx, r)
	if err != nil {
		return status, err
	}
	if out != nil && len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, out); err != nil {
			return status, &Error{Code: "bad_response", Message: fmt.Sprintf("decode response: %v", err), Service: r.Service, Request: c.describe(r), Status: status}
		}
	}
	return status, nil
}

// DoRaw sends the request and returns the body of a 2xx response.
func (c *Client) DoRaw(ctx context.Context, r Request) (int, []byte, error) {
	status, _, body, err := c.DoResp(ctx, r)
	return status, body, err
}

// DoResp is DoRaw that also returns the response headers.
func (c *Client) DoResp(ctx context.Context, r Request) (int, http.Header, []byte, error) {
	req, err := c.newRequest(ctx, r)
	if err != nil {
		return 0, nil, nil, err
	}
	hc := c.HTTP
	if r.NoTimeout && hc.Timeout != 0 {
		copy := *hc
		copy.Timeout = 0
		hc = &copy
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, nil, c.networkError(r, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, resp.Header, nil, c.networkError(r, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := ParseError(resp.StatusCode, body)
		e.Service = r.Service
		e.Request = c.describe(r)
		return resp.StatusCode, resp.Header, body, e
	}
	return resp.StatusCode, resp.Header, body, nil
}

// Open sends the request and returns the open body of a 2xx response (the
// caller closes it).
func (c *Client) Open(ctx context.Context, r Request) (io.ReadCloser, error) {
	req, err := c.newRequest(ctx, r)
	if err != nil {
		return nil, err
	}
	hc := c.StreamHTTP
	if hc == nil {
		copy := *c.HTTP
		copy.Timeout = 0
		hc = &copy
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, c.networkError(r, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		e := ParseError(resp.StatusCode, body)
		e.Service = r.Service
		e.Request = c.describe(r)
		return nil, e
	}
	return resp.Body, nil
}

// PathEscape escapes every segment of a slash separated path.
func PathEscape(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}
