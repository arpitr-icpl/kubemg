package bastion

import (
	"slices"
	"strings"
	"testing"
)

// serverReading is the API server's own reading of a path, written from its
// request-info resolver: k8s.io/apiserver/pkg/endpoints/request/requestinfo.go.
// ok is false for a path it does not read as a call on a resource.
func serverReading(path string) (namespace, resource, name, subresource string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case parts[0] == "api" && len(parts) >= 3:
		parts = parts[2:]
	case parts[0] == "apis" && len(parts) >= 4:
		parts = parts[3:]
	default:
		return "", "", "", "", false
	}
	verb := ""
	if parts[0] == "watch" || parts[0] == "proxy" {
		if len(parts) < 2 {
			return "", "", "", "", false
		}
		verb, parts = parts[0], parts[1:]
	}
	if parts[0] == "namespaces" && len(parts) > 1 {
		namespace = parts[1]
		if len(parts) > 2 && parts[2] != "status" && parts[2] != "finalize" {
			parts = parts[2:]
		}
	}
	resource = parts[0]
	if len(parts) > 1 {
		name = parts[1]
	}
	if len(parts) > 2 && verb != "proxy" {
		subresource = parts[2]
	}
	return namespace, resource, name, subresource, true
}

// Every path of up to six segments made of the words that change how the rest is
// read. Where kubemg finds a namespace, a Secret or an object, the API server has
// to find the same one: a difference is a role used, or a refusal missed, in the
// wrong place.
func TestParsePathReadsAPathAsTheAPIServerDoes(t *testing.T) {
	words := []string{"watch", "proxy", "redirect", "namespaces", "secrets", "pods", "status", "a"}
	checked := 0
	var walk func(root string, segments []string)
	walk = func(root string, segments []string) {
		if len(segments) > 0 {
			for _, tail := range []string{"", "/"} {
				checked++
				compare(t, root+"/"+strings.Join(segments, "/")+tail)
			}
		}
		if len(segments) == 6 || t.Failed() {
			return
		}
		for _, word := range words {
			walk(root, append(slices.Clone(segments), word))
		}
	}
	for _, root := range []string{"/api/v1", "/api/watch", "/apis/apps/v1", "/apis/watch/proxy"} {
		walk(root, nil)
	}
	t.Logf("%d paths", checked)
}

func compare(t *testing.T, path string) {
	t.Helper()
	if ambiguousPath(path) != "" {
		return
	}
	namespace, resource, name, subresource, ok := serverReading(path)
	got := ParsePath(path)
	if got.Legacy == "redirect" {
		// Current API servers no longer take this word off, and serve nothing
		// under it. Older ones read the rest as kubemg does.
		return
	}
	if !ok {
		// "/api/v1/watch" alone. Not discovery, and in no namespace.
		if got.Namespace != "" || isDiscovery(path) {
			t.Errorf("%s: the API server refuses it, kubemg reads %+v", path, got)
		}
		return
	}
	if isDiscovery(path) {
		t.Errorf("%s: let through as discovery, and it is %s in %q", path, resource, namespace)
	}
	if resource == "namespaces" {
		// The namespace object. The API server also calls it a call in that
		// namespace; kubemg holds it to the cluster-wide role, which is less. Its
		// status and finalize are the namespace's own.
		if got.Namespace != "" && got.Namespace != namespace {
			t.Errorf("%s: kubemg reads namespace %q, the API server %q", path, got.Namespace, namespace)
		}
		return
	}
	if got.Namespace != namespace || got.Resource != resource || got.Name != name {
		t.Errorf("%s: kubemg reads %q %s/%s, the API server %q %s/%s",
			path, got.Namespace, got.Resource, got.Name, namespace, resource, name)
	}
	if got.Legacy == "" && got.Subresource != subresource {
		t.Errorf("%s: kubemg reads subresource %q, the API server %q", path, got.Subresource, subresource)
	}
}
