package devcloud

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The watcher polls (no platform specific notification API, no
// dependency): every interval it stats the watched files and directories
// (recursively) and, once nothing changed for the quiet period, reports
// the paths that changed since the last report.

type fileStamp struct {
	size    int64
	modTime time.Time
	mode    fs.FileMode
}

// Snapshot is the state of the watched paths.
type Snapshot map[string]fileStamp

// TakeSnapshot stats paths: files, and every file under directories.
// Missing paths are left out (their removal is a change).
func TakeSnapshot(paths []string) Snapshot {
	s := Snapshot{}
	for _, p := range paths {
		_ = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != p && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == ".hola") {
					return filepath.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			s[path] = fileStamp{size: info.Size(), modTime: info.ModTime(), mode: info.Mode()}
			return nil
		})
	}
	return s
}

// Diff returns the paths added, removed or modified from old to s, sorted.
func (s Snapshot) Diff(old Snapshot) []string {
	var out []string
	for p, st := range s {
		if o, ok := old[p]; !ok || o != st {
			out = append(out, p)
		}
	}
	for p := range old {
		if _, ok := s[p]; !ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// Debouncer accumulates changes and releases them once no new change came
// for Quiet.
type Debouncer struct {
	Quiet   time.Duration
	pending map[string]bool
	last    time.Time
}

// Add records changed paths at now.
func (d *Debouncer) Add(paths []string, now time.Time) {
	if len(paths) == 0 {
		return
	}
	if d.pending == nil {
		d.pending = map[string]bool{}
	}
	for _, p := range paths {
		d.pending[p] = true
	}
	d.last = now
}

// Ready returns the pending paths (sorted) when the quiet period passed,
// and forgets them.
func (d *Debouncer) Ready(now time.Time) []string {
	if len(d.pending) == 0 || now.Sub(d.last) < d.Quiet {
		return nil
	}
	out := make([]string, 0, len(d.pending))
	for p := range d.pending {
		out = append(out, p)
	}
	sort.Strings(out)
	d.pending = nil
	return out
}

// Batch is a report of changed paths. The receiver closes Done once it
// handled them (e.g. redeployed): only then the watcher reads the list
// again, so files added by the handling (a new lambda) are watched.
type Batch struct {
	Paths []string
	Done  chan struct{}
}

// Watch polls the paths returned by list (called again after each report,
// so a manifest change can add files) and sends the changed paths,
// debounced by quiet, on the returned channel until ctx ends. The first
// snapshot is taken before it returns: later changes are all seen.
func Watch(ctx context.Context, list func() []string, interval, quiet time.Duration) <-chan Batch {
	out := make(chan Batch)
	paths := list()
	snap := TakeSnapshot(paths)
	go watch(ctx, list, paths, snap, interval, quiet, out)
	return out
}

func watch(ctx context.Context, list func() []string, paths []string, snap Snapshot, interval, quiet time.Duration, out chan<- Batch) {
	d := &Debouncer{Quiet: quiet}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			next := TakeSnapshot(paths)
			d.Add(next.Diff(snap), now)
			snap = next
			if changed := d.Ready(now); changed != nil {
				b := Batch{Paths: changed, Done: make(chan struct{})}
				select {
				case out <- b:
				case <-ctx.Done():
					return
				}
				select {
				case <-b.Done:
				case <-ctx.Done():
					return
				}
				// keep the stamps of what was watched (changes made while
				// the report waited are seen on the next tick); adopt only
				// the roots that are new to the list
				next := list()
				snap = snap.within(next)
				for p, st := range TakeSnapshot(newRoots(next, paths)) {
					if _, ok := snap[p]; !ok {
						snap[p] = st
					}
				}
				paths = next
			}
		}
	}
}

func newRoots(next, old []string) []string {
	seen := map[string]bool{}
	for _, p := range old {
		seen[p] = true
	}
	var out []string
	for _, p := range next {
		if !seen[p] {
			out = append(out, p)
		}
	}
	return out
}

// within keeps the stamps of files under one of roots.
func (s Snapshot) within(roots []string) Snapshot {
	out := Snapshot{}
	for p, st := range s {
		for _, r := range roots {
			if p == r || strings.HasPrefix(p, r+string(filepath.Separator)) {
				out[p] = st
				break
			}
		}
	}
	return out
}

// Exists tells whether a path exists (for callers building watch lists).
func Exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
