// Package manifest reads, validates and writes hola.yaml, the description of
// a hola.cloud project as code.
package manifest

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultFile is the manifest file name.
const DefaultFile = "hola.yaml"

// Manifest is hola.yaml.
type Manifest struct {
	Project      string                 `yaml:"project"`
	Environments map[string]Environment `yaml:"environments"`
	Static       *Static                `yaml:"static,omitempty"`
	Lambdas      []Lambda               `yaml:"lambdas,omitempty"`
	Databases    map[string]Database    `yaml:"databases,omitempty"`
	Buckets      []string               `yaml:"buckets,omitempty"`
	Queues       []string               `yaml:"queues,omitempty"`
	KV           []string               `yaml:"kv,omitempty"`
	Config       map[string]string      `yaml:"config,omitempty"`
	Secrets      []string               `yaml:"secrets,omitempty"`
	Containers   []Container            `yaml:"containers,omitempty"`
	Schedules    []Schedule             `yaml:"schedules,omitempty"`

	// Dir is the directory of the manifest: relative paths start there.
	Dir string `yaml:"-"`
	// Path is the manifest file.
	Path string `yaml:"-"`
	// Warnings found while reading (unknown top level keys...).
	Warnings []string `yaml:"-"`

	lines    map[string]int
	declared map[string]bool
}

// Declared tells whether the manifest has the top level key, even empty
// (buckets: [] makes the other buckets of the project orphans).
func (m *Manifest) Declared(key string) bool { return m.declared[key] }

// Declare marks a top level key as present (manifests built in code).
func (m *Manifest) Declare(key string) {
	if m.declared == nil {
		m.declared = map[string]bool{}
	}
	m.declared[key] = true
}

// WithoutContainers is a copy of the manifest without containers (and
// without the containers key): for platforms that do not run them, such as
// the local cloud of hola dev.
func (m *Manifest) WithoutContainers() *Manifest {
	c := *m
	c.Containers = nil
	c.undeclare("containers")
	return &c
}

// WithoutQueuesAndKV is a copy of the manifest without queues and kv, for
// platforms without those services (the local cloud of hola dev).
func (m *Manifest) WithoutQueuesAndKV() *Manifest {
	c := *m
	c.Queues, c.KV = nil, nil
	c.undeclare("queues", "kv")
	return &c
}

func (m *Manifest) undeclare(keys ...string) {
	declared := map[string]bool{}
	for k, v := range m.declared {
		if !contains(keys, k) {
			declared[k] = v
		}
	}
	m.declared = declared
}

// Environment is one deploy target: a project of a platform domain. Without
// project_id the project is $HOLA_PROJECT_ID or, else, the project of the
// API key in use (one repository, many projects: see ProjectFor).
type Environment struct {
	ProjectID string `yaml:"project_id,omitempty"`
	Domain    string `yaml:"domain,omitempty"`
}

// Static is the static site served from a files bucket.
type Static struct {
	Dir    string `yaml:"dir"`
	Path   string `yaml:"path,omitempty"`
	SPA    bool   `yaml:"spa,omitempty"`
	Bucket string `yaml:"bucket,omitempty"`
	Index  string `yaml:"index,omitempty"`
	// Headers are added to every answer of the site. nil: the router keeps
	// the ones it has; declared (even empty): exactly these.
	Headers map[string]string `yaml:"headers,omitempty"`
}

// Lambda is a JavaScript function served at method + path.
type Lambda struct {
	Name   string `yaml:"name"`
	Method string `yaml:"method"`
	Path   string `yaml:"path"`
	File   string `yaml:"file"`
	// Include are JavaScript files put before the code of the lambda.
	Include  []string `yaml:"include,omitempty"`
	Language string   `yaml:"language,omitempty"`
}

// Database is an inceptiondb database (named after its key).
type Database struct {
	Collections map[string]Collection `yaml:"collections,omitempty"`
}

// Collection of a database.
type Collection struct {
	Indexes []Index `yaml:"indexes,omitempty"`
}

