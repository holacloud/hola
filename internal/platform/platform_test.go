package platform

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestParseError(t *testing.T) {
	cases := []struct {
		status            int
		body              string
		code, msg, hintIn string
	}{
		{403, `{"code":"project_required","message":"select a project","hint":"send X-Project","docs_url":"https://x"}`, "project_required", "select a project", "send X-Project"},
		{404, `{"code":"not_found","message":"no","docs_url":"https://docs"}`, "not_found", "no", "see https://docs"},
		{400, `{"error":{"name":"UnknownHost","message":"host 'x' does not belong to this project"}}`, "unknown_host", "host 'x' does not belong to this project", ""},
		{500, `{"error":{"description":"Unexpected error","message":"collection not found"}}`, "server_error", "collection not found", ""},
		{401, `{"error":{"description":"user is not authenticated","message":"unauthorized"}}`, "unauthenticated", "unauthorized (user is not authenticated)", "hola login"},
		{404, `{"error":"Lambda 'x' not found"}`, "not_found", "Lambda 'x' not found", ""},
		{502, `Bad Gateway`, "server_error", "Bad Gateway", ""},
		{409, ``, "conflict", "Conflict", ""},
		{405, `{"error":{"description":"method 'GET' not allowed","message":"method_not_allowed"}}`, "method_not_allowed", "method_not_allowed (method 'GET' not allowed)", ""},
	}
	for _, c := range cases {
		e := ParseError(c.status, []byte(c.body))
		if e.Code != c.code || e.Message != c.msg || !strings.Contains(e.Hint, c.hintIn) || e.Status != c.status {
			t.Errorf("ParseError(%d, %s) = %+v", c.status, c.body, e)
		}
	}
}

func TestCodeFromName(t *testing.T) {
	for in, want := range map[string]string{"UnknownHost": "unknown_host", "Not found": "not_found", "RoutersRequired": "routers_required", "Forbidden": "forbidden"} {
		if got := codeFromName(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestEndpoint(t *testing.T) {
	t.Setenv("HOLA_DOMAIN", "")
	t.Setenv("HOLA_PLATFORM_SCHEME", "")
	t.Setenv("HOLA_PLATFORM_PORT", "")
	if got := ResolveEndpoint("").URL(ServiceLambda); got != "https://lambda.hola.cloud" {
		t.Fatal(got)
	}
	if got := ResolveEndpoint("FullDump.net.").URL("a-app.fulldump.net"); got != "https://a-app.fulldump.net" {
		t.Fatal(got)
	}
	t.Setenv("HOLA_DOMAIN", "localhost")
	t.Setenv("HOLA_PLATFORM_SCHEME", "http")
	t.Setenv("HOLA_PLATFORM_PORT", "19000")
	if got := ResolveEndpoint("fulldump.net").URL(ServiceFiles); got != "http://files.localhost:19000" {
		t.Fatal(got)
	}
}

func TestReadLogEvents(t *testing.T) {
	in := `14:5:{"source":"x"}:hello
2:13:{}:line 1
line 2
not a frame at all
16:3:{"level":"warn"}:bye
`
	var got []*LogEvent
	err := ReadLogEvents(strings.NewReader("raw first line\n"+in), func(e *LogEvent) error {
		got = append(got, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("events: %d %+v", len(got), got)
	}
	if got[0].Message != "raw first line" || got[1].Str("source") != "x" || got[1].Message != "hello" {
		t.Fatalf("%+v %+v", got[0], got[1])
	}
	if got[2].Message != "line 1\nline 2\nnot a frame at all" {
		t.Fatalf("multi-line: %q", got[2].Message)
	}
	if got[3].Str("level") != "warn" || got[3].Message != "bye" {
		t.Fatalf("%+v", got[3])
	}
}

func TestFindBounds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/collections/c:find") {
			http.NotFound(w, r)
			return
		}
		for i := 0; i < 10; i++ {
			fmt.Fprintf(w, "{\"i\":%d,\"pad\":%q}\n", i, strings.Repeat("x", 100))
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	c := New(Endpoint{Domain: "test", Scheme: "http"}, Credentials{})
	c.HTTP.Transport = &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, u.Host)
	}}
	ctx := context.Background()
	docs, truncated, err := c.Find(ctx, "db", "c", map[string]any{}, 3, 1<<20)
	if err != nil || len(docs) != 3 || truncated {
		t.Fatalf("max docs: %d %v %v", len(docs), truncated, err)
	}
	docs, truncated, err = c.Find(ctx, "db", "c", map[string]any{}, 100, 300)
	if err != nil || len(docs) != 2 || !truncated {
		t.Fatalf("max bytes: %d %v %v", len(docs), truncated, err)
	}
	docs, truncated, err = c.Find(ctx, "db", "c", map[string]any{}, 100, 1<<20)
	if err != nil || len(docs) != 10 || truncated {
		t.Fatalf("all: %d %v %v", len(docs), truncated, err)
	}
}

func TestBearerToken(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	host, port, _ := net.SplitHostPort(u.Host)
	c := New(Endpoint{Domain: host, Scheme: "http", Port: port}, Credentials{APIKey: "k", APISecret: "s"})
	n := 0
	c.Token = func(context.Context) (string, error) { n++; return fmt.Sprintf("tok-%d", n), nil }
	for i := 1; i <= 2; i++ {
		if _, err := c.Do(context.Background(), Request{Service: host, Method: "GET", Path: "/x"}, nil); err != nil {
			t.Fatal(err)
		}
		if got.Get("Authorization") != fmt.Sprintf("Bearer tok-%d", i) || got.Get("Api-Key") != "" || got.Get("Api-Secret") != "" {
			t.Fatalf("call %d headers: %v", i, got)
		}
	}
	c.Token = func(context.Context) (string, error) { return "", fmt.Errorf("no credential") }
	if _, err := c.Do(context.Background(), Request{Service: host, Method: "GET", Path: "/x"}, nil); AsError(err).Code != "credentials_error" {
		t.Fatalf("token error: %v", err)
	}
}
