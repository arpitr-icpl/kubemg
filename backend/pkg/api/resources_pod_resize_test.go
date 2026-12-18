package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// Whether a pod can be resized in place is discovery's answer, so a cluster
// that does not serve the subresource is never offered a button that fails.
func TestPodOperationsAreReadFromDiscovery(t *testing.T) {
	cases := map[string]struct {
		body string
		want podOperations
	}{
		"served": {`{"resources":[{"name":"pods","verbs":["get","update"]},{"name":"pods/resize","verbs":["get","patch","update"]}]}`,
			podOperations{Resize: true}},
		"an older cluster": {`{"resources":[{"name":"pods","verbs":["get","update"]},{"name":"pods/exec","verbs":["create","get"]}]}`,
			podOperations{}},
		"not writable":          {`{"resources":[{"name":"pods/resize","verbs":["get"]}]}`, podOperations{}},
		"another kind's":        {`{"resources":[{"name":"widgets/resize","verbs":["update"]}]}`, podOperations{}},
		"nothing in the answer": {`{}`, podOperations{}},
	}
	for name, test := range cases {
		var list coreResourceList
		if err := json.Unmarshal([]byte(test.body), &list); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := list.operations(); got != test.want {
			t.Errorf("%s: %+v, want %+v", name, got, test.want)
		}
	}
}

func TestResizeQuantitiesAreCheckedBeforeAnythingIsRead(t *testing.T) {
	refused := map[string]podResizeRequest{
		"nothing asked for": {},
		"only spaces":       {CPURequest: "  "},
		"not a quantity":    {CPULimit: "half"},
		"a wrong unit":      {MemoryLimit: "256MB"},
		"zero":              {MemoryRequest: "0"},
		"negative":          {CPURequest: "-250m"},
	}
	for name, req := range refused {
		if got, reason := req.quantities(); reason == "" {
			t.Errorf("%s: accepted as %+v", name, got)
		}
	}

	got, reason := podResizeRequest{CPURequest: " 250m ", MemoryLimit: "1Gi"}.quantities()
	if reason != "" || len(got) != 2 {
		t.Fatalf("quantities = %+v, %q", got, reason)
	}
	if got[0].field != "requests" || got[0].name != "cpu" || got[0].raw != "250m" {
		t.Fatalf("first = %+v", got[0])
	}
	if got[1].field != "limits" || got[1].name != "memory" || got[1].raw != "1Gi" {
		t.Fatalf("second = %+v", got[1])
	}
}

func TestSetContainerResourcesWritesOnlyWhatWasAskedFor(t *testing.T) {
	container := map[string]any{
		"name": "app",
		"resources": map[string]any{
			"requests": map[string]any{"cpu": "100m", "memory": "128Mi", "nvidia.com/gpu": "1"},
			"limits":   map[string]any{"memory": "256Mi"},
		},
	}
	before := containerResources(container)
	wanted, _ := podResizeRequest{CPURequest: "200m", CPULimit: "1"}.quantities()
	if !setContainerResources(container, wanted) {
		t.Fatal("a different CPU was reported as no change")
	}
	want := map[string]any{
		"requests": map[string]any{"cpu": "200m", "memory": "128Mi", "nvidia.com/gpu": "1"},
		"limits":   map[string]any{"cpu": "1", "memory": "256Mi"},
	}
	if !reflect.DeepEqual(container["resources"], want) {
		t.Fatalf("resources = %v, want %v", container["resources"], want)
	}
	// What the audit diff is built from must be the state before the write.
	if got := before["requests"].(map[string]any)["cpu"]; got != "100m" {
		t.Fatalf("the copy moved with the container: cpu = %v", got)
	}
}

func TestSetContainerResourcesComparesQuantitiesNotTheirSpelling(t *testing.T) {
	container := map[string]any{"resources": map[string]any{
		"requests": map[string]any{"cpu": "1", "memory": "1Gi"},
	}}
	wanted, _ := podResizeRequest{CPURequest: "1000m", MemoryRequest: "1024Mi"}.quantities()
	if setContainerResources(container, wanted) {
		t.Fatal("the same amounts written another way were reported as a change")
	}

	// A container that declares nothing takes its first request.
	bare := map[string]any{"name": "app"}
	wanted, _ = podResizeRequest{CPURequest: "100m"}.quantities()
	if !setContainerResources(bare, wanted) {
		t.Fatal("a first request was reported as no change")
	}
}

