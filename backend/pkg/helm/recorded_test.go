package helm

import (
	"reflect"
	"testing"
)

func TestRecordedObjectsAccountsForEveryDocument(t *testing.T) {
	objects, unreadable := RecordedObjects(`---
# Source: shop/templates/empty.yaml
---
# Source: shop/templates/broken.yaml
kind: [
---
# Source: shop/templates/unnamed.yaml
apiVersion: v1
kind: ConfigMap
metadata: {}
---
# Source: shop/templates/list.yaml
apiVersion: v1
kind: List
items:
- {apiVersion: v1, kind: ConfigMap, metadata: {name: a}}
- {apiVersion: v1, kind: Secret, metadata: {name: b, namespace: other}}
---
# Source: shop/templates/plain.yaml
apiVersion: v1
kind: Service
metadata: {name: c}
`, "shop")

	var refs []string
	for _, object := range objects {
		refs = append(refs, object.Ref())
	}
	if want := []string{"shop/ConfigMap/a", "other/Secret/b", "shop/Service/c"}; !reflect.DeepEqual(refs, want) {
		t.Errorf("objects %q, want %q", refs, want)
	}
	if want := []string{"shop/templates/broken.yaml", "shop/templates/unnamed.yaml"}; !reflect.DeepEqual(unreadable, want) {
		t.Errorf("unreadable %q, want %q", unreadable, want)
	}
}