// Container is a run service (<project-id>/<name>) built from a local
// directory, a docker image or a tag already pushed to the platform
// registry, optionally routed at a path.
type Container struct {
	Name   string            `yaml:"name"`
	Build  string            `yaml:"build,omitempty"`
	Image  string            `yaml:"image,omitempty"`
	Tag    string            `yaml:"tag,omitempty"`
	Port   int               `yaml:"port,omitempty"`
	Path   string            `yaml:"path,omitempty"`
	Env    map[string]string `yaml:"env,omitempty"`
	CPU    float64           `yaml:"cpu,omitempty"`
	Memory string            `yaml:"memory,omitempty"`
}

// Schedule is a recurring call (validated only: see README).
type Schedule struct {
	Name string `yaml:"name"`
	Cron string `yaml:"cron"`
	Call string `yaml:"call,omitempty"` // lambda:<name>
	HTTP string `yaml:"http,omitempty"` // path of the project
}

// Index of a collection.
type Index struct {
	Name   string   `yaml:"name"`
	Type   string   `yaml:"type,omitempty"`
	Field  string   `yaml:"field,omitempty"`
	Fields []string `yaml:"fields,omitempty"`
	Sparse bool     `yaml:"sparse,omitempty"`
	Unique bool     `yaml:"unique,omitempty"`
}

// Defaults.
const (
	DefaultStaticPath   = "/"
	DefaultStaticBucket = "site"
	DefaultStaticIndex  = "index.html"
	DefaultIndexType    = "map"
	DefaultLanguage     = "javascript"
	DefaultPort         = 8080
	DefaultCPU          = 0.5
	DefaultMemory       = 512 << 20
)

// RoutePath returns the router path of the static site (default "/"), in
// the canonical form of Glue (no trailing slash).
func (s *Static) RoutePath() string {
	p := strings.TrimSpace(s.Path)
	if p == "" {
		p = DefaultStaticPath
	}
	return NormalizeRoutePath(p)
}

// BucketName returns the bucket of the static site (default "site").
func (s *Static) BucketName() string {
	if s.Bucket == "" {
		return DefaultStaticBucket
	}
	return s.Bucket
}

// IndexFile returns the index document (default index.html).
func (s *Static) IndexFile() string {
	if s.Index == "" {
		return DefaultStaticIndex
	}
	return s.Index
}

// IndexType returns the type of the index (default map).
func (ix Index) IndexType() string {
	if ix.Type == "" {
		return DefaultIndexType
	}
	return ix.Type
}

// Lang returns the language (default javascript).
func (l Lambda) Lang() string {
	if l.Language == "" {
		return DefaultLanguage
	}
	return l.Language
}

// TopLevelKeys known by this version. Unknown ones are warnings so that newer
// manifests still work with older CLIs.
var TopLevelKeys = []string{"project", "environments", "static", "lambdas", "databases", "buckets", "queues", "kv", "config", "secrets", "containers", "schedules"}

// Load reads and parses a manifest (not validated: see Validate).
func Load(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	m.Path = abs
	m.Dir = filepath.Dir(abs)
	return m, nil
}

// Parse decodes a manifest. Unknown top level keys are warnings; unknown keys
// inside known sections are errors (typos).
func Parse(data []byte) (*Manifest, error) {
	m := &Manifest{}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, fmt.Errorf("empty manifest")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: the manifest must be a mapping", root.Line)
	}
	known := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	var errs []string
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		if !contains(TopLevelKeys, k.Value) {
			m.Warnings = append(m.Warnings, fmt.Sprintf("line %d: unknown key %q ignored (not supported by this version of hola)", k.Line, k.Value))
			continue
		}
		known.Content = append(known.Content, k, v)
		errs = append(errs, unknownFields(v, reflect.TypeOf(Manifest{}), k.Value)...)
		if m.declared == nil {
			m.declared = map[string]bool{}
		}
		m.declared[k.Value] = true
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	if err := known.Decode(m); err != nil {
		return nil, err
	}
	m.lines = map[string]int{}
	recordLines(known, "", m.lines)
	return m, nil
}

