package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/holacloud/hola"
	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

const mcpHelp = `Usage: hola mcp

Runs a Model Context Protocol server on stdin/stdout so that AI agents
(Claude Code, ...) can operate the hola.cloud project of the working
directory. It does not prompt and writes nothing to stdout but the protocol.

Register it (from the directory of hola.yaml):

  claude mcp add hola -- hola mcp

or in the MCP configuration of any client:

  {"mcpServers": {"hola": {"command": "hola", "args": ["mcp"]}}}

Tools:
  hola_validate   check hola.yaml (no platform calls)
  hola_plan       what a deploy would change (same JSON as hola plan --json)
  hola_deploy     apply hola.yaml; requires confirm: true
  hola_logs       recent log events (no follow, at most 1000)
  hola_whoami     project of the API key
  hola_open       URL of the project (does not open a browser)
  hola_resources  lambdas, databases, collections, indexes, buckets,
                  containers (no env values, secret names only), routers
  hola_db_find    read-only query of a collection (at most 200 documents)
  hola_pull       export the project into a directory
Resources: hola://manifest (hola.yaml), hola://docs (guide for agents).

Safety:
  - dir arguments and the paths of hola.yaml must stay inside the working
    directory; no tool writes outside it (only hola_pull writes).
  - Credentials come from HOLA_API_KEY/HOLA_API_SECRET or hola login, like
    the CLI, and are never returned.
  - hola_deploy needs confirm: true; prune deletes the orphans of the plan and their routes.
  - There is no tool to log in or to create projects: which project the
    server works on is the choice of a person, who runs hola login (or hola
    projects create) and approves it in the browser. The server uses the new
    key at once, without a restart.
  - There is no tool to set secrets: secret values must not go through the
    agent. The user runs hola secrets set NAME in a terminal.
`

const mcpInstructions = `Operate the hola.cloud project described by hola.yaml in the working directory.
Safe workflow: hola_validate -> hola_plan (review and tell the user the changes) -> hola_deploy with confirm: true -> hola_plan shows no changes -> hola_logs to check.
Use prune only when the user asked to delete resources. Read hola://docs for the manifest reference and common errors.
Secrets (plan action missing): ask the user to run hola secrets set NAME in a terminal; never handle secret values.
Credentials come from the server environment (HOLA_API_KEY/HOLA_API_SECRET or hola login): never ask the user to paste secrets.
Without credentials (missing_credentials) ask the user to run hola login in a terminal, or run hola login --json yourself in the background if you can run commands, and give the user the URL and the code it prints: they approve in the browser and the key is stored without passing through you. hola projects create NAME does the same with a new project: only when the user asked for one.`

// Bounds of the tool outputs.
const (
	logsDefault     = 100
	logsMax         = 1000
	logMessageMax   = 2000
	logsMaxBytes    = 256 << 10
	findDefault     = 1
	findMax         = 200
	findMaxBytes    = 512 << 10
	manifestMaxSize = 1 << 20
	logsTimeout     = 60 * time.Second
)

