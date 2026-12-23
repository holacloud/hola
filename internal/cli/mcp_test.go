package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/holacloud/hola"
	"github.com/holacloud/hola/internal/platform"
)

const testSecret = "s3cr3t-never-shown-0123456789"

// mcpEnv is a fake platform, a project dir and an MCP client session
// connected in memory to the server rooted at the dir.
type mcpEnv struct {
	*env
	cs *mcp.ClientSession
	// outputs collects every text returned, to check that no credential
	// leaks.
	outputs []string
}

func setupMCP(t *testing.T) *mcpEnv {
	t.Helper()
	e := setup(t)
	e.fake.Key = platform.Credentials{APIKey: "key-mcp-test", APISecret: testSecret}
	t.Setenv("HOLA_API_KEY", e.fake.Key.APIKey)
	t.Setenv("HOLA_API_SECRET", e.fake.Key.APISecret)
	s, err := NewMCPServer(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := s.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	me := &mcpEnv{env: e, cs: cs}
	t.Cleanup(func() {
		for _, o := range me.outputs {
			if strings.Contains(o, testSecret) || strings.Contains(o, e.fake.Key.APIKey) {
				t.Errorf("a tool output contains the credentials: %s", o)
			}
		}
	})
	return me
}

// call runs a tool and returns its JSON output and whether it is an error.
func (m *mcpEnv) call(name string, args map[string]any) (map[string]any, bool) {
	m.t.Helper()
	res, err := m.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		m.t.Fatalf("%s: %v", name, err)
	}
	if len(res.Content) != 1 {
		m.t.Fatalf("%s: %d contents", name, len(res.Content))
	}
	text := res.Content[0].(*mcp.TextContent).Text
	m.outputs = append(m.outputs, text)
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		m.t.Fatalf("%s: output is not a JSON object: %v\n%s", name, err, text)
	}
	return out, res.IsError
}

func (m *mcpEnv) mustCall(name string, args map[string]any) map[string]any {
	m.t.Helper()
	out, isErr := m.call(name, args)
	if isErr {
		m.t.Fatalf("%s: unexpected error %v", name, out)
	}
	return out
}

func (m *mcpEnv) mustFail(name string, args map[string]any, code string) map[string]any {
	m.t.Helper()
	out, isErr := m.call(name, args)
	if !isErr || out["code"] != code {
		m.t.Fatalf("%s: want error %s, got isError=%v %v", name, code, isErr, out)
	}
	if out["message"] == "" {
		m.t.Fatalf("%s: error without message: %v", name, out)
	}
	return out
}

func TestMCPWorkflow(t *testing.T) {
	m := setupMCP(t)
	ctx := context.Background()

	tools, err := m.cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
		if tool.Description == "" || len(tool.Description) > 500 {
			t.Errorf("%s: description of %d bytes", tool.Name, len(tool.Description))
		}
	}
	want := "hola_db_find hola_deploy hola_logs hola_open hola_plan hola_pull hola_resources hola_validate hola_whoami"
	if strings.Join(names, " ") != want {
		t.Fatalf("tools: %v", names)
	}

	if out := m.mustCall("hola_validate", nil); out["valid"] != true {
		t.Fatalf("validate: %v", out)
	}

	p := m.mustCall("hola_plan", nil)
	if p["project_id"] != projectID || num(p["summary"], "create") == 0 {
		t.Fatalf("plan: %v", p)
	}
	// same JSON as `hola plan --json`
	cliOut, _, code := m.run("plan", "--json")
	if code != 0 {
		t.Fatalf("hola plan: %d", code)
	}
	if !sameJSON(t, cliOut, p) {
		t.Fatalf("plan differs from the CLI:\n%s\n%v", cliOut, p)
	}

	m.fake.ResetCalls()
	m.mustFail("hola_deploy", map[string]any{"confirm": false}, "confirmation_required")
	if res, err := m.cs.CallTool(ctx, &mcp.CallToolParams{Name: "hola_deploy", Arguments: map[string]any{}}); err != nil || !res.IsError {
		t.Fatalf("deploy without confirm: %v %v", res, err)
	}
	if calls := m.fake.MutatingCalls(); len(calls) != 0 {
		t.Fatalf("deploy without confirm changed the project: %v", calls)
	}

	d := m.mustCall("hola_deploy", map[string]any{"confirm": true})
	if d["ok"] != true || len(d["applied"].([]any)) == 0 {
		t.Fatalf("deploy: %v", d)
	}
	p = m.mustCall("hola_plan", nil)
	for _, a := range []string{"create", "update", "delete"} {
		if num(p["summary"], a) != 0 {
			t.Fatalf("plan after deploy: %v", p["summary"])
		}
	}

	r := m.mustCall("hola_resources", nil)
	if !strings.Contains(jsonString(r["lambdas"]), `"method":"POST","name":"secuenciador-save","path":"/api/patterns"`) {
		t.Fatalf("resources lambdas: %v", r["lambdas"])
	}
	dbs := jsonString(r["databases"])
	if !strings.Contains(dbs, `"name":"main"`) || !strings.Contains(dbs, `"indexes":[{"field":"id","name":"by-id","type":"map"}],"name":"patterns"`) {
		t.Fatalf("resources databases: %s", dbs)
	}
	if !strings.Contains(jsonString(r["buckets"]), `"name":"site"`) || r["url"] != "https://app-1.hola.test/" {
		t.Fatalf("resources: %v", r)
	}
	if !strings.Contains(jsonString(r["routers"]), `"type":"static"`) {
		t.Fatalf("resources routers: %v", r["routers"])
	}

	if o := m.mustCall("hola_open", nil); o["url"] != "https://app-1.hola.test/" {
		t.Fatalf("open: %v", o)
	}
	if w := m.mustCall("hola_whoami", nil); w["project_id"] != projectID || w["matches_env"] != true || w["key_source"] != "env" {
		t.Fatalf("whoami: %v", w)
	}
}

