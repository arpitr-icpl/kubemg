package helmdrift

import (
	"math/big"
	"reflect"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	kjson "k8s.io/apimachinery/pkg/util/json"
)

// field is what the Kubernetes Go types say about one field: its type, and the
// key its entries are merged by when it is a keyed list. The zero value is a
// field nothing is known about, which is every field of a custom resource.
type field struct {
	typ      reflect.Type
	mergeKey string
}

func deref(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func elementOf(t reflect.Type) reflect.Type {
	t = deref(t)
	if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Map) {
		return t.Elem()
	}
	return nil
}

// fieldOf finds a JSON field of a type, through embedded structs.
func fieldOf(t reflect.Type, name string) field {
	t = deref(t)
	if t == nil {
		return field{}
	}
	switch t.Kind() {
	case reflect.Map:
		return field{typ: t.Elem()}
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			member := t.Field(i)
			tag, _, _ := strings.Cut(member.Tag.Get("json"), ",")
			if member.Anonymous && tag == "" {
				if found := fieldOf(member.Type, name); found.typ != nil {
					return found
				}
				continue
			}
			if tag != name {
				continue
			}
			f := field{typ: member.Type}
			if strings.Contains(member.Tag.Get("patchStrategy"), "merge") {
				f.mergeKey = member.Tag.Get("patchMergeKey")
			}
			return f
		}
	}
	return field{}
}

/*
 * canonical writes an object the way the API server would store it.
 *
 * A chart says `cpu: 1000m`, `hostNetwork: false` and `rules: []`; the cluster
 * answers `cpu: "1"` and leaves the other two out. Passing the object through
 * its Go type gives the cluster's spelling. Two things that pass must not do:
 * add the fields the type always writes, and drop a field the type does not
 * know - a cluster newer than this build has those, and a dropped field is a
 * difference nobody is told about. So the result keeps exactly the original's
 * fields, less the empty ones the type leaves out.
 *
 * Those empty ones still matter on the chart's side, because an upgrade writes
 * them: keepUnstored leaves each in place, marked.
 *
 * An object its type cannot hold is compared as it was written.
 */
func canonical(object map[string]any, t reflect.Type, keepUnstored bool) map[string]any {
	document, err := kjson.Marshal(object)
	if err != nil {
		return object
	}
	typed := reflect.New(t).Interface()
	if err := kjson.Unmarshal(document, typed); err != nil {
		return object
	}
	if document, err = kjson.Marshal(typed); err != nil {
		return object
	}
	stored, err := decode(document)
	if err != nil {
		return object
	}
	return reconcile(object, stored, keepUnstored).(map[string]any)
}

// unstored is an empty value a chart spells out and the cluster does not keep.
type unstored struct{ value any }

func reconcile(original, stored any, keepUnstored bool) any {
	switch from := original.(type) {
	case map[string]any:
		to, ok := stored.(map[string]any)
		if !ok {
			return original
		}
		out := make(map[string]any, len(from))
		for key, value := range from {
			if kept, there := to[key]; there {
				out[key] = reconcile(value, kept, keepUnstored)
				continue
			}
			_, isMap := value.(map[string]any)
			switch {
			case !isZero(value):
				out[key] = value
			case keepUnstored && value != nil && !isMap:
				out[key] = unstored{value}
			}
		}
		return out
	case []any:
		to, ok := stored.([]any)
		if !ok || len(to) != len(from) {
			return original
		}
		out := make([]any, len(from))
		for i := range from {
			out[i] = reconcile(from[i], to[i], keepUnstored)
		}
		return out
	}
	return stored
}

// isEmpty is a value that says nothing: the cluster may return it, leave it
// out, or return null for it.
func isEmpty(value any) bool {
	switch v := value.(type) {
	case nil, unstored:
		return true
	case map[string]any:
		for _, nested := range v {
			if !isEmpty(nested) {
				return false
			}
		}
		return true
	case []any:
		return len(v) == 0
	}
	return false
}

// isZero is isEmpty plus the plain values a Go type leaves out when unset.
func isZero(value any) bool {
	switch v := value.(type) {
	case string:
		return v == ""
	case bool:
		return !v
	case int64:
		return v == 0
	case float64:
		return v == 0
	}
	return isEmpty(value)
}

func sameScalar(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	x, y := number(a), number(b)
	return x != nil && y != nil && x.Cmp(y) == 0
}

func number(value any) *big.Float {
	switch v := value.(type) {
	case int64:
		return new(big.Float).SetInt64(v)
	case float64:
		return big.NewFloat(v)
	}
	return nil
}

// sameQuantity compares two amounts a custom resource may spell differently.
func sameQuantity(a, b any) bool {
	x, okX := quantity(a)
	y, okY := quantity(b)
	return okX && okY && x.Cmp(y) == 0
}

func quantity(value any) (resource.Quantity, bool) {
	text, ok := value.(string)
	if !ok {
		n := number(value)
		if n == nil {
			return resource.Quantity{}, false
		}
		text = n.Text('f', -1)
	}
	q, err := resource.ParseQuantity(text)
	return q, err == nil
}
