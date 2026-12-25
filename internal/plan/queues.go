package plan

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/holacloud/hola/internal/manifest"
	"github.com/holacloud/hola/internal/platform"
)

// errKept is returned by the apply of a deletion that found data: the
// resource stays and the deploy goes on.
var errKept = errors.New("kept: it has data")

// named is a queue or a KVNode collection of the project.
type named struct {
	Name string
	// Holds says why it can not be deleted ("" when it is empty).
	Holds string
}

// namedKind is how to work with the queues or the collections: both are only
// a name with data inside.
type namedKind struct {
	key, resource, what string
	wanted              func(*manifest.Manifest) []string
	list                func(context.Context) ([]string, error)
	create              func(context.Context, string) error
	delete              func(context.Context, string) error
	// holds says why it is not empty ("" when it is known to be empty).
	holds func(context.Context, string) (string, error)
}

func queueKind(c *platform.Client) namedKind {
	return namedKind{
		key: "queues", resource: ResQueue, what: "queue",
		wanted: func(m *manifest.Manifest) []string { return m.Queues },
		list:   c.ListQueues, create: c.CreateQueue, delete: c.DeleteQueue,
		holds: func(ctx context.Context, name string) (string, error) {
			q, err := c.GetQueue(ctx, name)
			switch {
			case err != nil:
				return "", err
			case q.Len == nil:
				return "the platform does not say if it has messages", nil
			case *q.Len != 0:
				return fmt.Sprintf("it has %d messages", *q.Len), nil
			}
			return "", nil
		},
	}
}

func kvKind(c *platform.Client) namedKind {
	return namedKind{
		key: "kv", resource: ResKV, what: "collection",
		wanted: func(m *manifest.Manifest) []string { return m.KV },
		list:   c.ListKV, create: c.CreateKV, delete: c.DeleteKV,
		holds: func(ctx context.Context, name string) (string, error) {
			empty, err := c.KVEmpty(ctx, name)
			if err != nil || empty {
				return "", err
			}
			return "it has keys", nil
		},
	}
}

// read lists the resources of the project. Only the ones that are not in
// the manifest are checked for data (they are what --prune would delete).
func (k namedKind) read(ctx context.Context, m *manifest.Manifest) ([]named, error) {
	names, err := k.list(ctx)
	if err != nil {
		e := *platform.AsError(err)
		e.Message = "can not list the " + k.key + " of the project: " + e.Message
		if e.Hint == "" {
			e.Hint = "remove " + k.key + ": from hola.yaml if this platform does not have that service"
		}
		return nil, &e
	}
	sort.Strings(names)
	out := make([]named, len(names))
	for i, name := range names {
		out[i].Name = name
		if !m.Declared(k.key) || contains(k.wanted(m), name) {
			continue
		}
		holds, err := k.holds(ctx, name)
		if err != nil {
			holds = "can not tell if it is empty: " + platform.AsError(err).Message
		}
		out[i].Holds = holds
	}
	return out, nil
}

// planNamed creates the missing queues or collections. With the key
// declared, the others are orphans, and --prune deletes only the empty ones:
// their content is data.
func (p *Plan) planNamed(k namedKind, m *manifest.Manifest, current []named) {
	exists := map[string]bool{}
	for _, n := range current {
		exists[n.Name] = true
	}
	for _, name := range k.wanted(m) {
		name := name
		if exists[name] {
			p.add(&Change{Resource: k.resource, Name: name, Action: Noop})
			continue
		}
		p.add(&Change{Resource: k.resource, Name: name, Action: Create, apply: func(ctx context.Context) error { return k.create(ctx, name) }})
	}
	if !m.Declared(k.key) {
		return
	}
	for _, n := range current {
		n := n
		if contains(k.wanted(m), n.Name) {
			continue
		}
		if n.Holds != "" {
			p.add(&Change{Resource: k.resource, Name: n.Name, Action: Orphan, NoPrune: true, Detail: n.Holds + ": hola only deletes empty ones"})
			continue
		}
		p.orphan(&Change{Resource: k.resource, Name: n.Name, Detail: "empty", apply: func(ctx context.Context) error {
			// somebody may have written since the plan
			holds, err := k.holds(ctx, n.Name)
			if platform.IsStatus(err, 404) {
				return nil // already gone
			}
			if err != nil {
				holds = "can not tell if it is empty: " + platform.AsError(err).Message
			}
			if holds != "" {
				p.warn("%s %s was not deleted: %s", k.what, n.Name, holds)
				return errKept
			}
			return k.delete(ctx, n.Name)
		}})
	}
}

// QueueNames are the queues of the project (when they were read).
func (st *State) QueueNames() []string { return names(st.Queues) }

// KVNames are the KVNode collections of the project (when they were read).
func (st *State) KVNames() []string { return names(st.KV) }

func names(list []named) []string {
	out := []string{}
	for _, n := range list {
		out = append(out, n.Name)
	}
	return out
}
