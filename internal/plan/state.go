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
	if m.Static != nil {
		ids.Buckets[m.Static.BucketName()] = firstBucket(st.Buckets, m.Static.BucketName()).ID
	}
	return ids
}