// recordLines maps the paths of the document (containers[0].port,
// config.KEY) to their line, for the errors of Validate.
func recordLines(n *yaml.Node, path string, lines map[string]int) {
	if path != "" {
		if _, ok := lines[path]; !ok {
			lines[path] = n.Line
		}
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			p := k.Value
			if path != "" {
				p = path + "." + k.Value
			}
			lines[p] = k.Line
			recordLines(n.Content[i+1], p, lines)
		}
	case yaml.SequenceNode:
		for i, item := range n.Content {
			recordLines(item, fmt.Sprintf("%s[%d]", path, i), lines)
		}
	}
}

// at prefixes the line of path (or of its closest parent) to a message.
func (m *Manifest) at(path string) string {
	for p := path; p != ""; {
		if l, ok := m.lines[p]; ok && l > 0 {
			return fmt.Sprintf("line %d: %s", l, path)
		}
		i := strings.LastIndexAny(p, ".[")
		if i < 0 {
			break
		}
		p = p[:i]
	}
	return path
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// unknownFields reports keys of v that the field `name` of struct t does not
// define (recursively).
func unknownFields(v *yaml.Node, parent reflect.Type, name string) []string {
	f, ok := fieldByTag(parent, name)
	if !ok {
		return nil
	}
	return checkNode(v, f.Type, name)
}

func fieldByTag(t reflect.Type, name string) (reflect.StructField, bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return reflect.StructField{}, false
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if tag == name && tag != "-" {
			return f, true
		}
	}
	return reflect.StructField{}, false
}

func checkNode(v *yaml.Node, t reflect.Type, path string) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	var errs []string
	switch t.Kind() {
	case reflect.Struct:
		if v.Kind != yaml.MappingNode {
			return nil // the decoder reports type errors
		}
		for i := 0; i+1 < len(v.Content); i += 2 {
			k := v.Content[i]
			f, ok := fieldByTag(t, k.Value)
			if !ok {
				errs = append(errs, fmt.Sprintf("line %d: unknown key %q in %s", k.Line, k.Value, path))
				continue
			}
			errs = append(errs, checkNode(v.Content[i+1], f.Type, path+"."+k.Value)...)
		}
	case reflect.Map:
		if v.Kind != yaml.MappingNode {
			return nil
		}
		for i := 0; i+1 < len(v.Content); i += 2 {
			errs = append(errs, checkNode(v.Content[i+1], t.Elem(), path+"."+v.Content[i].Value)...)
		}
	case reflect.Slice:
		if v.Kind != yaml.SequenceNode {
			return nil
		}
		for i, item := range v.Content {
			errs = append(errs, checkNode(item, t.Elem(), fmt.Sprintf("%s[%d]", path, i))...)
		}
	}
	return errs
}

// Marshal encodes a manifest with 2 spaces indentation.
func Marshal(m *Manifest) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	enc.Close()
	return buf.Bytes(), nil
}