func TestPodViewReportsAResizeThatHasNotHappened(t *testing.T) {
	cases := map[string]struct {
		conditions string
		want       *podResizeView
	}{
		"none":     {`[{"type":"Ready","status":"True"}]`, nil},
		"deferred": {`[{"type":"PodResizePending","status":"True","reason":"Deferred","message":"not enough cpu"}]`, &podResizeView{resizeDeferred, "not enough cpu"}},
		"infeasible": {`[{"type":"PodResizePending","status":"True","reason":"Infeasible","message":"capacity: 4000"}]`,
			&podResizeView{resizeInfeasible, "capacity: 4000"}},
		"in progress": {`[{"type":"PodResizeInProgress","status":"True"}]`, &podResizeView{State: resizeInProgress}},
		"failed":      {`[{"type":"PodResizeInProgress","status":"True","reason":"Error","message":"cgroup"}]`, &podResizeView{resizeFailed, "cgroup"}},
		"finished":    {`[{"type":"PodResizeInProgress","status":"False"}]`, nil},
		"both, and the stuck one is reported": {
			`[{"type":"PodResizeInProgress","status":"True"},{"type":"PodResizePending","status":"True","reason":"Deferred"}]`,
			&podResizeView{State: resizeDeferred}},
	}
	for name, test := range cases {
		var pod podObject
		if err := json.Unmarshal([]byte(`{"status":{"conditions":`+test.conditions+`}}`), &pod); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := pod.view().Resize; !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %+v, want %+v", name, got, test.want)
		}
	}
}

func TestPodViewNamesTheResourcesWhoseChangeRestarts(t *testing.T) {
	var pod podObject
	if err := json.Unmarshal([]byte(`{"spec":{"containers":[
		{"name":"app","resizePolicy":[{"resourceName":"cpu","restartPolicy":"NotRequired"},{"resourceName":"memory","restartPolicy":"RestartContainer"}]},
		{"name":"sidecar"}]}}`), &pod); err != nil {
		t.Fatal(err)
	}
	containers := pod.view().Containers
	if got := containers[0].ResizeRestarts; !reflect.DeepEqual(got, []string{"memory"}) {
		t.Fatalf("app restarts on %v, want memory alone", got)
	}
	if containers[1].ResizeRestarts != nil {
		t.Fatalf("sidecar restarts on %v, want nothing", containers[1].ResizeRestarts)
	}
}

func TestPodResizeRouteGuards(t *testing.T) {
	env := newTestEnv(t)
	admin := env.store.addUser("admin", "secret123", "admin")
	scoped := env.store.addUser("scoped", "secret123", "user")
	agent := env.store.addAgentCluster("edge", "dev", "agent-token")
	direct := env.store.addCluster("legacy", "dev")
	env.store.grant(scoped.ID, agent.ID, "edit", []string{"team-a"})
	adminToken, scopedToken := env.tokenFor(t, admin), env.tokenFor(t, scoped)

	body := func(namespace, container, cpu string) map[string]any {
		return map[string]any{"pod": "api-1", "namespace": namespace, "container": container, "cpu_request": cpu}
	}
	cases := map[string]struct {
		cluster uint
		token   string
		body    map[string]any
		want    int
		says    string
	}{
		"no session":           {agent.ID, "", body("team-a", "app", "1"), http.StatusUnauthorized, ""},
		"direct mode":          {direct.ID, adminToken, body("team-a", "app", "1"), http.StatusConflict, "agent-based"},
		"no container":         {agent.ID, adminToken, body("team-a", " ", "1"), http.StatusBadRequest, "container"},
		"no value":             {agent.ID, adminToken, body("team-a", "app", ""), http.StatusBadRequest, "CPU or memory"},
		"a bad value":          {agent.ID, adminToken, body("team-a", "app", "lots"), http.StatusBadRequest, "CPU request"},
		"outside the grant":    {agent.ID, scopedToken, body("team-b", "app", "1"), http.StatusForbidden, "outside your granted scope"},
		"not a namespace name": {agent.ID, adminToken, body("a/b", "app", "1"), http.StatusBadRequest, "namespace"},
	}
	for name, test := range cases {
		rec := env.do(t, http.MethodPost, "/api/v1/clusters/"+itoa(test.cluster)+"/resources/pods/resize", test.token, test.body)
		if rec.Code != test.want || !strings.Contains(rec.Body.String(), test.says) {
			t.Errorf("%s: %d %s, want %d naming %q", name, rec.Code, rec.Body.String(), test.want, test.says)
		}
	}
}
