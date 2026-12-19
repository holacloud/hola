package devcloud

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/holacloud/hola/internal/platform"
)

// Service is one platform process.
type Service struct {
	Name  string
	Bin   string
	Args  []string
	Env   []string // added to a minimal environment (see baseEnv)
	Dir   string   // working directory
	Ports []int    // ready when every port accepts connections
}

// Exit is an unexpected end of a service.
type Exit struct {
	Name    string
	Err     error
	LogTail string
	Log     string // log file
}

func (e Exit) Error() string {
	return fmt.Sprintf("%s exited: %v", e.Name, e.Err)
}

type proc struct {
	svc      Service
	cmd      *exec.Cmd
	log      *os.File
	done     chan struct{}
	err      error
	stopping atomic.Bool
}

// Supervisor starts services and stops them all (process groups: no
// orphans). Unexpected exits are sent to Exited.
type Supervisor struct {
	Layout Layout
	Exited chan Exit

	mu    sync.Mutex
	procs []*proc
}

// NewSupervisor returns a supervisor that logs to layout's logs dir.
func NewSupervisor(l Layout) *Supervisor {
	return &Supervisor{Layout: l, Exited: make(chan Exit, 16)}
}

// baseEnv is the environment of the services: the user's HOLA_*, GLUE_*,
// INCEPTION_*... variables would change their configuration (goconfig
// reads every field from the environment), so only the basics pass.
func baseEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "USER", "LANG", "LC_ALL", "TMPDIR", "TZ", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// Start runs the service and waits until its ports accept connections.
func (s *Supervisor) Start(ctx context.Context, svc Service) error {
	if !supported {
		return platform.Errorf("unsupported", "use Linux or macOS", "hola dev needs process groups (unix)")
	}
	logPath := s.Layout.Log(svc.Name)
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	fmt.Fprintf(lf, "\n--- hola dev: %s %s %s\n", time.Now().Format(time.RFC3339), svc.Bin, strings.Join(redactArgs(svc.Args), " "))
	cmd := exec.Command(svc.Bin, svc.Args...)
	cmd.Env = append(baseEnv(), svc.Env...)
	cmd.Dir = svc.Dir
	cmd.Stdout = lf
	cmd.Stderr = lf
	cmd.SysProcAttr = sysProcAttr()
	if err := cmd.Start(); err != nil {
		lf.Close()
		return platform.Errorf("service_failed", "check the binary (hola dev install)", "start %s: %v", svc.Name, err)
	}
	p := &proc{svc: svc, cmd: cmd, log: lf, done: make(chan struct{})}
	s.mu.Lock()
	s.procs = append(s.procs, p)
	s.mu.Unlock()
	go func() {
		p.err = cmd.Wait()
		lf.Close()
		close(p.done)
		if !p.stopping.Load() {
			if p.err == nil {
				p.err = fmt.Errorf("exit status 0")
			}
			s.Exited <- Exit{Name: svc.Name, Err: p.err, LogTail: tailFile(logPath, 20), Log: logPath}
		}
	}()
	return s.waitReady(ctx, p)
}

func (s *Supervisor) waitReady(ctx context.Context, p *proc) error {
	deadline := time.Now().Add(startTimeout)
	for _, port := range p.svc.Ports {
		for !portOpen(port) {
			select {
			case <-p.done:
				return platform.Errorf("service_failed", "see "+s.Layout.Log(p.svc.Name), "%s exited while starting: %v\n%s", p.svc.Name, p.err, tailFile(s.Layout.Log(p.svc.Name), 15))
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
			if time.Now().After(deadline) {
				return platform.Errorf("service_failed", "see "+s.Layout.Log(p.svc.Name), "%s did not listen on port %d in %s", p.svc.Name, port, startTimeout)
			}
		}
	}
	return nil
}

// Stop stops every service: the first one started (inceptiondb-saas, the
// storage of the others) last. SIGINT first, SIGKILL after stopTimeout.
func (s *Supervisor) Stop() {
	s.mu.Lock()
	procs := s.procs
	s.procs = nil
	s.mu.Unlock()
	if len(procs) == 0 {
		return
	}
	stopAll(procs[1:])
	stopAll(procs[:1])
}

func stopAll(procs []*proc) {
	var wg sync.WaitGroup
	for _, p := range procs {
		p.stopping.Store(true)
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case <-p.done:
				return
			default:
			}
			_ = interrupt(p.cmd.Process)
			select {
			case <-p.done:
			case <-time.After(stopTimeout):
				_ = kill(p.cmd.Process)
				<-p.done
			}
			// children of the service (none expected) go with its group
			_ = kill(p.cmd.Process)
		}()
	}
	wg.Wait()
}

// Running lists the names of the services started.
func (s *Supervisor) Running() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for _, p := range s.procs {
		names = append(names, p.svc.Name)
	}
	return names
}

// redactArgs hides the values of secret flags in the logs.
func redactArgs(args []string) []string {
	out := make([]string, len(args))
	copy(out, args)
	for i := 0; i+1 < len(out); i++ {
		f := strings.ToLower(out[i])
		if strings.Contains(f, "secret") || strings.Contains(f, "privatekey") || strings.Contains(f, "apikey") {
			out[i+1] = "***"
		}
	}
	return out
}

// tailFile returns the last n lines of a file.
func tailFile(path string, n int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	const max = 64 << 10
	if st, err := f.Stat(); err == nil && st.Size() > max {
		_, _ = f.Seek(st.Size()-max, io.SeekStart)
	}
	data, _ := io.ReadAll(f)
	lines := bytes.Split(bytes.TrimRight(data, "\n"), []byte("\n"))
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return string(bytes.Join(lines, []byte("\n")))
}
