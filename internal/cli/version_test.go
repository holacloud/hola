package cli

import (
	"bytes"
	"context"
	"runtime/debug"
	"strings"
	"testing"
)

func TestBuildVersion(t *testing.T) {
	bi := func(main string, settings ...string) *debug.BuildInfo {
		b := &debug.BuildInfo{Main: debug.Module{Path: "github.com/holacloud/hola", Version: main}}
		for i := 0; i+1 < len(settings); i += 2 {
			b.Settings = append(b.Settings, debug.BuildSetting{Key: settings[i], Value: settings[i+1]})
		}
		return b
	}
	cases := []struct {
		name, set string
		bi        *debug.BuildInfo
		want      string
	}{
		{"ldflags wins", "v1.2.3", bi("v0.1.0"), "v1.2.3"},
		{"go install tag", "dev", bi("v0.1.0"), "v0.1.0"},
		{"go install pseudo", "dev", bi("v0.0.0-20261220142642-c3330809587c"), "v0.0.0-20261220142642-c3330809587c"},
		{"local build", "dev", bi("(devel)", "vcs.revision", "c3330809587c1234567890", "vcs.modified", "false"), "dev+c3330809587c"},
		{"local dirty", "dev", bi("(devel)", "vcs.revision", "c3330809587c1234567890", "vcs.modified", "true"), "dev+c3330809587c-dirty"},
		{"no info", "dev", bi("(devel)"), "dev"},
	}
	for _, c := range cases {
		if got := buildVersion(c.set, c.bi); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestVersionFlag(t *testing.T) {
	for _, args := range [][]string{{"version"}, {"--version"}, {"-version"}} {
		var out, errb bytes.Buffer
		a := &App{Stdout: &out, Stderr: &errb}
		if code := a.Run(context.Background(), args); code != ExitOK {
			t.Fatalf("%v: exit %d, stderr %s", args, code, errb.String())
		}
		if !strings.HasPrefix(out.String(), "hola ") {
			t.Fatalf("%v: output %q", args, out.String())
		}
	}
}
