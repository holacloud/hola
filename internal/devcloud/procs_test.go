//go:build unix

package devcloud

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as a platform service: DEVCLOUD_HELPER=listen
// listens on DEVCLOUD_PORT and starts a grandchild (sleep) whose pid it
// writes to DEVCLOUD_PIDFILE; it exits on SIGINT, or right away with
// DEVCLOUD_HELPER=crash.
func TestMain(m *testing.M) {
	switch os.Getenv("DEVCLOUD_HELPER") {
	case "listen":
		ln, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("DEVCLOUD_PORT"))
		if err != nil {
			fmt.Println(err)
			os.Exit(3)
		}
		child := exec.Command("sleep", "60")
		_ = child.Start()
		_ = os.WriteFile(os.Getenv("DEVCLOUD_PIDFILE"), []byte(strconv.Itoa(child.Process.Pid)), 0o600)
		fmt.Println("helper listening; secret env:", os.Getenv("HOLA_API_KEY"))
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT)
		if os.Getenv("DEVCLOUD_IGNORE_SIGINT") == "" {
			<-ch
			ln.Close()
			os.Exit(0)
		}
		select {}
	case "crash":
		fmt.Println("boom")
		os.Exit(7)
	}
	os.Exit(m.Run())
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func helper(t *testing.T, l Layout, name, mode string, port int, extra ...string) (Service, string) {
	pidfile := l.Root + "/" + name + ".pid"
	return Service{
		Name: name, Bin: os.Args[0], Dir: l.Root,
		Env:   append([]string{"DEVCLOUD_HELPER=" + mode, "DEVCLOUD_PORT=" + strconv.Itoa(port), "DEVCLOUD_PIDFILE=" + pidfile}, extra...),
		Ports: []int{port},
	}, pidfile
}

func readPid(t *testing.T, file string) int {
	t.Helper()
	for i := 0; i < 50; i++ {
		if b, err := os.ReadFile(file); err == nil && len(b) > 0 {
			pid, _ := strconv.Atoi(string(b))
			return pid
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no pid file")
	return 0
}

func waitDead(pid int) bool {
	for i := 0; i < 100; i++ {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		// reap if it is our zombie (not the case for grandchildren)
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestSupervisorStartStopNoOrphans(t *testing.T) {
	t.Setenv("HOLA_API_KEY", "must-not-leak")
	l := LayoutFor(t.TempDir())
	if err := l.Ensure(); err != nil {
		t.Fatal(err)
	}
	s := NewSupervisor(l)
	p1, p2 := freePort(t), freePort(t)
	svc1, pid1 := helper(t, l, "first", "listen", p1)
	svc2, pid2 := helper(t, l, "second", "listen", p2, "DEVCLOUD_IGNORE_SIGINT=1")
	ctx := context.Background()
	if err := s.Start(ctx, svc1); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, svc2); err != nil {
		t.Fatal(err)
	}
	if !portOpen(p1) || !portOpen(p2) {
		t.Fatal("not listening")
	}
	g1, g2 := readPid(t, pid1), readPid(t, pid2)
	old := stopTimeout
	stopTimeout = 300 * time.Millisecond // second ignores SIGINT: killed
	defer func() { stopTimeout = old }()
	s.Stop()
	if portOpen(p1) || portOpen(p2) {
		t.Fatal("still listening after Stop")
	}
	if !waitDead(g1) || !waitDead(g2) {
		t.Fatal("grandchildren survived (process group not killed)")
	}
	select {
	case ex := <-s.Exited:
		t.Fatalf("a requested stop is not an unexpected exit: %v", ex)
	default:
	}
	log, _ := os.ReadFile(l.Log("first"))
	if !strings.Contains(string(log), "helper listening; secret env: \n") {
		t.Fatalf("the user's HOLA_* environment leaked to the service (or no log): %q", log)
	}
}

func TestSupervisorReportsCrashes(t *testing.T) {
	l := LayoutFor(t.TempDir())
	_ = l.Ensure()
	s := NewSupervisor(l)
	old := startTimeout
	startTimeout = 5 * time.Second
	defer func() { startTimeout = old }()

	// dies while starting: Start fails with the log
	svc, _ := helper(t, l, "crasher", "crash", freePort(t))
	err := s.Start(context.Background(), svc)
	if code(err) != "service_failed" || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("start of a crashing service: %v", err)
	}
	<-s.Exited // also reported

	// dies later: reported on Exited
	port := freePort(t)
	svc, pidfile := helper(t, l, "victim", "listen", port)
	if err := s.Start(context.Background(), svc); err != nil {
		t.Fatal(err)
	}
	_ = readPid(t, pidfile)
	s.mu.Lock()
	victim := s.procs[len(s.procs)-1].cmd.Process
	s.mu.Unlock()
	_ = victim.Kill()
	select {
	case ex := <-s.Exited:
		if ex.Name != "victim" || ex.Log != l.Log("victim") || !strings.Contains(ex.LogTail, "helper listening") {
			t.Fatalf("exit: %+v", ex)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("crash not reported")
	}
	s.Stop()
}
