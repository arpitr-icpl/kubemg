package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestPodOperationsNameTheDynamicSubresource(t *testing.T) {
	var list coreResourceList
	if err := json.Unmarshal([]byte(`{"resources":[
		{"name":"pods/resize","verbs":["get","patch","update"]},
		{"name":"pods/dynamic","verbs":["get","patch","update"]}]}`), &list); err != nil {
		t.Fatal(err)
	}
	if got := list.operations(); got != (podOperations{Resize: true, Containers: true}) {
		t.Fatalf("operations = %+v", got)
	}
}

func TestAddedContainerManifest(t *testing.T) {
	req := addContainerRequest{Image: " busybox:1.36 ", Command: []string{"sleep", "3600"}}
	req.Container, req.MemoryLimit = " tools ", "64Mi"
	got, reason := req.manifest()
	if reason != "" {
		t.Fatal(reason)
	}
	want := map[string]any{
		"name": "tools", "image": "busybox:1.36", "command": []any{"sleep", "3600"},
		"securityContext": map[string]any{"allowPrivilegeEscalation": false},
		"resources":       map[string]any{"limits": map[string]any{"memory": "64Mi"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("manifest = %v, want %v", got, want)
	}

	refused := map[string]func(*addContainerRequest){
		"no name":          func(r *addContainerRequest) { r.Container = "" },
		"an uppercase one": func(r *addContainerRequest) { r.Container = "Tools" },
		"too long a name":  func(r *addContainerRequest) { r.Container = strings.Repeat("a", 64) },
		"no image":         func(r *addContainerRequest) { r.Image = " " },
		"two images":       func(r *addContainerRequest) { r.Image = "busybox alpine" },
		"a bad quantity":   func(r *addContainerRequest) { r.CPULimit = "lots" },
		"a pasted script":  func(r *addContainerRequest) { r.Command = make([]string, maxContainerCommand+1) },
	}
	for name, spoil := range refused {
		bad := addContainerRequest{Image: "busybox:1.36"}
		bad.Container = "tools"
		spoil(&bad)
		if got, reason := bad.manifest(); reason == "" {
			t.Errorf("%s: accepted as %v", name, got)
		}
	}
}

// A container taken off a running pod leaves its status behind until the node
// has cleaned up, and the pod's row must not count it.
func TestPodViewLeavesOutTheStatusOfARemovedContainer(t *testing.T) {
	var pod podObject
	if err := json.Unmarshal([]byte(`{"spec":{"containers":[{"name":"app"}]},"status":{"containerStatuses":[
		{"name":"app","ready":true,"restartCount":1,"state":{"running":{}}},
		{"name":"tools","ready":true,"restartCount":4,"state":{"running":{}}}]}}`), &pod); err != nil {
		t.Fatal(err)
	}
	if got := pod.view(); got.Ready != 1 || got.Total != 1 || got.Restarts != 1 || len(got.Containers) != 1 {
		t.Fatalf("ready %d/%d, %d restarts, %d containers", got.Ready, got.Total, got.Restarts, len(got.Containers))
	}
}

func TestPodContainerRouteGuards(t *testing.T) {
	env := newTestEnv(t)
	admin := env.store.addUser("admin", "secret123", "admin")
	scoped := env.store.addUser("scoped", "secret123", "user")
	agent := env.store.addAgentCluster("edge", "dev", "agent-token")
	direct := env.store.addCluster("legacy", "dev")
	env.store.grant(scoped.ID, agent.ID, "cluster-admin", []string{"team-a"})
	adminToken, scopedToken := env.tokenFor(t, admin), env.tokenFor(t, scoped)
	at := func(id uint, rest string) string { return "/api/v1/clusters/" + itoa(id) + "/resources/pods/" + rest }
	body := map[string]any{"pod": "api-1", "namespace": "team-b", "container": "tools", "image": "busybox:1.36"}

	cases := map[string]struct {
		method, path, token string
		body                any
		want                int
	}{
		"add without a session":      {http.MethodPost, at(agent.ID, "containers"), "", body, http.StatusUnauthorized},
		"add on a direct cluster":    {http.MethodPost, at(direct.ID, "containers"), adminToken, body, http.StatusConflict},
		"add outside the grant":      {http.MethodPost, at(agent.ID, "containers"), scopedToken, body, http.StatusForbidden},
		"add with no image":          {http.MethodPost, at(agent.ID, "containers"), adminToken, map[string]any{"pod": "api-1", "namespace": "team-b", "container": "tools"}, http.StatusBadRequest},
		"remove without a session":   {http.MethodDelete, at(agent.ID, "api-1/containers/tools?namespace=team-a"), "", nil, http.StatusUnauthorized},
		"remove on a direct cluster": {http.MethodDelete, at(direct.ID, "api-1/containers/tools?namespace=team-a"), adminToken, nil, http.StatusConflict},
		"remove outside the grant":   {http.MethodDelete, at(agent.ID, "api-1/containers/tools?namespace=team-b"), scopedToken, nil, http.StatusForbidden},
		"remove without a namespace": {http.MethodDelete, at(agent.ID, "api-1/containers/tools"), adminToken, nil, http.StatusBadRequest},
	}
	for name, test := range cases {
		if rec := env.do(t, test.method, test.path, test.token, test.body); rec.Code != test.want {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body.String(), test.want)
		}
	}
}
