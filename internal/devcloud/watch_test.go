package devcloud

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestDebouncer(t *testing.T) {
	t0 := time.Unix(0, 0)
	d := &Debouncer{Quiet: 300 * time.Millisecond}
	if d.Ready(t0) != nil {
		t.Fatal("nothing pending")
	}
	d.Add([]string{"b"}, t0)
	d.Add(nil, t0.Add(250*time.Millisecond)) // no change: does not extend
	if got := d.Ready(t0.Add(299 * time.Millisecond)); got != nil {
		t.Fatalf("too early: %v", got)
	}
	d.Add([]string{"a", "b"}, t0.Add(200*time.Millisecond)) // a new change restarts the quiet period
	if got := d.Ready(t0.Add(400 * time.Millisecond)); got != nil {
		t.Fatalf("quiet period restarted: %v", got)
	}
	if got := d.Ready(t0.Add(500 * time.Millisecond)); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("ready: %v", got)
	}
	if d.Ready(t0.Add(time.Second)) != nil {
		t.Fatal("released twice")
	}
}

func TestSnapshotDiff(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("public/index.html", "a")
	write("public/css/x.css", "a")
	write("public/node_modules/big.js", "a")
	write("api/f.js", "a")
	paths := []string{filepath.Join(dir, "public"), filepath.Join(dir, "api", "f.js"), filepath.Join(dir, "missing.js")}
	s0 := TakeSnapshot(paths)
	if len(s0) != 3 {
		t.Fatalf("snapshot: %v", s0)
	}
	write("public/css/x.css", "bb")               // modified
	write("public/new.html", "a")                 // added
	_ = os.Remove(filepath.Join(dir, "api/f.js")) // removed
	write("public/node_modules/big.js", "bb")     // ignored
	got := TakeSnapshot(paths).Diff(s0)
	want := []string{filepath.Join(dir, "api/f.js"), filepath.Join(dir, "public/css/x.css"), filepath.Join(dir, "public/new.html")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diff:\n got %v\nwant %v", got, want)
	}
}

func TestWatchDebouncesAndFollowsTheList(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.js")
	b := filepath.Join(dir, "b.js")
	_ = os.WriteFile(a, []byte("1"), 0o644)
	_ = os.WriteFile(b, []byte("1"), 0o644)
	var mu sync.Mutex
	list := []string{a}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := Watch(ctx, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), list...)
	}, 10*time.Millisecond, 150*time.Millisecond)

	// a burst of writes is one report
	for i := 0; i < 5; i++ {
		_ = os.WriteFile(a, []byte("burst"+string(rune('0'+i))), 0o644)
		time.Sleep(20 * time.Millisecond)
	}
	_ = os.WriteFile(b, []byte("not watched"), 0o644)
	select {
	case got := <-out:
		if !reflect.DeepEqual(got.Paths, []string{a}) {
			t.Fatalf("report: %v", got.Paths)
		}
		close(got.Done)
	case <-time.After(3 * time.Second):
		t.Fatal("no report")
	}
	select {
	case got := <-out:
		t.Fatalf("second report for one burst: %v", got.Paths)
	case <-time.After(300 * time.Millisecond):
	}

	// the list is read again after a report: b is watched now
	mu.Lock()
	list = []string{a, b}
	mu.Unlock()
	_ = os.WriteFile(a, []byte("again"), 0o644)
	select {
	case got := <-out:
		close(got.Done)
	case <-time.After(3 * time.Second):
		t.Fatal("no report")
	}
	time.Sleep(50 * time.Millisecond) // the watcher adopts the new root
	_ = os.WriteFile(b, []byte("changed"), 0o644)
	select {
	case got := <-out:
		if !reflect.DeepEqual(got.Paths, []string{b}) {
			t.Fatalf("report: %v", got.Paths)
		}
		close(got.Done)
	case <-time.After(3 * time.Second):
		t.Fatal("b not watched")
	}
}
