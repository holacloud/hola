package manifest

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Placeholders in lambda code and in the env of containers, replaced at
// deploy time:
//
//	${db.<name>}     id of the database <name> in the environment
//	${bucket.<name>} id of the bucket <name> (static.bucket)
//	${env}           name of the environment
//	${config.<KEY>}  value of KEY in config
//
// Only these namespaces are placeholders, so JavaScript template literals
// such as `${name}` are left alone. $${db.x} produces a literal ${db.x}.
var placeholderRe = regexp.MustCompile(`\$?\$\{(db|bucket|env|config)(\.[^}\s]*)?\}`)

// Ref is a placeholder found in code.
type Ref struct {
	Kind string // db, bucket, env, config
	Name string // empty for env
	Text string
}

// Values to render the placeholders with.
type Values struct {
	Env     string
	DBs     map[string]string // name -> id
	Buckets map[string]string // name -> id
	Config  map[string]string // key -> value
}

// References returns the placeholders of code (escaped ones excluded).
func References(code string) []Ref {
	var refs []Ref
	for _, m := range placeholderRe.FindAllStringSubmatch(code, -1) {
		if strings.HasPrefix(m[0], "$$") {
			continue
		}
		refs = append(refs, Ref{Kind: m[1], Name: strings.TrimPrefix(m[2], "."), Text: m[0]})
	}
	return refs
}

// Render replaces the placeholders of code. Unknown names are an error;
// names whose id is not known yet (pending creation) are also returned in
// pending and rendered as "<pending:...>".
func Render(code string, v Values) (string, []string, error) {
	var errs []string
	var pending []string
	out := placeholderRe.ReplaceAllStringFunc(code, func(s string) string {
		if strings.HasPrefix(s, "$$") {
			return s[1:]
		}
		m := placeholderRe.FindStringSubmatch(s)
		kind, name := m[1], strings.TrimPrefix(m[2], ".")
		switch kind {
		case "env":
			if m[2] != "" {
				errs = append(errs, fmt.Sprintf("%s: ${env} takes no name", s))
				return s
			}
			return v.Env
		case "config":
			val, ok := v.Config[name]
			if !ok || name == "" {
				errs = append(errs, fmt.Sprintf("%s: unknown config %q", s, name))
				return s
			}
			return val
		case "db", "bucket":
			ids := v.DBs
			if kind == "bucket" {
				ids = v.Buckets
			}
			id, ok := ids[name]
			if !ok || name == "" {
				errs = append(errs, fmt.Sprintf("%s: unknown %s %q", s, kind, name))
				return s
			}
			if id == "" {
				pending = append(pending, kind+"."+name)
				return "<pending:" + kind + "." + name + ">"
			}
			return id
		}
		return s
	})
	if len(errs) > 0 {
		return "", nil, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return out, pending, nil
}

// Unrender turns ids back into placeholders (hola pull). Existing text that
// looks like a placeholder is escaped first so that Render gives back the
// original code.
func Unrender(code string, v Values) string {
	code = placeholderRe.ReplaceAllStringFunc(code, func(s string) string { return "$" + s })
	type pair struct{ id, text string }
	var pairs []pair
	for name, id := range v.DBs {
		if id != "" {
			pairs = append(pairs, pair{id, "${db." + name + "}"})
		}
	}
	for name, id := range v.Buckets {
		if id != "" {
			pairs = append(pairs, pair{id, "${bucket." + name + "}"})
		}
	}
	// longest ids first, then by id: deterministic and no partial matches
	sort.Slice(pairs, func(i, j int) bool {
		if len(pairs[i].id) != len(pairs[j].id) {
			return len(pairs[i].id) > len(pairs[j].id)
		}
		return pairs[i].id < pairs[j].id
	})
	for _, p := range pairs {
		code = strings.ReplaceAll(code, p.id, p.text)
	}
	return code
}
