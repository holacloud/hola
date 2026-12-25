// Package plan reads the current state of a project and computes the changes
// needed to reach the manifest. Changes carry the function that applies
// them, so `hola deploy` is `hola plan` + apply in order.
package plan

import (
	"context"
	"fmt"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// State is what exists in the project.
type State struct {
	Databases   []platform.Database
	Collections map[string][]platform.Collection       // db id -> collections
	Indexes     map[string]map[string][]platform.Index // db id -> collection -> indexes
	Buckets     []platform.Bucket
	Files       map[string][]platform.File // bucket id -> files
	Lambdas     []platform.Lambda          // with code for the ones read in full
	Project     *platform.Project
	ProjectErr  error
	// RunServices are the containers of the project (read when the
	// manifest has containers, or with Everything).
	RunServices []platform.RunService
	RunRead     bool
	RunErr      error // with Everything: run could not be read
	// ProjectConfig is the project config (values) and secrets (names) in
	// Glue, read when the manifest has config or secrets, or with
	// Everything.
	ProjectConfig *platform.ProjectConfig
	ConfigRead    bool
	ConfigErr     error // with Everything: Glue config could not be read
	// Queues and KV are read when the manifest declares them, or with
	// Everything.
	Queues, KV       []named
	QueuesErr, KVErr error // with Everything: they could not be read
	// App is the app recorded in the project ("" when none, or when the
	// project could not be read).
	App string
}

// needsProjectConfig reports whether the plan needs the project config
// (wanted: it is read too for containers, to redeploy them when it changed).
func needsProjectConfig(m *manifest.Manifest) bool {
	return len(m.Config) > 0 || len(m.Secrets) > 0 || m.Declared("config") || m.Declared("secrets")
}

// ReadOptions say how much to read.
type ReadOptions struct {
	ProjectID string
	// Everything reads collections/indexes of every database and the code of
	// every lambda (pull); otherwise only the ones of the manifest.
	Everything bool
	// SkipRouters does not read the project (routers).
	SkipRouters bool
	// NoCode does not read the code of the lambdas (listing only).
	NoCode bool
}

// ReadState reads the state relevant for the manifest.
func ReadState(ctx context.Context, c *platform.Client, m *manifest.Manifest, o ReadOptions) (*State, error) {
	st := &State{
		Collections: map[string][]platform.Collection{},
		Indexes:     map[string]map[string][]platform.Index{},
		Files:       map[string][]platform.File{},
	}
	var err error

	if st.Databases, err = c.ListDatabases(ctx); err != nil {
		return nil, err
	}
	for _, db := range st.Databases {
		if _, managed := m.Databases[db.Name]; !managed && !o.Everything {
			continue
		}
		if dup := firstDatabase(st.Databases, db.Name); dup.ID != db.ID {
			continue // duplicated names: only the first one is managed
		}
		cols, err := c.ListCollections(ctx, db.ID)
		if err != nil {
			return nil, err
		}
		st.Collections[db.ID] = cols
		st.Indexes[db.ID] = map[string][]platform.Index{}
		for _, col := range cols {
			ixs, err := c.ListIndexes(ctx, db.ID, col.Name)
			if err != nil {
				return nil, err
			}
			st.Indexes[db.ID][col.Name] = ixs
		}
	}

	if st.Buckets, err = c.ListBuckets(ctx); err != nil {
		return nil, err
	}
	if m.Static != nil {
		if b := firstBucket(st.Buckets, m.Static.BucketName()); b.ID != "" {
			if st.Files[b.ID], err = c.ListFiles(ctx, b.ID, ""); err != nil {
				return nil, err
			}
		}
	}
	if m.Declared("buckets") {
		// files of the orphan buckets: only empty ones are deleted
		managed := map[string]bool{}
		for _, name := range m.BucketNames() {
			managed[firstBucket(st.Buckets, name).ID] = true
		}
		for _, b := range st.Buckets {
			if managed[b.ID] {
				continue
			}
			if st.Files[b.ID], err = c.ListFiles(ctx, b.ID, ""); err != nil {
				return nil, err
			}
		}
	}

	for _, s := range []struct {
		kind namedKind
		list *[]named
		err  *error
	}{{queueKind(c), &st.Queues, &st.QueuesErr}, {kvKind(c), &st.KV, &st.KVErr}} {
		if !m.Declared(s.kind.key) && !o.Everything {
			continue
		}
		if *s.list, err = s.kind.read(ctx, m); err != nil {
			if !o.Everything {
				return nil, err
			}
			*s.err = err
		}
	}

	if len(m.Containers) > 0 || m.Declared("containers") || o.Everything {
		st.RunServices, err = c.ListRunServices(ctx)
		switch {
		case err == nil:
			st.RunRead = true
		case o.Everything:
			st.RunErr, st.RunServices = err, nil
		default:
			e := platform.AsError(err)
			return nil, &platform.Error{Code: e.Code, Message: "can not list the containers (run services): " + e.Message,
				Hint: "run must accept the project API key through Glue (run.<domain>/api)", Status: e.Status, Service: e.Service, Request: e.Request}
		}
	}

	if needsProjectConfig(m) || len(m.Containers) > 0 || o.Everything {
		if o.ProjectID == "" {
			return nil, fmt.Errorf("project id required to read the project config")
		}
		st.ProjectConfig, err = c.GetProjectConfig(ctx, o.ProjectID)
		switch {
		case err == nil:
			st.ConfigRead = true
		case o.Everything || !needsProjectConfig(m):
			st.ConfigErr, st.ProjectConfig = err, nil
		default:
			e := platform.AsError(err)
			hint := e.Hint
			if e.Status == 404 || e.Status == 405 {
				hint = "this Glue has no project config yet (GET /v0/projects/{id}/config): update Glue, or remove config:/secrets: from hola.yaml"
			}
			return nil, &platform.Error{Code: e.Code, Message: "can not read the project config and secrets: " + e.Message,
				Hint: hint, Status: e.Status, Service: e.Service, Request: e.Request}
		}
	}

	list, err := c.ListLambdas(ctx)
	if err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, l := range m.Lambdas {
		wanted[l.Name] = true
	}
	for _, l := range list {
		if (wanted[l.Name] || o.Everything) && !o.NoCode {
			full, err := c.GetLambda(ctx, l.ID)
			if err != nil {
				return nil, err
			}
			full.ID = l.ID
			l = *full
		}
		st.Lambdas = append(st.Lambdas, l)
	}

	if !o.SkipRouters {
		if o.ProjectID == "" {
			return nil, fmt.Errorf("project id required to read routers")
		}
		st.Project, st.ProjectErr = c.GetProject(ctx, o.ProjectID)
		if st.ProjectErr != nil {
			st.Project = nil
		} else {
			st.App = st.Project.App
		}
	} else if o.ProjectID != "" {
		// only to know which app the project has (best effort)
		if pr, err := c.GetProject(ctx, o.ProjectID); err == nil {
			st.App = pr.App
		}
	}
	return st, nil
}

func firstDatabase(dbs []platform.Database, name string) platform.Database {
	for _, d := range dbs {
		if d.Name == name {
			return d
		}
	}
	return platform.Database{}
}

func firstBucket(bs []platform.Bucket, name string) platform.Bucket {
	for _, b := range bs {
		if b.Name == name {
			return b
		}
	}
	return platform.Bucket{}
}

// IDs maps the names of the manifest to platform ids. Empty ids are pending
// (created during the deploy).
type IDs struct {
	DBs     map[string]string
	Buckets map[string]string
}

// KnownIDs returns the ids of the existing resources the manifest references.
func (st *State) KnownIDs(m *manifest.Manifest) *IDs {
	ids := &IDs{DBs: map[string]string{}, Buckets: map[string]string{}}
	for name := range m.Databases {
		ids.DBs[name] = firstDatabase(st.Databases, name).ID
	}
	for _, name := range m.BucketNames() {
		ids.Buckets[name] = firstBucket(st.Buckets, name).ID
	}
	return ids
}
