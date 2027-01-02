package helmdrift

import (
	"fmt"
	"strings"

	"github.com/kubemg/kubemg/backend/pkg/aitools"
)

/*
 * What of a value may be shown.
 *
 * A recorded manifest often holds a generated password, and KubeMG never
 * returns one. A difference still has to be worth reading, so the places a
 * credential is put are withheld by rule and the rest is shown. Withheld is the
 * safe side of every doubt: the path and the fact of the difference remain.
 */

// segment is one step of a path: a field, or an entry of a list.
type segment struct {
	key     string
	element bool
}

type path []segment

func (p path) child(key string) path { return append(p[:len(p):len(p)], segment{key: key}) }
func (p path) element(key string) path {
	return append(p[:len(p):len(p)], segment{key: key, element: true})
}

func (p path) last() segment {
	if len(p) == 0 {
		return segment{}
	}
	return p[len(p)-1]
}

func (p path) has(keys ...string) bool {
	for _, s := range p {
		for _, key := range keys {
			if !s.element && s.key == key {
				return true
			}
		}
	}
	return false
}

func (p path) holdsQuantity() bool { return p.has("resources", "limits", "requests") }

// String writes a path the way people read one: containers[web].image, and a
// key with a dot in it in quotes.
func (p path) String() string {
	var b strings.Builder
	for i, s := range p {
		switch {
		case s.element:
			b.WriteString("[" + s.key + "]")
		case strings.ContainsAny(s.key, "./"):
			fmt.Fprintf(&b, "[%q]", s.key)
		default:
			if i > 0 {
				b.WriteByte('.')
			}
			b.WriteString(s.key)
		}
	}
	return b.String()
}

// hides decides whether the value at a path is withheld.
func (c *comparison) hides(at path, value any) bool {
	if value == nil {
		return false
	}
	switch value.(type) {
	case map[string]any, []any:
		return false // brief says how much there is, never what
	}
	if c.gvk.Group == "" && (c.gvk.Kind == "Secret" || c.gvk.Kind == "ConfigMap") && !at.has("labels") {
		return true
	}
	if at.has("annotations", "command", "args", "httpHeaders", "volumeAttributes", "options") {
		return true
	}
	if at.has("env") && at.last().key == "value" {
		return true
	}
	text, isText := value.(string)
	if !isText {
		return false
	}
	// A custom resource's text can be anything, a credential included, and
	// nothing here knows its schema.
	if c.typed == nil && !at.has("labels") {
		return true
	}
	line := at.last().key + "=" + text
	return aitools.Scrub(text) != text || aitools.Scrub(line) != line
}

// maxShown bounds one shown value.
const maxShown = 200

// brief is a value in a few words. A group of fields is counted, not listed.
func brief(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case map[string]any:
		return count(len(v), "field", "fields")
	case []any:
		return count(len(v), "entry", "entries")
	case string:
		if v == "" {
			return `""`
		}
		if len(v) > maxShown {
			return strings.ToValidUTF8(v[:maxShown], "") + "…"
		}
		return v
	}
	return fmt.Sprint(value)
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
