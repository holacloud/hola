package cli

import (
	"bufio"
	"io"
	"strings"
	"testing"
	"time"
)

type pipeReader struct {
	lines chan string
}

func ioPipe() (*pipeReader, *io.PipeWriter) {
	r, w := io.Pipe()
	p := &pipeReader{lines: make(chan string, 100)}
	go func() {
		s := bufio.NewScanner(r)
		for s.Scan() {
			p.lines <- s.Text()
		}
		close(p.lines)
	}()
	return p, w
}

func (p *pipeReader) line(t *testing.T) string {
	t.Helper()
	select {
	case l := <-p.lines:
		return strings.TrimSpace(l)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for output")
	}
	return ""
}