// EnvNames returns the environment names, sorted.
func (m *Manifest) EnvNames() []string {
	names := make([]string, 0, len(m.Environments))
	for n := range m.Environments {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ResolveEnv picks the environment: the flag, then HOLA_ENV, then the only
// environment of the manifest.
func (m *Manifest) ResolveEnv(flag string) (string, Environment, error) {
	name := strings.TrimSpace(flag)
	if name == "" {
		name = strings.TrimSpace(os.Getenv("HOLA_ENV"))
	}
	if name == "" {
		switch len(m.Environments) {
		case 0:
			return "", Environment{}, fmt.Errorf("the manifest has no environments")
		case 1:
			name = m.EnvNames()[0]
		default:
			return "", Environment{}, fmt.Errorf("several environments (%s): choose one with --env or HOLA_ENV", strings.Join(m.EnvNames(), ", "))
		}
	}
	env, ok := m.Environments[name]
	if !ok {
		return "", Environment{}, fmt.Errorf("environment %q is not in the manifest (have: %s)", name, strings.Join(m.EnvNames(), ", "))
	}
	return name, env, nil
}

// ProjectEnvVar names the project of the environments without project_id.
const ProjectEnvVar = "HOLA_PROJECT_ID"

// ProjectFor is the project an environment targets: its project_id, else
// $HOLA_PROJECT_ID, else "" (the project of the API key, checked later).
func (env Environment) ProjectFor() string {
	if env.ProjectID != "" {
		return env.ProjectID
	}
	return strings.TrimSpace(os.Getenv(ProjectEnvVar))
}

// Abs returns a path of the manifest relative to its directory.
func (m *Manifest) Abs(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(m.Dir, filepath.FromSlash(p))
}

// DatabaseNames returns the database names, sorted.
func (m *Manifest) DatabaseNames() []string {
	names := make([]string, 0, len(m.Databases))
	for n := range m.Databases {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// SortedKeys returns the sorted keys of a map of collections.
func SortedKeys[V any](mp map[string]V) []string {
	keys := make([]string, 0, len(mp))
	for k := range mp {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var (
	nameRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	envNameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	methods    = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "*"}
	languages  = []string{"javascript", "static-html", "static-css", "static-js"}
	indexTypes = []string{"map", "btree", "fts"}
)

// Validate checks the manifest and the files it points to. It returns every
// problem found (empty = valid).
func (m *Manifest) Validate() []string {
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	if strings.TrimSpace(m.Project) == "" {
		add("project: required (logical name of the project)")
	}
	if len(m.Environments) == 0 {
		add("environments: at least one environment is required")
	}
	for _, name := range m.EnvNames() {
		env := m.Environments[name]
		if !envNameRe.MatchString(name) {
			add("environments.%s: invalid name (lowercase letters, digits, - and _)", name)
		}
		if env.ProjectID != "" && !strings.HasPrefix(env.ProjectID, "project-") {
			add("environments.%s.project_id: the id of a hola.cloud project (project-...), or nothing to use the project of the API key", name)
		}
		if env.Domain != "" && (strings.Contains(env.Domain, "/") || strings.Contains(env.Domain, ":")) {
			add("environments.%s.domain: a domain name without scheme or port (e.g. hola.cloud)", name)
		}
	}

	for _, db := range m.DatabaseNames() {
		if !nameRe.MatchString(db) {
			add("databases.%s: invalid name (letters, digits, - and _)", db)
		}
		for _, col := range SortedKeys(m.Databases[db].Collections) {
			if !nameRe.MatchString(col) {
				add("databases.%s.collections.%s: invalid name", db, col)
			}
			seen := map[string]bool{}
			for i, ix := range m.Databases[db].Collections[col].Indexes {
				where := fmt.Sprintf("databases.%s.collections.%s.indexes[%d]", db, col, i)
				if !nameRe.MatchString(ix.Name) {
					add("%s.name: required (letters, digits, - and _)", where)
				}
				if seen[ix.Name] {
					add("%s: duplicated index %q", where, ix.Name)
				}
				seen[ix.Name] = true
				switch ix.IndexType() {
				case "map", "fts":
					if ix.Field == "" {
						add("%s.field: required for %s indexes", where, ix.IndexType())
					}
				case "btree":
					if len(ix.Fields) == 0 {
						add("%s.fields: required for btree indexes", where)
					}
				default:
					add("%s.type: %q is not one of %s", where, ix.Type, strings.Join(indexTypes, ", "))
				}
			}
		}
	}

	if s := m.Static; s != nil {
		if s.Dir == "" {
			add("static.dir: required (local directory with the site, e.g. public/)")
		} else if st, err := os.Stat(m.Abs(s.Dir)); err != nil || !st.IsDir() {
			add("static.dir: %s is not a directory", s.Dir)
		}
		if !strings.HasPrefix(s.RoutePath(), "/") || strings.ContainsAny(s.RoutePath(), "{}*") {
			add("static.path: must be a literal path starting with / (got %q)", s.Path)
		}
		if !nameRe.MatchString(s.BucketName()) {
			add("static.bucket: invalid bucket name %q", s.Bucket)
		}
		bad := ValidateHeaders(s.Headers)
		for _, name := range SortedKeys(bad) {
			where := "static.headers"
			if name != "" {
				where += "." + name
			}
			add("%s: %s", m.at(where), bad[name])
		}
	}

	names := map[string]bool{}
	routes := map[string]string{}
	for i, l := range m.Lambdas {
		where := fmt.Sprintf("lambdas[%d]", i)
		if l.Name != "" {
			where = fmt.Sprintf("lambdas[%s]", l.Name)
		}
		if !nameRe.MatchString(l.Name) {
			add("%s.name: required (letters, digits, - and _)", where)
		}
		if names[l.Name] {
			add("%s: duplicated lambda name", where)
		}
		names[l.Name] = true
		if !contains(methods, strings.ToUpper(l.Method)) {
			add("%s.method: %q is not one of %s", where, l.Method, strings.Join(methods, ", "))
		}
		if !strings.HasPrefix(l.Path, "/") {
			add("%s.path: must start with /", where)
		}
		key := strings.ToUpper(l.Method) + " " + l.Path
		if other, ok := routes[key]; ok {
			add("%s: %s is also served by lambda %s", where, key, other)
		}
		routes[key] = l.Name
		if !contains(languages, l.Lang()) {
			add("%s.language: %q is not one of %s", where, l.Language, strings.Join(languages, ", "))
		}
		if l.File == "" {
			add("%s.file: required (path of the code)", where)
			continue
		}
		errs = append(errs, m.validateInclude(l, where)...)
		code, err := os.ReadFile(m.Abs(l.File))
		if err != nil {
			add("%s.file: %v", where, err)
			continue
		}
		for _, ref := range References(string(code)) {
			if err := m.checkRef(ref); err != nil {
				add("%s (%s): %v", where, l.File, err)
			}
		}
		if m.Static != nil && NormalizeRoutePath(RoutePrefix(l.Path)) == m.Static.RoutePath() {
			add("%s.path: %s routes to %s, which is served by static; move the lambda under another prefix (e.g. /api/)", where, l.Path, m.Static.RoutePath())
		}
	}
	errs = append(errs, m.validateSections()...)
	return errs
}

func (m *Manifest) checkRef(ref Ref) error {
	switch ref.Kind {
	case "env":
		if ref.Name != "" {
			return fmt.Errorf("%s: ${env} takes no name", ref.Text)
		}
		return nil
	case "db":
		if _, ok := m.Databases[ref.Name]; !ok {
			return fmt.Errorf("${db.%s}: database %q is not in the manifest", ref.Name, ref.Name)
		}
	case "bucket":
		if !contains(m.BucketNames(), ref.Name) {
			return fmt.Errorf("${bucket.%s}: bucket %q is not in the manifest (static.bucket or buckets)", ref.Name, ref.Name)
		}
	case "config":
		if _, ok := m.Config[ref.Name]; !ok {
			return fmt.Errorf("${config.%s}: %q is not in config", ref.Name, ref.Name)
		}
	}
	return nil
}

// NormalizeRoutePath is the canonical form of a router path prefix, as Glue
// compares them: without trailing slashes, "/" for the root ("/api",
// "/api/" and "/api//" are the same prefix, matched at segment boundaries).
func NormalizeRoutePath(p string) string {
	p = strings.TrimRight(strings.TrimSpace(p), "/")
	if p == "" {
		return "/"
	}
	return p
}

// RoutePrefix is the router path of a lambda path: the literal prefix
// before the first parameter segment ({id} or *), with a trailing slash;
// paths without parameters are routed as they are.
//
//	/api/patterns/{id} -> /api/patterns/
//	/whoami            -> /whoami
//	/{page}            -> /
func RoutePrefix(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if strings.ContainsAny(s, "{*") {
			return strings.Join(segs[:i], "/") + "/"
		}
	}
	if p == "" {
		return "/"
	}
	return p
}
