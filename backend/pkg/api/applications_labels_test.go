package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/kubemg/kubemg/backend/internal/fakecluster"
)

func labelledPod(name string, labels object) object {
	pod := fakecluster.Pod(name, nil)
	pod["metadata"].(object)["labels"] = labels
	return pod
}

func (e *appEnv) putLabel(t *testing.T, app uint, value string) (int, string) {
	t.Helper()
	rec := e.do(t, http.MethodPut, "/api/v1/applications/"+itoa(app)+"/targets", e.adminToken,
		map[string]any{"targets": []any{map[string]any{"cluster_id": e.edge.ID, "namespace": "data", "kind": "label", "value": value}}})
	return rec.Code, rec.Body.String()
}

func (e *appEnv) podsOf(t *testing.T, app uint) []string {
	t.Helper()
	rec := e.do(t, http.MethodGet, e.mine(app, "/pods"), e.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("pods: %d %s", rec.Code, rec.Body)
	}
	names := []string{}
	for _, one := range decode[struct{ Items []struct{ Name string } }](t, rec).Items {
		names = append(names, one.Name)
	}
	slices.Sort(names)
	return names
}

func TestALabelTargetFromTheFormToThePods(t *testing.T) {
	env := newAppEnv(t)
	env.kube.Add(labelledPod("both", object{"app": "cart", "team": "pay"}), labelledPod("cart", object{"app": "cart"}))
	create := func(name string) uint {
		rec := env.do(t, http.MethodPost, "/api/v1/applications", env.adminToken, map[string]any{"name": name})
		return decode[applicationResponse](t, rec).ID
	}
	cart, pay := create("cart"), create("pay")
	for _, bad := range []string{"app", "app=", "=cart", "app=*", "app in (cart)", "app=cart,team=pay", "app!=cart", "a b=c"} {
		if status, body := env.putLabel(t, cart, bad); status != http.StatusBadRequest || !strings.Contains(body, "key=value") {
			t.Errorf("%q: %d %s", bad, status, body)
		}
	}
	if status, body := env.putLabel(t, cart, "app=cart"); status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	if status, body := env.putLabel(t, pay, "app=cart"); status != http.StatusConflict || !strings.Contains(body, "already belongs to cart") {
		t.Errorf("the same label twice: %d %s", status, body)
	}
	env.give(t, cart, map[string]any{"cluster_id": env.edge.ID, "user_id": env.dana.ID, "level": "logs"})
	if got := env.podsOf(t, cart); !slices.Equal(got, []string{"both", "cart"}) {
		t.Fatalf("cart has %v", got)
	}

	// Another application matches one of them too: neither has it now.
	if status, body := env.putLabel(t, pay, "team=pay"); status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	if got := env.podsOf(t, cart); !slices.Equal(got, []string{"cart"}) {
		t.Fatalf("cart still has %v", got)
	}
}

func TestCandidatesSayWhatALabelMatches(t *testing.T) {
	env := newAppEnv(t)
	env.kube.Add(labelledPod("both", object{"app": "cart", "team": "pay"}), labelledPod("cart", object{"app": "cart"}))
	rec := env.do(t, http.MethodPost, "/api/v1/applications", env.adminToken, map[string]any{"name": "pay"})
	pay := decode[applicationResponse](t, rec).ID
	if status, body := env.putLabel(t, pay, "team=pay"); status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	ask := func(query string) (int, map[string]string, []string) {
		rec := env.do(t, http.MethodGet, "/api/v1/clusters/"+itoa(env.edge.ID)+"/application-candidates?namespace=data"+query, env.adminToken, nil)
		answer := decode[struct {
			Objects []objectCandidate
			Matches []labelMatch
		}](t, rec)
		matches, objects := map[string]string{}, []string{}
		for _, one := range answer.Matches {
			matches[one.Name] = ""
			if one.Application != nil {
				matches[one.Name] = one.Application.Name
			}
		}
		for _, one := range answer.Objects {
			objects = append(objects, one.Name)
		}
		return rec.Code, matches, objects
	}
	_, matches, objects := ask("&label=app%3Dcart")
	if len(matches) != 2 || matches["both"] != "pay" || matches["cart"] != "" {
		t.Errorf("matches: %v", matches)
	}
	// What pay has by label is not offered as nobody's.
	if slices.Contains(objects, "both") || !slices.Contains(objects, "cart") {
		t.Errorf("objects: %v", objects)
	}
	// The application being edited is not its own rival.
	if _, matches, _ = ask("&label=team%3Dpay&application=" + itoa(pay)); len(matches) != 1 || matches["both"] != "" {
		t.Errorf("its own: %v", matches)
	}
	if status, _, _ := ask("&label=app%3D*"); status != http.StatusBadRequest {
		t.Errorf("a wildcard: %d", status)
	}
}
