package fakeplatform

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
)

func platformError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

// serveQueues is the admin API of queues.<domain>.
func (f *Fake) serveQueues(w http.ResponseWriter, r *http.Request, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/v1/queues" {
		switch r.Method {
		case "GET":
			names := []string{}
			for n := range f.Queues {
				names = append(names, n)
			}
			writeJSON(w, 200, names)
		case "POST":
			var in struct{ Name string }
			json.Unmarshal(body, &in)
			if _, ok := f.Queues[in.Name]; ok {
				platformError(w, 409, "queue_exists", "queue already exists")
				return
			}
			f.Queues[in.Name] = 0
			writeJSON(w, 201, map[string]any{"name": in.Name})
		}
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/v1/queues/")
	n, ok := f.Queues[name]
	if !ok {
		platformError(w, 404, "queue_not_found", "queue not found")
		return
	}
	if r.Method == "DELETE" {
		delete(f.Queues, name)
		w.WriteHeader(204)
		return
	}
	out := map[string]any{"name": name, "reads": 0, "writes": 0}
	if !f.NoQueueLen {
		out["len"] = n
	}
	writeJSON(w, 200, out)
}

// serveKV is the part of kvnode.<domain> hola uses.
func (f *Fake) serveKV(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/v1/collections" {
		names := []string{}
		for n := range f.KV {
			names = append(names, n)
		}
		sort.Strings(names)
		writeJSON(w, 200, map[string]any{"collections": names})
		return
	}
	name, sub, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/collections/"), "/")
	keys, ok := f.KV[name]
	switch {
	case r.Method == "POST":
		if !ok {
			f.KV[name] = nil
		}
		writeJSON(w, 200, map[string]any{"collection": name})
	case !ok:
		platformError(w, 404, "missing_collection", "missing collection")
	case r.Method == "DELETE":
		delete(f.KV, name)
		writeJSON(w, 200, map[string]any{"collection": name})
	case sub == "keys":
		items := []map[string]string{}
		for _, k := range keys {
			items = append(items, map[string]string{"key": k})
			break
		}
		writeJSON(w, 200, map[string]any{"items": items, "next": ""})
	}
}
