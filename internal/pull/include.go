package pull

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/holacloud/hola/internal/manifest"
)

// sameFile tells whether a local file, once its placeholders are rendered
// with the ids and config of the project, is the text on the platform (then
// the local file is kept as it is).
func (in Input) sameFile(p, raw string, r *Remote) bool {
	local, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	out, ok := in.render(string(local), r)
	return ok && (out == raw || out+"\n" == raw)
}

// render replaces the placeholders with the values of the project.
func (in Input) render(text string, r *Remote) (string, bool) {
	v := r.Values
	v.Env = in.Env
	if in.Existing != nil {
		v.Config = in.Existing.Config
	}
	out, pending, err := manifest.Render(text, v)
	return out, err == nil && len(pending) == 0
}

// pullLambda writes the code of a lambda, and its included files when it was
// deployed with include. written holds what this pull has read so far, by
// path: a file shared by several lambdas has one content.
func (in Input) pullLambda(l *manifest.Lambda, r *Remote, written map[string]string, res *Result) {
	file := filepath.Join(in.Dir, filepath.FromSlash(l.File))
	var local manifest.Lambda
	if in.Existing != nil {
		for _, x := range in.Existing.Lambdas {
			if x.Name == l.Name {
				local = x
			}
		}
	}
	raw, code := r.Raw[l.Name], r.Code[l.Name]
	if len(local.Include) > 0 {
		if src, err := in.Existing.Source(local); err == nil {
			if out, ok := in.render(src, r); ok && out == raw {
				l.Include = local.Include
				for _, inc := range local.Include {
					res.Files = append(res.Files, FileAction{Path: filepath.Join(in.Dir, filepath.FromSlash(inc)), Action: "noop"})
				}
				res.Files = append(res.Files, FileAction{Path: file, Action: "noop"})
				return
			}
		}
	}
	one := func(p, raw, code string) {
		written[p] = raw
		if in.sameFile(p, raw, r) {
			res.Files = append(res.Files, FileAction{Path: p, Action: "noop"})
			return
		}
		res.Files = append(res.Files, writeFile(p, []byte(code), in.Force))
	}
	paths, contents, main, ok := manifest.SplitBundle(code)
	_, rawContents, rawMain, rawOK := manifest.SplitBundle(raw)
	if !ok || !rawOK || len(contents) != len(rawContents) {
		one(file, raw, code)
		return
	}
	for i, inc := range paths {
		p := filepath.Join(in.Dir, filepath.FromSlash(inc))
		why := ""
		if !in.safeInclude(inc, local) || p == file {
			why = "the path is not a .js file inside the project"
		} else if prev, seen := written[p]; seen && prev != rawContents[i] {
			why = "another lambda has a different version of it"
		}
		if why != "" {
			res.warn("lambda %s: include %s not written (%s): the whole code is in %s", l.Name, inc, why, l.File)
			one(file, raw, code)
			return
		}
	}
	l.Include = paths
	for i, inc := range paths {
		p := filepath.Join(in.Dir, filepath.FromSlash(inc))
		if _, seen := written[p]; !seen {
			one(p, rawContents[i], contents[i])
		}
	}
	one(file, rawMain, main)
}

// safeInclude tells whether pull may write a path read from the code of a
// lambda: it is one of the manifest, or a .js file inside the directory,
// not hidden and not through a symlink that leaves it.
func (in Input) safeInclude(inc string, local manifest.Lambda) bool {
	for _, x := range local.Include {
		if manifest.IncludePath(x) == inc {
			return true
		}
	}
	if !filepath.IsLocal(filepath.FromSlash(inc)) || manifest.IncludePath(inc) != inc || !strings.HasSuffix(inc, ".js") || strings.ContainsAny(inc, "\\$") {
		return false
	}
	for _, part := range strings.Split(inc, "/") {
		if strings.HasPrefix(part, ".") || part == "node_modules" {
			return false
		}
	}
	root, err := filepath.EvalSymlinks(absDir(in.Dir))
	if err != nil {
		return os.IsNotExist(err)
	}
	for p := filepath.Join(root, filepath.FromSlash(inc)); p != root; p = filepath.Dir(p) {
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	return true
}

func sameIncludes(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if manifest.IncludePath(a[i]) != manifest.IncludePath(b[i]) {
			return false
		}
	}
	return true
}
