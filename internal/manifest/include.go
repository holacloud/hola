package manifest

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// A lambda with include is deployed as one script: each included file, in
// order, then the file of the lambda, each one after a comment:
//
//	// hola:include lib/text.js
//	...
//	// hola:lambda
//	...
//
// The comments tell which file a line of an error belongs to, and let hola
// pull write the files back. A lambda without include has no comments.
const (
	includeMark = "// hola:include "
	lambdaMark  = "// hola:lambda"
)

// IncludePath is the canonical form of a path of include.
func IncludePath(p string) string {
	return path.Clean(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "./"))
}

// Source reads the code of a lambda, with its includes (placeholders not
// rendered).
func (m *Manifest) Source(l Lambda) (string, error) {
	code, err := os.ReadFile(m.Abs(l.File))
	if err != nil {
		return "", err
	}
	if len(l.Include) == 0 {
		return string(code), nil
	}
	files := make([]string, len(l.Include))
	for i, inc := range l.Include {
		b, err := os.ReadFile(m.Abs(inc))
		if err != nil {
			return "", fmt.Errorf("include: %w", err)
		}
		files[i] = string(b)
	}
	return Bundle(l.Include, files, string(code)), nil
}

// Bundle joins the included files (paths and contents) and the code of the
// lambda.
func Bundle(paths, contents []string, code string) string {
	if len(paths) == 0 {
		return code
	}
	var b strings.Builder
	for i, p := range paths {
		b.WriteString(includeMark + IncludePath(p) + "\n" + contents[i])
		if c := contents[i]; c != "" && !strings.HasSuffix(c, "\n") {
			b.WriteString("\n")
		}
	}
	b.WriteString(lambdaMark + "\n" + code)
	return b.String()
}

// SplitBundle is the reverse of Bundle. ok is false when code is not
// exactly what Bundle writes.
func SplitBundle(code string) (paths, contents []string, main string, ok bool) {
	if !strings.HasPrefix(code, includeMark) {
		return nil, nil, "", false
	}
	var cur *strings.Builder
	rest := code
	for rest != "" {
		line, after, more := strings.Cut(rest, "\n")
		if line == lambdaMark && more {
			main = after
			if cur != nil {
				contents = append(contents, cur.String())
			}
			return paths, contents, main, Bundle(paths, contents, main) == code
		}
		if p, isMark := strings.CutPrefix(line, includeMark); isMark {
			if cur != nil {
				contents = append(contents, cur.String())
			}
			cur = &strings.Builder{}
			paths = append(paths, p)
		} else {
			cur.WriteString(line + "\n")
		}
		rest = after
	}
	return nil, nil, "", false
}

var errorLineRe = regexp.MustCompile(`(?:Line |:)(\d+):(\d+)`)

// LocateError adds the file and line of the sources to a syntax error of
// the code of a lambda with include ("" when it has no position or the
// code has no includes).
func LocateError(l Lambda, code, message string) string {
	g := errorLineRe.FindStringSubmatch(message)
	if g == nil || len(l.Include) == 0 {
		return ""
	}
	n, _ := strconv.Atoi(g[1])
	lines := strings.Split(code, "\n")
	if n < 1 || n > len(lines) {
		return ""
	}
	known := map[string]bool{}
	for _, inc := range l.Include {
		known[IncludePath(inc)] = true
	}
	for i := n - 1; i >= 0; i-- {
		if lines[i] == lambdaMark {
			return fmt.Sprintf("%s:%d:%s", l.File, n-1-i, g[2])
		}
		if p, ok := strings.CutPrefix(lines[i], includeMark); ok && known[p] {
			return fmt.Sprintf("%s:%d:%s", p, n-1-i, g[2])
		}
	}
	return ""
}

func (m *Manifest) validateInclude(l Lambda, where string) []string {
	var errs []string
	add := func(format string, args ...any) {
		errs = append(errs, where+".include: "+fmt.Sprintf(format, args...))
	}
	if len(l.Include) > 0 && l.Lang() != DefaultLanguage {
		add("only for language javascript")
	}
	seen := map[string]bool{IncludePath(l.File): true}
	for _, inc := range l.Include {
		p := IncludePath(inc)
		switch {
		case strings.TrimSpace(inc) == "" || filepath.IsAbs(inc) || strings.HasPrefix(p, "/") || strings.IndexFunc(inc, func(r rune) bool { return r < ' ' || r == '$' }) >= 0:
			add("%q must be a path relative to hola.yaml", inc)
			continue
		case seen[p]:
			add("%s is repeated", inc)
			continue
		}
		seen[p] = true
		code, err := os.ReadFile(m.Abs(inc))
		if err != nil {
			add("%v", err)
			continue
		}
		for _, ref := range References(string(code)) {
			if err := m.checkRef(ref); err != nil {
				add("%s: %v", inc, err)
			}
		}
	}
	return errs
}
