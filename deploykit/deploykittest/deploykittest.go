// Package deploykittest is an in-memory hola.cloud platform for the tests
// of programs that use deploykit (the fake of the CLI tests): one project
// with the verified host app-1.hola.test, authenticated with a bearer
// token.
package deploykittest

import (
	"context"
	"encoding/json"
	"net"
	"net/http"

	"github.com/holacloud/hola/deploykit"
	"github.com/holacloud/hola/internal/fakeplatform"
)

// Platform is a fake platform of one project.
type Platform struct {
	fake *fakeplatform.Fake
}

// New starts a fake platform for projectID that accepts
// "Authorization: Bearer <token>".
func New(projectID, token string) *Platform {
	f := fakeplatform.New(projectID)
	f.Token = token
	f.ReplaceOnPut = true
	return &Platform{fake: f}
}

// Close stops the platform.
func (p *Platform) Close() { p.fake.Close() }

// Endpoint of the platform (every host is served by the fake).
func (p *Platform) Endpoint() deploykit.Endpoint {
	return deploykit.Endpoint{Domain: fakeplatform.Domain, Scheme: "http"}
}

// HTTPClient reaches the fake whatever the host.
func (p *Platform) HTTPClient() *http.Client {
	addr := p.fake.Server.Listener.Addr().String()
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}}
}

// SetToken changes the accepted bearer token.
func (p *Platform) SetToken(token string) { p.fake.Locked(func() { p.fake.Token = token }) }

// BearerTokens returns the bearer tokens received, in order.
func (p *Platform) BearerTokens() []string {
	var out []string
	p.fake.Locked(func() { out = append(out, p.fake.Bearer...) })
	return out
}

// File returns a file of a bucket (by bucket name).
func (p *Platform) File(bucket, name string) ([]byte, bool) {
	var data []byte
	found := false
	p.fake.Locked(func() {
		for _, b := range p.fake.Buckets {
			if b.Name != bucket {
				continue
			}
			for _, f := range b.Files {
				if f.Name == name {
					data, found = append([]byte(nil), f.Data...), true
				}
			}
		}
	})
	return data, found
}

// Lambdas returns the code of the lambdas by name.
func (p *Platform) Lambdas() map[string]string {
	out := map[string]string{}
	p.fake.Locked(func() {
		for _, l := range p.fake.Lambdas {
			out[l.Name] = l.Code
		}
	})
	return out
}

// Routers returns the routers of the project.
func (p *Platform) Routers() []json.RawMessage {
	var out []json.RawMessage
	p.fake.Locked(func() { out = append(out, p.fake.Routers...) })
	return out
}

// Config returns the project config.
func (p *Platform) Config() map[string]string {
	out := map[string]string{}
	p.fake.Locked(func() {
		for k, v := range p.fake.Config {
			out[k] = v
		}
	})
	return out
}

// MutatingCalls returns the mutating requests received ("METHOD service path").
func (p *Platform) MutatingCalls() []string { return p.fake.MutatingCalls() }