func (a *App) cmdMcp(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("hola mcp", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fs.Usage = func() { fmt.Fprint(a.Stdout, mcpHelp) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return platform.Errorf("usage", "run `hola mcp -h`", "%v", err)
	}
	if fs.NArg() > 0 {
		return platform.Errorf("usage", "run `hola mcp -h`", "unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	s, err := NewMCPServer(wd)
	if err != nil {
		return err
	}
	err = s.Run(ctx, &mcp.IOTransport{Reader: io.NopCloser(a.Stdin), Writer: nopWriteCloser{a.Stdout}})
	if err != nil && ctx.Err() == nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func (a *App) cmdDocs(ctx context.Context, args []string) error {
	var c common
	fs := a.flags("docs", &c)
	if err := a.parse(fs, &c, args); err != nil {
		return err
	}
	if a.json {
		a.emitJSON(map[string]string{"guide": hola.AgentsGuide})
		return nil
	}
	a.printf("%s", hola.AgentsGuide)
	return nil
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// mcpServer holds the state of `hola mcp`: the root directory every path
// must stay in.
type mcpServer struct {
	root string
	// write serialises the tools that change the project or local files.
	write sync.Mutex
}

// NewMCPServer returns the MCP server of hola for the root directory.
func NewMCPServer(root string) (*mcp.Server, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if abs, err = filepath.EvalSymlinks(abs); err != nil {
		return nil, err
	}
	h := &mcpServer{root: abs}
	s := mcp.NewServer(&mcp.Implementation{Name: "hola", Title: "hola.cloud", Version: BuildVersion()}, &mcp.ServerOptions{Instructions: mcpInstructions})
	h.addTools(s)
	h.addResources(s)
	return s, nil
}

// ---- results ----

// jsonResult is a tool result with one JSON text content.
func jsonResult(v any, isError bool) *mcp.CallToolResult {
	var text string
	if raw, ok := v.(json.RawMessage); ok {
		var buf bytes.Buffer
		if json.Compact(&buf, raw) == nil {
			text = buf.String()
		} else {
			text = string(raw)
		}
	} else {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			text = fmt.Sprintf(`{"code":"error","message":%q}`, err.Error())
			isError = true
		} else {
			text = strings.TrimSpace(buf.String())
		}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: isError}
}

// errorResult is the CLI error JSON ({code, message, hint...}) as a tool error.
func errorResult(err error) *mcp.CallToolResult {
	return jsonResult(platform.AsError(err), true)
}

// runCLI runs a hola command in-process with --json and returns its output:
// the same JSON as the CLI, an error when the exit code is not 0.
func runCLI(ctx context.Context, args ...string) (json.RawMessage, int) {
	var out, errOut bytes.Buffer
	a := &App{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut}
	code := a.Run(ctx, append([]string{args[0], "--json"}, args[1:]...))
	if len(bytes.TrimSpace(out.Bytes())) == 0 {
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = fmt.Sprintf("hola %s exited with %d and no output", args[0], code)
		}
		b, _ := json.Marshal(platform.Errorf("error", "", "%s", msg))
		return b, max(code, ExitError)
	}
	return out.Bytes(), code
}

func cliResult(ctx context.Context, args ...string) *mcp.CallToolResult {
	out, code := runCLI(ctx, args...)
	return jsonResult(out, code != ExitOK)
}

// ---- paths ----

// resolveDir turns a dir argument into an absolute path inside the root.
func (h *mcpServer) resolveDir(dir string) (string, error) {
	if dir == "" {
		return h.root, nil
	}
	p := filepath.FromSlash(dir)
	if !filepath.IsAbs(p) {
		p = filepath.Join(h.root, p)
	}
	p = filepath.Clean(p)
	if err := h.inside(p, "dir "+dir); err != nil {
		return "", err
	}
	return p, nil
}

// inside checks that p (lexically and after resolving symlinks) is the root
// or below it.
func (h *mcpServer) inside(p, what string) error {
	if within(h.root, p) && within(h.root, realPath(p)) {
		return nil
	}
	return platform.Errorf("path_outside_root", "use a path inside "+h.root+" (relative paths start there)", "%s is outside the working directory of the MCP server", what)
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// realPath resolves the symlinks of the longest existing prefix of p.
func realPath(p string) string {
	rest := ""
	for cur := p; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// manifestIn returns the hola.yaml of dir after checking that the files it
// points to (lambda code, static dir) are inside the root, so that no tool
// reads or writes outside it. A missing or unparsable manifest is left for
// the command to report.
func (h *mcpServer) manifestIn(dir string) (string, error) {
	d, err := h.resolveDir(dir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(d, manifest.DefaultFile)
	if err := h.inside(path, manifest.DefaultFile); err != nil {
		return "", err
	}
	m, err := manifest.Load(path)
	if err != nil {
		return path, nil
	}
	if m.Static != nil && m.Static.Dir != "" {
		if err := h.inside(m.Abs(m.Static.Dir), "static.dir "+m.Static.Dir); err != nil {
			return "", err
		}
	}
	for _, l := range m.Lambdas {
		for _, inc := range l.Include {
			if err := h.inside(m.Abs(inc), "lambdas["+l.Name+"].include "+inc); err != nil {
				return "", err
			}
		}
		if l.File != "" {
			if err := h.inside(m.Abs(l.File), "lambdas["+l.Name+"].file "+l.File); err != nil {
				return "", err
			}
		}
	}
	for _, c := range m.Containers {
		if c.Build != "" {
			if err := h.inside(m.Abs(c.Build), "containers["+c.Name+"].build "+c.Build); err != nil {
				return "", err
			}
		}
	}
	return path, nil
}

// opt appends the flag when on, and the value of string flags when set.
func opt(args []string, flag string, value any) []string {
	switch v := value.(type) {
	case bool:
		if v {
			args = append(args, flag)
		}
	case string:
		if v != "" {
			args = append(args, flag, v)
		}
	}
	return args
}

// ---- logs ----

// boundLogs turns the NDJSON of `hola logs --json` into a bounded list:
// long messages are cut and the oldest events are dropped beyond maxBytes.
func boundLogs(out []byte) (map[string]any, error) {
	var events []json.RawMessage
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), len(out)+1)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, err
		}
		if msg, ok := ev["message"].(string); ok && len(msg) > logMessageMax {
			ev["message"] = truncateUTF8(msg, logMessageMax) + "... [" + strconv.Itoa(len(msg)-logMessageMax) + " bytes cut]"
		}
		b, err := jsonLine(ev)
		if err != nil {
			return nil, err
		}
		events = append(events, bytes.TrimSpace(b))
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	truncated := false
	size := 0
	for i := len(events) - 1; i >= 0; i-- {
		size += len(events[i]) + 1
		if size > logsMaxBytes {
			events = events[i+1:]
			truncated = true
			break
		}
	}
	if events == nil {
		events = []json.RawMessage{}
	}
	return map[string]any{"events": events, "count": len(events), "truncated": truncated}, nil
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
