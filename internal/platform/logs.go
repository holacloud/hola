package platform

import (
	"bufio"
	"encoding/json"
	"io"
	"strconv"
	"strings"
)

// LogEvent is one event of a project logger.
type LogEvent struct {
	Metadata map[string]any `json:"metadata"`
	Message  string         `json:"message"`
}

// Str returns a metadata value as text.
func (e *LogEvent) Str(key string) string {
	switch v := e.Metadata[key].(type) {
	case nil:
		return ""
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// ReadLogEvents parses the output of the filter endpoint: project loggers
// store frames "<metadata len>:<message len>:<metadata json>:<message>\n".
// The filter endpoint matches line by line, so a multi-line message may
// arrive split: lines that are not a frame are appended to the previous
// event; lines before any frame become events without metadata.
func ReadLogEvents(r io.Reader, emit func(*LogEvent) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var pending *LogEvent
	flush := func() error {
		if pending == nil {
			return nil
		}
		e := pending
		pending = nil
		return emit(e)
	}
	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimSuffix(line, "\n")
			if ev, ok := parseFrame(line); ok {
				if ferr := flush(); ferr != nil {
					return ferr
				}
				if len(ev.Message) >= ev.expect {
					if eerr := emit(&ev.LogEvent); eerr != nil {
						return eerr
					}
				} else {
					pending = &ev.LogEvent
				}
			} else if pending != nil {
				pending.Message += "\n" + line
			} else {
				if eerr := emit(&LogEvent{Metadata: map[string]any{}, Message: line}); eerr != nil {
					return eerr
				}
			}
		}
		if err == io.EOF {
			return flush()
		}
		if err != nil {
			if ferr := flush(); ferr != nil {
				return ferr
			}
			return err
		}
		// a complete event is not held back while following
		if pending != nil && br.Buffered() == 0 {
			if ferr := flush(); ferr != nil {
				return ferr
			}
		}
	}
}

type frame struct {
	LogEvent
	expect int
}

func parseFrame(line string) (frame, bool) {
	var f frame
	i := strings.IndexByte(line, ':')
	if i <= 0 || i > 20 {
		return f, false
	}
	metaLen, err := strconv.Atoi(line[:i])
	if err != nil || metaLen < 2 {
		return f, false
	}
	rest := line[i+1:]
	j := strings.IndexByte(rest, ':')
	if j <= 0 || j > 20 {
		return f, false
	}
	msgLen, err := strconv.Atoi(rest[:j])
	if err != nil || msgLen < 0 {
		return f, false
	}
	rest = rest[j+1:]
	if len(rest) < metaLen+1 || rest[metaLen] != ':' {
		return f, false
	}
	meta := map[string]any{}
	if json.Unmarshal([]byte(rest[:metaLen]), &meta) != nil {
		return f, false
	}
	f.Metadata = meta
	f.Message = rest[metaLen+1:]
	f.expect = msgLen
	return f, true
}
