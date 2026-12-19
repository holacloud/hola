package manifest

import (
	"reflect"
	"testing"
)

func TestParseMemory(t *testing.T) {
	for in, want := range map[string]int64{"512Mi": 512 << 20, "1Gi": 1 << 30, "256M": 256e6, "1.5G": 1.5e9, "1048576": 1 << 20, "64 MiB": 64 << 20} {
		if got, err := ParseMemory(in); err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "lots", "1T", "-1Mi"} {
		if _, err := ParseMemory(bad); err == nil {
			t.Errorf("%q must fail", bad)
		}
	}
	if FormatMemory(512<<20) != "512Mi" || FormatMemory(2<<30) != "2Gi" || FormatMemory(1000) != "1000" {
		t.Fatal("FormatMemory")
	}
}

func TestValidateCron(t *testing.T) {
	for _, ok := range []string{"0 3 * * *", "*/15 * * * 1-5", "0 0 1,15 * 0", "@daily", "5-10/2 8-18 * 1-12 7"} {
		if err := ValidateCron(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "* * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "*/0 * * * *", "5-1 * * * *", "@sometimes", "a * * * *"} {
		if err := ValidateCron(bad); err == nil {
			t.Errorf("%q must fail", bad)
		}
	}
}

func TestLambdaRoutePathsWithContainers(t *testing.T) {
	m := &Manifest{Lambdas: []Lambda{{Name: "a", Path: "/api/x/{id}"}}}
	if got := LambdaRoutePaths(m); !reflect.DeepEqual(got, []string{"/"}) {
		t.Fatalf("alone: %v", got)
	}
	m.Containers = []Container{{Name: "web", Path: "/svc"}}
	if got := LambdaRoutePaths(m); !reflect.DeepEqual(got, []string{"/"}) {
		t.Fatalf("container elsewhere: %v", got)
	}
	m.Containers[0].Path = "/"
	if got := LambdaRoutePaths(m); !reflect.DeepEqual(got, []string{"/api/x"}) {
		t.Fatalf("container at /: %v", got)
	}
}

func TestContainerEnvAndDefaults(t *testing.T) {
	m := &Manifest{Config: map[string]string{"A": "1", "B": "2"}}
	c := Container{Name: "x", Env: map[string]string{"B": "3"}}
	if env := m.ContainerEnv(c); !reflect.DeepEqual(env, map[string]string{"A": "1", "B": "3"}) {
		t.Fatalf("env: %v", env)
	}
	if mem, _ := c.MemoryBytes(); c.InternalPort() != 8080 || c.CPUs() != 0.5 || mem != 512<<20 || c.RoutePath() != "" {
		t.Fatal("defaults")
	}
	m2, err := Parse([]byte("project: x\nbuckets: []\n"))
	if err != nil || !m2.Declared("buckets") || m2.Declared("containers") {
		t.Fatalf("declared: %v", err)
	}
}
