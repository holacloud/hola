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
		if l.Lang() != manifest.DefaultLanguage || seen[l.File] {
			continue
		}
		seen[l.File] = true
		src, err := os.ReadFile(m.Abs(l.File))
		if err != nil || len(src) > maxCodeBytes {
			continue
		}
		code, _, err := manifest.Render(string(src), v)
		if err != nil {
			continue
		}
		if _, err := goja.Compile(l.File, code, true); err != nil {
			msg := strings.TrimPrefix(err.Error(), "SyntaxError: ")
			errs = append(errs, fmt.Sprintf("lambdas[%s]: the code does not compile: %s", l.Name, msg))
		}
	}
	return errs
}
