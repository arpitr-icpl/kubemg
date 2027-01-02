package helmdrift

import (
	"strings"
	"time"

	kjson "k8s.io/apimachinery/pkg/util/json"
)

/*
 * Who wrote a field, from metadata.managedFields.
 *
 * The API server records, per tool and not per person, which fields each one
 * wrote last. An update that changes a value moves the field to whoever changed
 * it, so the record answers "did Helm write what is there now" without any
 * history. Two limits matter: a field that was deleted leaves no owner behind,
 * and a list the API owns as one value is owned whole by its last editor.
 */

type manager struct {
	name        string
	subresource string
	time        time.Time
	fields      map[string]any
}

// cursor is every manager's view of one place in the object.
type cursor []claim

type claim struct {
	manager *manager
	node    map[string]any
	// whole means everything below here is this manager's.
	whole bool
}

func readManagers(metadata map[string]any) (cursor, []*manager) {
	entries, _ := metadata["managedFields"].([]any)
	var at cursor
	var managers []*manager
	for _, item := range entries {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		m := &manager{}
		m.name, _ = entry["manager"].(string)
		m.subresource, _ = entry["subresource"].(string)
		m.fields, _ = entry["fieldsV1"].(map[string]any)
		if stamp, ok := entry["time"].(string); ok {
			m.time, _ = time.Parse(time.RFC3339, stamp)
		}
		if m.subresource == "status" || m.fields == nil {
			continue
		}
		managers = append(managers, m)
		at = append(at, claim{manager: m, node: m.fields})
	}
	return at, managers
}

func (c cursor) step(find func(node map[string]any) (any, bool)) cursor {
	var out cursor
	for _, at := range c {
		if at.whole {
			out = append(out, at)
			continue
		}
		next, ok := find(at.node)
		if !ok {
			continue
		}
		node, _ := next.(map[string]any)
		out = append(out, claim{manager: at.manager, node: node, whole: len(node) == 0})
	}
	return out
}

func (c cursor) field(name string) cursor {
	return c.step(func(node map[string]any) (any, bool) {
		next, ok := node["f:"+name]
		return next, ok
	})
}

// element finds a list entry. The API server keys an entry by more fields than
// a merge does (a port by number and protocol), so its key is matched against
// the live entry rather than rebuilt.
func (c cursor) element(live any, index int) cursor {
	return c.step(func(node map[string]any) (any, bool) {
		for name, next := range node {
			kind, encoded, ok := strings.Cut(name, ":")
			if !ok || (kind != "k" && kind != "v") {
				continue
			}
			var key any
			if kjson.Unmarshal([]byte(encoded), &key) != nil {
				continue
			}
			if kind == "v" {
				if sameScalar(key, live) {
					return next, true
				}
				continue
			}
			entry, isMap := live.(map[string]any)
			keys, _ := key.(map[string]any)
			matches := isMap && len(keys) > 0
			for field, value := range keys {
				matches = matches && sameScalar(value, entry[field])
			}
			if matches {
				return next, true
			}
		}
		return nil, false
	})
}

// last is the newest manager with a claim here, preferring one that is not Helm:
// two tools own a field together when both set it to the same value.
func (c cursor) last() *manager {
	var newest *manager
	for _, at := range c {
		m := at.manager
		switch {
		case newest == nil,
			isHelm(newest.name) && !isHelm(m.name),
			isHelm(newest.name) == isHelm(m.name) && m.time.After(newest.time):
			newest = m
		}
	}
	return newest
}

type writer int

const (
	byOther writer = iota
	byHelm
	byPerson
)

// GatewayManager is the name the API server gives a write KubeMG makes itself:
// the agent forwards it with no name of its own, and Go's HTTP client signs it.
// KubeMG's Helm engine and its manifest editor both write under it, so only the
// time tells them apart.
const GatewayManager = "Go-http-client"

// WritesReleases reports whether a manager is one that records Helm releases.
func WritesReleases(name string) bool { return isHelm(name) || name == GatewayManager }

// isHelm knows Helm by both its names: an object it writes is signed "helm",
// after the program, and its release record "Helm", after the user agent.
func isHelm(name string) bool {
	return name == "helm" || name == "Helm" || name == "helm-controller" || strings.HasPrefix(name, "terraform-provider-helm")
}

// peopleTools are the tools somebody makes a change by hand with.
var peopleTools = []string{
	"kubectl", "oc", "k9s", "Lens", "OpenLens", "Freelens", "node-fetch", "Mozilla", "dashboard", "headlamp", "rancher",
}

// writer sorts a manager into Helm, a person's tool, or something else - a
// controller, an operator, a pipeline.
func (c *comparison) writer(m *manager) writer {
	gateway := m.name == GatewayManager
	if isHelm(m.name) || gateway {
		switch {
		case c.opts.Current && c.opts.Gateway == gateway && c.writtenByRelease(m):
			return byHelm
		case gateway:
			return byPerson
		}
		return byOther
	}
	for _, tool := range peopleTools {
		if m.name == tool || strings.HasPrefix(m.name, tool+"-") {
			return byPerson
		}
	}
	return byOther
}

// writtenByRelease reports whether a write was the release's own. Helm records
// the release after the last object, so a later write is somebody else's.
func (c *comparison) writtenByRelease(m *manager) bool {
	if c.opts.Written.IsZero() || m.time.IsZero() {
		return false
	}
	return !m.time.After(c.opts.Written)
}