func TestMCPDBFind(t *testing.T) {
	m := setupMCP(t)
	m.mustCall("hola_deploy", map[string]any{"confirm": true})
	for _, name := range []string{"a", "b", "c", "b"} {
		m.fake.InsertDocument("main", "patterns", map[string]any{"name": name, "bpm": 120})
	}
	m.fake.ResetCalls()

	// one document by default, as in the HTTP API; more tells there are others
	one := m.mustCall("hola_db_find", map[string]any{"database": "main", "collection": "patterns"})
	if one["count"] != 1.0 || one["more"] != true {
		t.Fatalf("find default: %v", one)
	}
	all := m.mustCall("hola_db_find", map[string]any{"database": "main", "collection": "patterns", "limit": 20})
	if all["count"] != 4.0 || all["more"] != false {
		t.Fatalf("find all: %v", all)
	}
	f := m.mustCall("hola_db_find", map[string]any{"database": "main", "collection": "patterns", "limit": 20, "filter": map[string]any{"name": "b"}})
	if f["count"] != 2.0 {
		t.Fatalf("find filter: %v", f)
	}
	body := m.mustCall("hola_db_find", map[string]any{"database": "main", "collection": "patterns", "filter": map[string]any{"filter": map[string]any{"name": "b"}, "skip": 1}})
	if body["count"] != 1.0 {
		t.Fatalf("find body: %v", body)
	}
	lim := m.mustCall("hola_db_find", map[string]any{"database": "main", "collection": "patterns", "limit": 3})
	if lim["count"] != 3.0 || lim["more"] != true {
		t.Fatalf("find limit: %v", lim)
	}
	m.mustFail("hola_db_find", map[string]any{"database": "other", "collection": "patterns"}, "database_not_found")
	m.mustFail("hola_db_find", map[string]any{"database": "main", "collection": "nope"}, "collection_not_found")
	if calls := m.fake.MutatingCalls(); len(calls) != 0 {
		t.Fatalf("db_find changed the project: %v", calls)
	}
}

