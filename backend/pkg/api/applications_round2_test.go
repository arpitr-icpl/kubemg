package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kubemg/kubemg/backend/internal/fakecluster"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

type object = fakecluster.Object

func (e *appEnv) putObjects(t *testing.T, app uint, values ...string) (int, string) {
	t.Helper()
	list := []any{}
	for _, value := range values {
		list = append(list, map[string]any{"cluster_id": e.edge.ID, "namespace": "data", "kind": "object", "value": value})
	}
	rec := e.do(t, http.MethodPut, "/api/v1/applications/"+itoa(app)+"/targets", e.adminToken, map[string]any{"targets": list})
	return rec.Code, rec.Body.String()
}

// However far below its release an object is, and however its name is written, it
// is not taken as a target of its own.
func TestAReleasesObjectIsRefusedHoweverDeepItIs(t *testing.T) {
	env := newAppEnv(t)
	// Eight steps from the pod up are followed, and no more.
	add := func(below object, step int) object {
		kind := []string{"Kafka", "StrimziPodSet"}[step%2]
		next := fakecluster.Make("step"+itoa(uint(step))+".example.com/v1", kind, "deep-"+itoa(uint(step)), below)
		env.kube.Add(next)
		return next
	}
	top := fakecluster.Release(fakecluster.Make("step0.example.com/v1", "Kafka", "deep-0", nil), "shop")
	env.kube.Add(top)
	for step := 1; step < 8; step++ {
		top = add(top, step)
	}
	env.kube.Add(fakecluster.Pod("deep-pod", top), fakecluster.Pod("too-deep", add(top, 8)))

	empty := env.do(t, http.MethodPost, "/api/v1/applications", env.adminToken, map[string]any{"name": "other"})
	other := decode[applicationResponse](t, empty).ID
	for value, want := range map[string]int{
		"Pod/deep-pod": http.StatusConflict, "StrimziPodSet.step7.example.com/deep-7": http.StatusConflict,
		"Pod/too-deep": http.StatusBadGateway, " Pod/shop-web-1-a ": http.StatusConflict,
		"pod/shop-web-1-a": http.StatusBadRequest, "Pod.v1/shop-web-1-a": http.StatusBadRequest,
		"Pod/../services/shop-web": http.StatusBadRequest, "Pod/shop-web-1-a/log": http.StatusBadRequest,
		"Pod/shop-web-1-a%2Flog": http.StatusBadRequest, "Pod/shop-web-1-a?x=1": http.StatusBadRequest,
		"PodList/shop-web-1-a": http.StatusBadRequest, "Deployment.extensions/shop-web": http.StatusBadRequest,
	} {
		if status, body := env.putObjects(t, other, value); status != want {
			t.Errorf("%q: %d %s, want %d", value, status, body, want)
		} else if status == http.StatusConflict && !strings.Contains(body, "Helm release shop") {
			t.Errorf("%q does not name the release: %s", value, body)
		}
		if targets := env.store.apps[env.store.at(other)].Targets; len(targets) != 0 {
			t.Fatalf("%q was saved: %+v", value, targets)
		}
	}
}

// Whatever the list offers to tick can be added, and then reaches something. A
// chart may put an object in another namespace than the release is installed in.
func TestWhatIsOfferedCanBeAdded(t *testing.T) {
	env := newAppEnv(t)
	far := fakecluster.Release(fakecluster.Workload("apps/v1", "Deployment", "far", nil), "tools")
	far["metadata"].(object)["annotations"].(object)["meta.helm.sh/release-namespace"] = "tools"
	set := fakecluster.Workload("apps/v1", "ReplicaSet", "far-1", far)
	env.kube.Add(far, set, fakecluster.Pod("far-1-a", set))
	rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(env.edge.ID)+"/application-candidates?namespace=data", env.adminToken, nil)
	offered := decode[struct{ Objects []objectCandidate }](t, rec).Objects
	if len(offered) == 0 {
		t.Fatalf("nothing is offered: %s", rec.Body)
	}
	other := decode[applicationResponse](t, env.do(t, http.MethodPost, "/api/v1/applications", env.adminToken, map[string]any{"name": "other"})).ID
	for _, one := range offered {
		value := db.ObjectTarget(one.Kind, one.Group, one.Name)
		if status, body := env.putObjects(t, other, value); status != http.StatusOK {
			t.Errorf("%s is offered, and refused when it is added: %d %s", value, status, body)
		}
	}
}
