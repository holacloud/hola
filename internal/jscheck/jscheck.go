// Package jscheck compiles the lambdas of a manifest with the parser of the
// lambda runtime (goja, same version as the platform), so a syntax error is
// found before deploying.
//
// It is not part of manifest.Validate: that one also runs in the platform
// deployer on code of any repository, where the platform checks the code.
package jscheck

import (
	"fmt"
	"os"
	"strings"

	"github.com/dop251/goja"

	"github.com/holacloud/hola/internal/manifest"
)

// maxCodeBytes: larger files are left to the platform.
const maxCodeBytes = 1 << 20

// stubID stands for the ids of databases and buckets, known when deploying.
const stubID = "00000000-0000-0000-0000-000000000000"

// Lambdas returns one error per JavaScript lambda of m that does not
// compile. The manifest must be valid; files that can not be read or
// rendered are skipped (Validate reports them).
func Lambdas(m *manifest.Manifest) []string {
	v := manifest.Values{Env: "env", DBs: map[string]string{}, Buckets: map[string]string{}, Config: m.Config}
	for name := range m.Databases {
		v.DBs[name] = stubID
	}
	for _, name := range m.BucketNames() {
		v.Buckets[name] = stubID
	}
	var errs []string
	seen := map[string]bool{}
	for _, l := range m.Lambdas {
		if l.Lang() != manifest.DefaultLanguage {
			continue
		}
		// an included file alone first: a brace that is not closed there
		// would be reported at the end of the lambda
		ok := true
		for _, inc := range l.Include {
			valid, checked := seen[inc]
			if !checked {
				src, err := os.ReadFile(m.Abs(inc))
				msg := ""
				if err == nil {
					msg = compile(inc, string(src), v)
				}
				if msg != "" {
					errs = append(errs, fmt.Sprintf("lambdas[%s].include: %s does not compile: %s", l.Name, inc, msg))
				}
				valid = msg == ""
				seen[inc] = valid
			}
			ok = ok && valid
		}
		key := strings.Join(append(append([]string{}, l.Include...), l.File), "\n")
		if _, checked := seen[key]; checked || !ok {
			continue
		}
		seen[key] = true
		src, err := m.Source(l)
		if err != nil {
			continue
		}
		name := l.File
		if len(l.Include) > 0 {
			name = "<code with includes>"
		}
		if msg := compile(name, src, v); msg != "" {
			if code, _, err := manifest.Render(src, v); err == nil {
				if at := manifest.LocateError(l, code, msg); at != "" {
					msg += " (that is " + at + ")"
				}
			}
			errs = append(errs, fmt.Sprintf("lambdas[%s]: the code does not compile: %s", l.Name, msg))
		}
	}
	return errs
}

// compile returns the syntax error of src, "" when it is fine or can not be
// checked.
func compile(name, src string, v manifest.Values) string {
	if len(src) > maxCodeBytes {
		return ""
	}
	code, _, err := manifest.Render(src, v)
	if err != nil {
		return ""
	}
	if _, err := goja.Compile(name, code, true); err != nil {
		return strings.TrimPrefix(err.Error(), "SyntaxError: ")
	}
	return ""
}
