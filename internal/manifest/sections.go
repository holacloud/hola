package manifest

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Sections beyond databases, static and lambdas: extra buckets, config and
// secrets, containers (run services) and schedules.

var (
	envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// projectNameRe is the format of project config and secret names in
	// Glue.
	projectNameRe = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	// queueNameRe and kvNameRe are names that Queues and KVNode accept (a
	// collection shares its 128 characters with the project id).
	queueNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	kvNameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,82}$`)
	// run repository component (lowercase, no leading/trailing separator)
	containerNameRe = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)
	// docker tag syntax
	tagRe    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	memoryRe = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*(|b|k|kb|ki|kib|m|mb|mi|mib|g|gb|gi|gib)$`)
)

// BucketNames returns the buckets of the manifest: static.bucket first,
// then buckets, without duplicates.
func (m *Manifest) BucketNames() []string {
	var out []string
	if m.Static != nil {
		out = append(out, m.Static.BucketName())
	}
	for _, b := range m.Buckets {
		if !contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}

// Limits of the project config and secrets in Glue.
const (
	MaxProjectEntries = 200
	MaxProjectValue   = 32 << 10
)

// ConfigKeys returns the keys of config, sorted.
func (m *Manifest) ConfigKeys() []string { return SortedKeys(m.Config) }

// ContainerEnv is the environment of a container: config overridden by the
// env of the container.
func (m *Manifest) ContainerEnv(c Container) map[string]string {
	env := map[string]string{}
	for k, v := range m.Config {
		env[k] = v
	}
	for k, v := range c.Env {
		env[k] = v
	}
	return env
}

// RenderContainerEnv is ContainerEnv with the placeholders of the env of the
// container replaced, as in the code of the lambdas. pending are the names
// whose id is not known yet.
func (m *Manifest) RenderContainerEnv(c Container, v Values) (env map[string]string, pending []string, err error) {
	env = m.ContainerEnv(c)
	for _, k := range SortedKeys(c.Env) {
		out, p, err := Render(c.Env[k], v)
		if err != nil {
			return nil, nil, fmt.Errorf("env.%s: %w", k, err)
		}
		env[k] = out
		for _, name := range p {
			if !contains(pending, name) {
				pending = append(pending, name)
			}
		}
	}
	return env, pending, nil
}

// ValidQueueName tells whether a queue can be in a manifest.
func ValidQueueName(name string) bool { return queueNameRe.MatchString(name) }

// ValidKVName tells whether a KVNode collection can be in a manifest.
func ValidKVName(name string) bool { return kvNameRe.MatchString(name) }

// RoutePath of a container ("" when it is not routed).
func (c Container) RoutePath() string {
	if strings.TrimSpace(c.Path) == "" {
		return ""
	}
	return NormalizeRoutePath(c.Path)
}

// InternalPort of a container (default 8080).
func (c Container) InternalPort() int {
	if c.Port == 0 {
		return DefaultPort
	}
	return c.Port
}

// CPUs of a container (default 0.5).
func (c Container) CPUs() float64 {
	if c.CPU == 0 {
		return DefaultCPU
	}
	return c.CPU
}

// MemoryBytes of a container (default 512Mi).
func (c Container) MemoryBytes() (int64, error) {
	if strings.TrimSpace(c.Memory) == "" {
		return DefaultMemory, nil
	}
	return ParseMemory(c.Memory)
}

// ParseMemory reads sizes such as 512Mi, 1Gi, 256M, 1.5G or plain bytes.
// K/M/G are powers of 1000 and Ki/Mi/Gi powers of 1024.
func ParseMemory(s string) (int64, error) {
	g := memoryRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if g == nil {
		return 0, fmt.Errorf("%q is not a size (e.g. 512Mi, 1Gi)", s)
	}
	n, err := strconv.ParseFloat(g[1], 64)
	if err != nil {
		return 0, err
	}
	mult := map[string]float64{"": 1, "b": 1, "k": 1e3, "kb": 1e3, "m": 1e6, "mb": 1e6, "g": 1e9, "gb": 1e9,
		"ki": 1 << 10, "kib": 1 << 10, "mi": 1 << 20, "mib": 1 << 20, "gi": 1 << 30, "gib": 1 << 30}[g[2]]
	v := n * mult
	if v > math.MaxInt64/2 {
		return 0, fmt.Errorf("%q is too large", s)
	}
	return int64(v), nil
}

// FormatMemory writes bytes as Gi/Mi when exact, else as bytes.
func FormatMemory(b int64) string {
	switch {
	case b > 0 && b%(1<<30) == 0:
		return strconv.FormatInt(b>>30, 10) + "Gi"
	case b > 0 && b%(1<<20) == 0:
		return strconv.FormatInt(b>>20, 10) + "Mi"
	}
	return strconv.FormatInt(b, 10)
}

// Source of a container image: build, image or tag.
func (c Container) Source() string {
	switch {
	case c.Build != "":
		return "build"
	case c.Image != "":
		return "image"
	case c.Tag != "":
		return "tag"
	}
	return ""
}

// LambdaRoutePaths returns the router paths of the lambdas: "/" when nothing
// else is routed at "/" (no static site, no container at "/"), else the
// literal prefixes of the lambda paths in the canonical form of Glue
// (/api/patterns/{id} -> /api/patterns), deduped and sorted.
func LambdaRoutePaths(m *Manifest) []string {
	if len(m.Lambdas) == 0 {
		return nil
	}
	rootTaken := m.Static != nil
	for _, c := range m.Containers {
		if c.RoutePath() == "/" {
			rootTaken = true
		}
	}
	if !rootTaken {
		return []string{"/"}
	}
	return LambdaPrefixes(m)
}

// LambdaPrefixes returns the literal prefixes of the lambda paths, deduped
// and sorted.
func LambdaPrefixes(m *Manifest) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range m.Lambdas {
		p := NormalizeRoutePath(RoutePrefix(l.Path))
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// reserved environment names: run sets them and they always win.
func reservedEnv(k string) bool {
	return strings.HasPrefix(strings.ToUpper(k), "HOLA_")
}

func (m *Manifest) validateSections() []string {
	var errs []string
	add := func(path, format string, args ...any) {
		errs = append(errs, m.at(path)+": "+fmt.Sprintf(format, args...))
	}

	// buckets
	seen := map[string]bool{}
	for i, b := range m.Buckets {
		p := fmt.Sprintf("buckets[%d]", i)
		if !nameRe.MatchString(b) {
			add(p, "invalid bucket name %q (letters, digits, - and _)", b)
		}
		if seen[b] {
			add(p, "duplicated bucket %q", b)
		}
		seen[b] = true
		if m.Static != nil && m.Static.BucketName() == b {
			add(p, "%q is already the bucket of static (static.bucket)", b)
		}
	}

	// queues and kv
	for _, sec := range []struct {
		key, what string
		names     []string
		valid     func(string) bool
		max       int
	}{{"queues", "queue", m.Queues, ValidQueueName, 128}, {"kv", "collection", m.KV, ValidKVName, 83}} {
		seen = map[string]bool{}
		for i, name := range sec.names {
			p := fmt.Sprintf("%s[%d]", sec.key, i)
			if !sec.valid(name) {
				add(p, "invalid %s name %q (letters, digits, - _ and ., starting with a letter or digit, at most %d)", sec.what, name, sec.max)
			}
			if seen[name] {
				add(p, "duplicated %s %q", sec.what, name)
			}
			seen[name] = true
		}
	}

	// config and secrets
	for _, k := range m.ConfigKeys() {
		p := "config." + k
		if !projectNameRe.MatchString(k) {
			add(p, "invalid name (uppercase letters, digits and _, not starting with a digit, at most 64)")
		}
		if len(m.Config[k]) > MaxProjectValue {
			add(p, "the value is larger than %d bytes", MaxProjectValue)
		}
		if reservedEnv(k) {
			add(p, "HOLA_* names are reserved for the platform")
		}
	}
	seen = map[string]bool{}
	for i, s := range m.Secrets {
		p := fmt.Sprintf("secrets[%d]", i)
		if !projectNameRe.MatchString(s) {
			add(p, "invalid secret name %q (uppercase letters, digits and _, not starting with a digit, at most 64)", s)
		}
		if reservedEnv(s) {
			add(p, "HOLA_* names are reserved for the platform")
		}
		if seen[s] {
			add(p, "duplicated secret %q", s)
		}
		seen[s] = true
		if _, ok := m.Config[s]; ok {
			add(p, "%q is also in config: a name is either config or a secret", s)
		}
	}
	if len(m.Config) > MaxProjectEntries {
		add("config", "at most %d entries", MaxProjectEntries)
	}
	if len(m.Secrets) > MaxProjectEntries {
		add("secrets", "at most %d names", MaxProjectEntries)
	}

	// containers
	routes := map[string]string{}
	if m.Static != nil {
		routes[m.Static.RoutePath()] = "static"
	}
	for _, p := range LambdaRoutePaths(m) {
		routes[p] = "the lambdas"
	}
	names := map[string]bool{}
	for i, c := range m.Containers {
		p := fmt.Sprintf("containers[%d]", i)
		if !containerNameRe.MatchString(c.Name) || len(c.Name) > 63 {
			add(p+".name", "required: lowercase letters, digits and . _ - inside (e.g. api), at most 63 characters (got %q)", c.Name)
		}
		if names[c.Name] {
			add(p+".name", "duplicated container %q", c.Name)
		}
		names[c.Name] = true
		n := 0
		for _, v := range []string{c.Build, c.Image, c.Tag} {
			if v != "" {
				n++
			}
		}
		if n != 1 {
			add(p, "exactly one of build (directory with a Dockerfile), image (docker image) or tag (tag already pushed to the platform registry) is required")
		}
		if c.Build != "" {
			dir := m.Abs(c.Build)
			if st, err := os.Stat(dir); err != nil || !st.IsDir() {
				add(p+".build", "%s is not a directory", c.Build)
			} else if _, err := os.Stat(dir + string(os.PathSeparator) + "Dockerfile"); err != nil {
				add(p+".build", "%s has no Dockerfile", c.Build)
			}
		}
		if c.Image != "" && (strings.ContainsAny(c.Image, " \t\n") || strings.HasPrefix(c.Image, "-")) {
			add(p+".image", "invalid image reference %q", c.Image)
		}
		if c.Tag != "" && !tagRe.MatchString(c.Tag) {
			add(p+".tag", "invalid tag %q", c.Tag)
		}
		if c.Port < 0 || c.Port > 65535 {
			add(p+".port", "must be between 1 and 65535")
		}
		if c.CPU < 0 || c.CPU > 64 || math.IsNaN(c.CPU) {
			add(p+".cpu", "must be between 0.001 and 64 (default 0.5)")
		} else if c.CPU > 0 && c.CPU < 0.001 {
			add(p+".cpu", "must be between 0.001 and 64 (default 0.5)")
		}
		if mem, err := c.MemoryBytes(); err != nil {
			add(p+".memory", "%v", err)
		} else if mem < 6<<20 {
			add(p+".memory", "at least 6Mi")
		}
		if rp := c.RoutePath(); rp != "" {
			if !strings.HasPrefix(c.Path, "/") || strings.ContainsAny(c.Path, "{}*?#% \\") || strings.Contains(c.Path, "..") {
				add(p+".path", "must be a literal path starting with / (got %q)", c.Path)
			} else if other, ok := routes[rp]; ok {
				add(p+".path", "%s is already routed to %s", rp, other)
			} else {
				routes[rp] = "container " + c.Name
			}
		}
		for _, k := range SortedKeys(c.Env) {
			ep := p + ".env." + k
			if !envKeyRe.MatchString(k) {
				add(ep, "invalid name (letters, digits and _, not starting with a digit)")
			}
			if reservedEnv(k) {
				add(ep, "HOLA_* names are reserved for the platform")
			}
			if contains(m.Secrets, k) {
				add(ep, "%q is a secret: a name is either env or a secret", k)
			}
			for _, ref := range References(c.Env[k]) {
				if err := m.checkRef(ref); err != nil {
					add(ep, "%v", err)
				}
			}
		}
	}

	// schedules
	lambdas := map[string]bool{}
	for _, l := range m.Lambdas {
		lambdas[l.Name] = true
	}
	names = map[string]bool{}
	for i, s := range m.Schedules {
		p := fmt.Sprintf("schedules[%d]", i)
		if !nameRe.MatchString(s.Name) {
			add(p+".name", "required (letters, digits, - and _)")
		}
		if names[s.Name] {
			add(p+".name", "duplicated schedule %q", s.Name)
		}
		names[s.Name] = true
		if err := ValidateCron(s.Cron); err != nil {
			add(p+".cron", "%v", err)
		}
		switch {
		case (s.Call == "") == (s.HTTP == ""):
			add(p, "exactly one of call (lambda:<name>) or http (a path of the project) is required")
		case s.Call != "":
			name, ok := strings.CutPrefix(s.Call, "lambda:")
			if !ok {
				add(p+".call", "must be lambda:<name> (got %q)", s.Call)
			} else if !lambdas[name] {
				add(p+".call", "lambda %q is not in lambdas", name)
			}
		default:
			if !strings.HasPrefix(s.HTTP, "/") {
				add(p+".http", "must be a path starting with / (got %q)", s.HTTP)
			}
		}
	}
	if len(m.Schedules) > 0 {
		m.Warnings = appendOnce(m.Warnings, "schedules: validated but not deployed: the platform has no cron scheduler yet (see the README of hola)")
	}
	return errs
}

func appendOnce(list []string, s string) []string {
	if contains(list, s) {
		return list
	}
	return append(list, s)
}

// cron fields: minute, hour, day of month, month, day of week.
var cronBounds = [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
var cronNames = []string{"minute", "hour", "day of month", "month", "day of week"}

var cronMacros = []string{"@yearly", "@annually", "@monthly", "@weekly", "@daily", "@midnight", "@hourly"}

// ValidateCron checks a standard 5 field cron expression (numbers, *, ranges
// a-b, steps /n, lists a,b) or a macro such as @daily.
func ValidateCron(expr string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return fmt.Errorf("required: 5 fields (minute hour day-of-month month day-of-week), e.g. \"0 3 * * *\", or @daily")
	}
	if strings.HasPrefix(expr, "@") {
		if contains(cronMacros, expr) {
			return nil
		}
		return fmt.Errorf("unknown macro %q (%s)", expr, strings.Join(cronMacros, ", "))
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return fmt.Errorf("%q has %d fields, want 5 (minute hour day-of-month month day-of-week)", expr, len(fields))
	}
	for i, f := range fields {
		lo, hi := cronBounds[i][0], cronBounds[i][1]
		for _, part := range strings.Split(f, ",") {
			rng, step, hasStep := strings.Cut(part, "/")
			if hasStep {
				if n, err := strconv.Atoi(step); err != nil || n < 1 {
					return fmt.Errorf("%s field %q: invalid step", cronNames[i], f)
				}
			}
			if rng == "*" {
				continue
			}
			a, b, isRange := strings.Cut(rng, "-")
			x, err := strconv.Atoi(a)
			if err != nil || x < lo || x > hi {
				return fmt.Errorf("%s field %q: %q is not in %d-%d", cronNames[i], f, a, lo, hi)
			}
			if isRange {
				y, err := strconv.Atoi(b)
				if err != nil || y < x || y > hi {
					return fmt.Errorf("%s field %q: invalid range %q", cronNames[i], f, rng)
				}
			}
		}
	}
	return nil
}