func TestMCPLogs(t *testing.T) {
	m := setupMCP(t)
	for i := 0; i < 5; i++ {
		m.fake.AddLog(map[string]any{"source": "lambda", "level": "info", "ts": time.Now().UTC().Format(time.RFC3339Nano)}, "hello "+string(rune('a'+i)))
	}
	m.fake.AddLog(map[string]any{"source": "glue", "ts": time.Now().UTC().Format(time.RFC3339Nano)}, "GET / 200")
	m.fake.AddLog(map[string]any{"source": "lambda", "ts": time.Now().UTC().Format(time.RFC3339Nano)}, strings.Repeat("x", 10000))

	all := m.mustCall("hola_logs", nil)
	if all["count"] != 7.0 || all["truncated"] != false {
		t.Fatalf("logs: %v", all)
	}
	events := all["events"].([]any)
	long := events[6].(map[string]any)["message"].(string)
	if len(long) > logMessageMax+100 || !strings.Contains(long, "bytes cut") {
		t.Fatalf("long message not cut: %d bytes", len(long))
	}
	src := m.mustCall("hola_logs", map[string]any{"source": "glue"})
	if src["count"] != 1.0 {
		t.Fatalf("logs source: %v", src)
	}
	lim := m.mustCall("hola_logs", map[string]any{"limit": 2, "grep": "hello"})
	ev := lim["events"].([]any)
	if len(ev) != 2 || ev[1].(map[string]any)["message"] != "hello e" {
		t.Fatalf("logs limit: %v", lim)
	}
	m.mustFail("hola_logs", map[string]any{"since": "yesterday"}, "usage")
}

func TestMCPPathsStayInside(t *testing.T) {
	m := setupMCP(t)
	outside := t.TempDir()
	for _, dir := range []string{"..", "../x", outside, "public/../../.."} {
		m.mustFail("hola_validate", map[string]any{"dir": dir}, "path_outside_root")
		m.mustFail("hola_pull", map[string]any{"dir": dir}, "path_outside_root")
	}
	// a symlink inside that points outside
	if err := os.Symlink(outside, filepath.Join(m.dir, "link")); err != nil {
		t.Fatal(err)
	}
	m.mustFail("hola_pull", map[string]any{"dir": "link/sub"}, "path_outside_root")
	if res, err := m.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "hola_pull", Arguments: map[string]any{}}); err != nil || !res.IsError {
		t.Fatalf("pull without dir: %v %v", res, err)
	}
	m.mustFail("hola_pull", map[string]any{"dir": ""}, "usage")

	// manifest paths that leave the root: no read, no upload
	m.fake.ResetCalls()
	y := readFile(t, filepath.Join(m.dir, "hola.yaml"))
	writeManifest(t, m.dir, strings.Replace(y, "file: api/save.js", "file: ../save.js", 1))
	m.mustFail("hola_plan", nil, "path_outside_root")
	m.mustFail("hola_deploy", map[string]any{"confirm": true}, "path_outside_root")
	writeManifest(t, m.dir, strings.Replace(y, "dir: public/", "dir: "+outside, 1))
	m.mustFail("hola_validate", nil, "path_outside_root")
	if calls := m.fake.MutatingCalls(); len(calls) != 0 {
		t.Fatalf("calls: %v", calls)
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatalf("something was written outside: %v", entries)
	}
}

func TestMCPPull(t *testing.T) {
	m := setupMCP(t)
	m.mustCall("hola_deploy", map[string]any{"confirm": true})
	out := m.mustCall("hola_pull", map[string]any{"dir": "exported"})
	if out["conflicts"] != 0.0 || out["project_id"] != projectID {
		t.Fatalf("pull: %v", out)
	}
	for _, f := range []string{"hola.yaml", "api/secuenciador-save.js", "public/index.html"} {
		if _, err := os.Stat(filepath.Join(m.dir, "exported", f)); err != nil {
			t.Fatalf("pull did not write %s: %v", f, err)
		}
	}
	if v := m.mustCall("hola_validate", map[string]any{"dir": "exported"}); v["valid"] != true {
		t.Fatalf("pulled manifest: %v", v)
	}
	// local changes are conflicts unless force
	p := filepath.Join(m.dir, "exported", "api", "secuenciador-save.js")
	os.WriteFile(p, []byte("// changed\n"), 0o644)
	if out, isErr := m.call("hola_pull", map[string]any{"dir": "exported"}); !isErr || out["conflicts"] != 1.0 {
		t.Fatalf("pull conflict: %v %v", isErr, out)
	}
	m.mustCall("hola_pull", map[string]any{"dir": "exported", "force": true})
	if readFile(t, p) == "// changed\n" {
		t.Fatal("force did not overwrite")
	}
}

