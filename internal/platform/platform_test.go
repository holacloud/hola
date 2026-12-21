package platform

import (
	"context"
	"fmt"
	"io"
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

func TestLoggerID(t *testing.T) {
	for project, want := range map[string]string{
		"project-9b00058d-4c9f-432a-b2c3-8529ffc28f86": "logger-9b00058d-4c9f-432a-b2c3-8529ffc28f86",
		"e2e-a": "logger-e2e-a",
	} {
		if got := LoggerID(project); got != want {
			t.Errorf("LoggerID(%q) = %q, want %q", project, got, want)
		}
		if got := LegacyLoggerID(project); got != "logger-project-"+project {
			t.Errorf("LegacyLoggerID(%q) = %q", project, got)
		}
	}
}

func TestFilterLogsFallback(t *testing.T) {
	const project = "project-1"
	var requests []string
	answer := map[string]func(w http.ResponseWriter){}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/loggers/"), "/filter")
		requests = append(requests, id)
		if f := answer[id]; f != nil {
			f(w)
			return
		}
		w.WriteHeader(404)
		fmt.Fprintf(w, `{"error":{"code":"logger_not_found","message":"logger '%s' not found"}}`, id)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	c := New(Endpoint{Domain: "test", Scheme: "http"}, Credentials{})
	c.HTTP.Transport = &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, u.Host)
	}}
	ok := func(w http.ResponseWriter) { fmt.Fprint(w, "line\n") }
	oldNotFound := func(w http.ResponseWriter) {
		w.WriteHeader(500)
		fmt.Fprint(w, `{"error":{"message":"INTERCEPTOR SAYS: logger 'logger-1' not found","description":"Unexpected error"}}`)
	}
	forbidden := func(w http.ResponseWriter) {
		w.WriteHeader(403)
		fmt.Fprint(w, `{"error":{"code":"forbidden","message":"can not access logger"}}`)
	}

	for _, c2 := range []struct {
		name     string
		answer   map[string]func(w http.ResponseWriter)
		requests string
		err      string
	}{
		{"new instantlogs", map[string]func(w http.ResponseWriter){"logger-1": ok}, "logger-1", ""},
		{"old instantlogs (500)", map[string]func(w http.ResponseWriter){"logger-1": oldNotFound, "logger-project-project-1": ok}, "logger-1 logger-project-project-1", ""},
		{"404 then legacy", map[string]func(w http.ResponseWriter){"logger-project-project-1": ok}, "logger-1 logger-project-project-1", ""},
		{"not found anywhere", map[string]func(w http.ResponseWriter){}, "logger-1 logger-project-project-1", "logger 'logger-1' not found"},
		{"forbidden: no retry", map[string]func(w http.ResponseWriter){"logger-1": forbidden, "logger-project-project-1": ok}, "logger-1", "can not access logger"},
		{"legacy forbidden", map[string]func(w http.ResponseWriter){"logger-project-project-1": forbidden}, "logger-1 logger-project-project-1", "can not access logger"},
	} {
		requests = nil
		answer = c2.answer
		body, err := c.FilterLogs(context.Background(), project, nil, false)
		if got := strings.Join(requests, " "); got != c2.requests {
			t.Errorf("%s: requested %q, want %q", c2.name, got, c2.requests)
		}
		if c2.err == "" {
			if err != nil {
				t.Errorf("%s: %v", c2.name, err)
				continue
			}
			data, _ := io.ReadAll(body)
			body.Close()
			if string(data) != "line\n" {
				t.Errorf("%s: body %q", c2.name, data)
			}
		} else if err == nil || !strings.Contains(err.Error(), c2.err) {
			t.Errorf("%s: error %v, want %q", c2.name, err, c2.err)
		}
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
