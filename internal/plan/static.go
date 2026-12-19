package plan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// LocalFile is a file of the static directory.
type LocalFile struct {
	Name   string // slash separated, relative to the directory
	Path   string // on disk
	Size   int64
	Sha256 string
}

// skipStatic tells whether a file or directory of the static dir is not
// published: dot files (except .well-known), editor backups.
func skipStatic(name string) bool {
	if name == ".well-known" {
		return false
	}
	return strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~")
}

// LocalFiles lists the static directory, sorted by name.
func LocalFiles(dir string) ([]LocalFile, error) {
	var files []LocalFile
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir && skipStatic(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		files = append(files, LocalFile{Name: filepath.ToSlash(rel), Path: p, Size: int64(len(data)), Sha256: hex.EncodeToString(sum[:])})
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files, err
}

var extraTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".htm":  "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".mjs":  "text/javascript; charset=utf-8",
	".json": "application/json",
	".svg":  "image/svg+xml",
	".txt":  "text/plain; charset=utf-8",
	".md":   "text/markdown; charset=utf-8",
	".wasm": "application/wasm",
	".webp": "image/webp",
	".ico":  "image/x-icon",
	".xml":  "application/xml",
	".map":  "application/json",
}

// ContentType of a file name, by extension.
func ContentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t, ok := extraTypes[ext]; ok {
		return t
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

func (p *Plan) planStatic(c *platform.Client, m *manifest.Manifest, st *State) error {
	s := m.Static
	if s == nil {
		return nil
	}
	bucketName := s.BucketName()
	bucket := firstBucket(st.Buckets, bucketName)
	if bucket.ID == "" {
		p.add(&Change{Resource: ResBucket, Name: bucketName, Action: Create, apply: func(ctx context.Context) error {
			out, err := c.CreateBucket(ctx, bucketName)
			if err != nil {
				return err
			}
			if out.ID == "" {
				return fmt.Errorf("the platform did not return the id of bucket %q", bucketName)
			}
			p.ids.Buckets[bucketName] = out.ID
			return nil
		}})
	} else {
		p.add(&Change{Resource: ResBucket, Name: bucketName, Action: Noop, Detail: bucket.ID})
	}
	bucketID := func() string { return p.ids.Buckets[bucketName] }

	local, err := LocalFiles(m.Abs(s.Dir))
	if err != nil {
		return platform.Errorf("invalid_manifest", "", "static.dir: %v", err)
	}
	remote := map[string][]platform.File{}
	for _, f := range st.Files[bucket.ID] {
		remote[f.Name] = append(remote[f.Name], f)
	}
	if len(local) == 0 {
		p.warn("static.dir %s has no files", s.Dir)
	}
	hasIndex := false
	for _, lf := range local {
		lf := lf
		if lf.Name == s.IndexFile() {
			hasIndex = true
		}
		cur := remote[lf.Name]
		upload := func(ctx context.Context) error {
			data, err := os.ReadFile(lf.Path)
			if err != nil {
				return err
			}
			return putFile(ctx, c, bucketID(), lf, data)
		}
		size := fmt.Sprintf("%d bytes", lf.Size)
		switch {
		case len(cur) == 0:
			p.add(&Change{Resource: ResFile, Name: lf.Name, Action: Create, Detail: size, apply: upload})
		case len(cur) > 1:
			p.add(&Change{Resource: ResFile, Name: lf.Name, Action: Update, Detail: fmt.Sprintf("%s (%d copies in the bucket)", size, len(cur)), apply: upload})
		case cur[0].Size != lf.Size || !strings.EqualFold(cur[0].HashSha256, lf.Sha256):
			d := size + ", content changed"
			if cur[0].HashSha256 == "" {
				d = size + ", the bucket has no hash"
			}
			p.add(&Change{Resource: ResFile, Name: lf.Name, Action: Update, Detail: d, apply: upload})
		default:
			p.add(&Change{Resource: ResFile, Name: lf.Name, Action: Noop, Detail: size})
		}
	}
	if !hasIndex && len(local) > 0 {
		p.warn("static: %s has no %s", s.Dir, s.IndexFile())
	}
	localNames := map[string]bool{}
	for _, lf := range local {
		localNames[lf.Name] = true
	}
	for _, name := range manifest.SortedKeys(remote) {
		if localNames[name] {
			continue
		}
		name, n := name, len(remote[name])
		p.orphan(&Change{Resource: ResFile, Name: name, Detail: "not in " + s.Dir, apply: func(ctx context.Context) error {
			for i := 0; i < n; i++ {
				if err := c.DeleteFile(ctx, bucketID(), name); err != nil && !platform.IsStatus(err, 404) {
					return err
				}
			}
			return nil
		}})
	}
	return nil
}

// putFile uploads a file and makes sure the bucket ends with one copy of it
// with the new content. Newer files services replace on PUT; older ones add
// a record per PUT (and serve the first one), so extra copies are deleted
// and the upload repeated if the copy left is not the new one.
func putFile(ctx context.Context, c *platform.Client, bucket string, lf LocalFile, data []byte) error {
	for attempt := 0; attempt < 4; attempt++ {
		if err := c.PutFile(ctx, bucket, lf.Name, ContentType(lf.Name), data); err != nil {
			return err
		}
		for i := 0; i < 16; i++ {
			list, err := c.ListFiles(ctx, bucket, lf.Name)
			if err != nil {
				return err
			}
			var copies []platform.File
			for _, f := range list {
				if f.Name == lf.Name {
					copies = append(copies, f)
				}
			}
			if len(copies) == 1 {
				if copies[0].HashSha256 == "" || strings.EqualFold(copies[0].HashSha256, lf.Sha256) {
					return nil
				}
				break // the new copy was deleted: upload again
			}
			if len(copies) == 0 {
				break
			}
			if err := c.DeleteFile(ctx, bucket, lf.Name); err != nil && !platform.IsStatus(err, 404) {
				return err
			}
		}
	}
	return fmt.Errorf("file %s: could not leave a single copy in the bucket", lf.Name)
}