func TestMCPErrorsAndCredentials(t *testing.T) {
	m := setupMCP(t)
	m.mustFail("hola_plan", map[string]any{"env": "nope"}, "unknown_env")
	m.mustFail("hola_validate", map[string]any{"dir": "public"}, "manifest_not_found")

	// a wrong secret: unauthenticated, and the secret is never echoed
	t.Setenv("HOLA_API_SECRET", "wrong-"+testSecret)
	out := m.mustFail("hola_plan", nil, "unauthenticated")
	if out["hint"] == "" {
		t.Fatalf("no hint: %v", out)
	}
	m.mustFail("hola_resources", nil, "unauthenticated")
	m.mustFail("hola_whoami", nil, "unauthenticated")
	for _, o := range m.outputs {
		if strings.Contains(o, "wrong-") {
			t.Fatalf("output contains the secret: %s", o)
		}
	}
}

func TestMCPResources(t *testing.T) {
	m := setupMCP(t)
	ctx := context.Background()
	res, err := m.cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "hola://manifest"})
	if err != nil || !strings.Contains(res.Contents[0].Text, "project: secuenciador") {
		t.Fatalf("manifest: %v %v", res, err)
	}
	res, err = m.cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "hola://docs"})
	if err != nil || res.Contents[0].Text != hola.AgentsGuide {
		t.Fatalf("docs: %v", err)
	}
	out, _, code := m.run("docs")
	if code != 0 || out != hola.AgentsGuide || !strings.Contains(out, "## Safe workflow") {
		t.Fatalf("hola docs: %d", code)
	}
}

// TestMCPStdio drives `hola mcp` over pipes with raw JSON-RPC.
func TestMCPStdio(t *testing.T) {
	e := setup(t)
	t.Chdir(e.dir)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr strings.Builder
	a := &App{Stdin: inR, Stdout: outW, Stderr: &stderr}
	done := make(chan int, 1)
	go func() {
		done <- a.Run(context.Background(), []string{"mcp"})
		outW.Close()
	}()
	lines := bufio.NewScanner(outR)
	lines.Buffer(make([]byte, 0, 1<<20), 1<<20)
	send := func(msg string) {
		if _, err := io.WriteString(inW, msg+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	recv := func() map[string]any {
		t.Helper()
		if !lines.Scan() {
			t.Fatalf("no response: %v", lines.Err())
		}
		var v map[string]any
		if err := json.Unmarshal(lines.Bytes(), &v); err != nil {
			t.Fatalf("stdout is not JSON-RPC: %q", lines.Text())
		}
		return v
	}

	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	r := recv()
	result := r["result"].(map[string]any)
	if result["protocolVersion"] != "2025-06-18" || result["serverInfo"].(map[string]any)["name"] != "hola" || !strings.Contains(result["instructions"].(string), "hola_validate") {
		t.Fatalf("initialize: %v", r)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if tools := recv()["result"].(map[string]any)["tools"].([]any); len(tools) != 9 {
		t.Fatalf("tools/list: %d tools", len(tools))
	}
	send(`{"jsonrpc":"2.0","id":3,"method":"ping"}`)
	if r := recv(); r["id"] != 3.0 || r["result"] == nil {
		t.Fatalf("ping: %v", r)
	}
	send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"hola_validate","arguments":{}}}`)
	r = recv()
	content := r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)
	if content["type"] != "text" || !strings.Contains(content["text"].(string), `"valid":true`) {
		t.Fatalf("validate: %v", r)
	}
	send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"hola_validate","arguments":{"unknown":1}}}`)
	if r := recv(); r["result"].(map[string]any)["isError"] != true {
		t.Fatalf("unknown argument: %v", r)
	}
	send(`{"jsonrpc":"2.0","id":6,"method":"no/such"}`)
	if r := recv(); r["error"].(map[string]any)["code"] != -32601.0 {
		t.Fatalf("unknown method: %v", r)
	}
	inW.Close()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop at EOF")
	}

	out, _, code := runIn(t, e.dir, "mcp", "--help")
	if code != 0 || !strings.Contains(out, "claude mcp add hola -- hola mcp") {
		t.Fatalf("mcp --help: %d %s", code, out)
	}
}

func num(v any, key string) float64 {
	f, _ := v.(map[string]any)[key].(float64)
	return f
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func sameJSON(t *testing.T, s string, v map[string]any) bool {
	t.Helper()
	var a any
	if err := json.Unmarshal([]byte(s), &a); err != nil {
		t.Fatal(err)
	}
	return jsonString(a) == jsonString(v)
}
