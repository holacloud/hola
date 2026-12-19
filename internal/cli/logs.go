package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/holacloud/hola/internal/platform"
)

func regexpQuote(s string) string { return regexp.QuoteMeta(s) }

func jsonLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return buf.Bytes(), err
}

// formatEvent renders an event as one text line:
// <ts> <level> <source> [resource] message
func formatEvent(e *platform.LogEvent) string {
	ts := e.Str("ts")
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		ts = t.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	level := e.Str("level")
	if level == "" {
		level = "-"
	}
	source := e.Str("source")
	if source == "" {
		source = "-"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %-5s %-6s", ts, level, source)
	if r := e.Str("resource_id"); r != "" {
		fmt.Fprintf(&b, " [%s]", shortID(r))
	}
	b.WriteString(" ")
	b.WriteString(e.Message)
	return strings.TrimRight(b.String(), " ")
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// quiet is how long the stream must be idle to consider the history done
// when following.
var quiet = 400 * time.Millisecond

// streamEvents prints the events of body. Without follow it prints the last
// tail events at the end. With follow it buffers the history (last tail
// events) until the stream goes quiet, then prints every new event.
func streamEvents(ctx context.Context, body io.Reader, follow bool, tail int, keep func(*platform.LogEvent) bool, print func(*platform.LogEvent)) error {
	events := make(chan *platform.LogEvent, 256)
	done := make(chan error, 1)
	go func() {
		done <- platform.ReadLogEvents(body, func(e *platform.LogEvent) error {
			select {
			case events <- e:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		close(events)
	}()

	var ring []*platform.LogEvent
	buffering := tail > 0
	push := func(e *platform.LogEvent) {
		if !keep(e) {
			return
		}
		if !buffering {
			print(e)
			return
		}
		ring = append(ring, e)
		if len(ring) > tail {
			ring = ring[len(ring)-tail:]
		}
	}
	flushRing := func() {
		for _, e := range ring {
			print(e)
		}
		ring = nil
		buffering = false
	}

	timer := time.NewTimer(quiet)
	defer timer.Stop()
	for {
		select {
		case e, ok := <-events:
			if !ok {
				flushRing()
				err := <-done
				if err == context.Canceled || ctx.Err() != nil {
					return nil
				}
				return err
			}
			push(e)
			if follow && buffering {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(quiet)
			}
		case <-timer.C:
			if follow && buffering {
				flushRing()
			}
		case <-ctx.Done():
			flushRing()
			return nil
		}
	}
}
