package bastion

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/kubemg/kubemg/backend/internal/fakecluster"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

// The second round: ways round the fixes of the first.

// An event says things in more places than its message: the newer API's note, an
// annotation, what it is related to. None of it may come, however it is asked for.
func TestAnEventsWordsNeverArrive(t *testing.T) {
	const words = "EVENT-MESSAGE"
	h := newAppHarness(t, db.ApplicationLevelViewer)
	fill := func(event object) object {
		event["message"], event["note"], event["reason"] = words, words, "Failed"
		event["related"] = object{"kind": "Secret", "name": words}
		event["series"] = object{"count": 3, "state": words}
		event["metadata"].(map[string]any)["annotations"] = object{"x": words}
		event["metadata"].(map[string]any)["managedFields"] = []any{object{"manager": words}}
		return event
	}
	pod := fakecluster.Pod("shop-web-1-a", nil)
	older := fill(about(fakecluster.Make("v1", "Event", "shop-old.1", nil), pod))
	newer := fill(fakecluster.Make("events.k8s.io/v1", "Event", "shop-new.1", nil))
	newer["regarding"] = fakecluster.Owner(pod)
	newer["regarding"].(object)["namespace"] = "data"
	h.cluster.Add(older, newer)

	for path, name := range map[string]string{
		"/api/v1/namespaces/data/events":                "shop-old.1",
		"/apis/events.k8s.io/v1/namespaces/data/events": "shop-new.1",
	} {
		for _, ask := range []string{"", "/" + name, "?includeObject=Object", "?includeObject=None", "?includeObject=Metadata",
			"/" + name + "?includeObject=Object", "?limit=1", "?fieldSelector=metadata.name%3D" + name,
			"?pretty=true", "?watch=true", "?includeObject=Object&limit=500"} {
			for _, accept := range []string{"application/json", kubectlAccept, "*/*", "",
				"application/json;as=Table;v=v1beta1;g=meta.k8s.io", "application/json;as=Table;v=v1;g=meta.k8s.io",
				"application/json;as=PartialObjectMetadataList;v=v1;g=meta.k8s.io",
				"application/json;as=PartialObjectMetadata;v=v1;g=meta.k8s.io",
				"application/yaml", "application/yaml, application/json", "application/vnd.kubernetes.protobuf",
				"application/vnd.kubernetes.protobuf,application/json", "application/cbor, application/json"} {
				status, body := h.ask(t, http.MethodGet, path+ask, accept)
				clean(t, body)
				if strings.Contains(body, words) || strings.Contains(body, `"note"`) || strings.Contains(body, `"related"`) ||
					strings.Contains(body, `"Message"`) {
					t.Errorf("%s%s as %q shows an event's words: %d %s", path, ask, accept, status, body)
				}
				if accept == "application/json" && !strings.Contains(ask, "watch") && (status != http.StatusOK || !strings.Contains(body, name)) {
					t.Errorf("%s%s: her own event: %d %s", path, ask, status, body)
				}
			}
		}
	}
}

// Somebody whose access has all ended is told so in a form kubectl can print,
// and in the console's own field, whatever they ask and whether it exists.
func TestNoAccessIsSaidTheSameWayForEverything(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelViewer)
	h.apps.set(h.dana.ID)
	h.cluster.Forget()
	want := ""
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodPatch} {
		for _, path := range []string{podsPath, podsPath + "/shop-web-1-a", podsPath + "/pay-web-1-a", podsPath + "/made-up",
			podsPath + "/shop-web-1-a/log?follow=true", podsPath + "/shop-web-1-a/exec?command=id", "/api/v1/nodes",
			"/api", "/apis", "/version", "/openapi/v2", "/api/v1/namespaces/nowhere/secrets"} {
			for _, accept := range []string{"application/json", kubectlAccept, "application/vnd.kubernetes.protobuf"} {
				status, body := h.ask(t, method, path, accept)
				if isDiscovery(path) {
					// Decided after round 2: kubectl prints these words only as text.
					if status != http.StatusForbidden || body != "no access to this cluster" {
						t.Errorf("%s %s: %d %s", method, path, status, body)
					}
					continue
				}
				var said struct {
					Kind, APIVersion, Status, Message, Reason, Error string
					Code                                             int
				}
				if err := json.Unmarshal([]byte(body), &said); err != nil {
					t.Fatalf("%s %s: %d %s", method, path, status, body)
				}
				if status != http.StatusForbidden || said.Kind != "Status" || said.APIVersion != "v1" || said.Status != "Failure" ||
					said.Reason != "Forbidden" || said.Code != http.StatusForbidden || said.Message != "no access to this cluster" ||
					said.Error != said.Message {
					t.Errorf("%s %s: %d %s", method, path, status, body)
				}
				if want == "" {
					want = body
				} else if body != want {
					t.Errorf("%s %s answers differently: %s", method, path, body)
				}
			}
		}
	}
	if calls := h.cluster.Calls(); len(calls) != 0 {
		t.Errorf("the cluster was asked %v", calls)
	}
}

// kubectl asks for the whole object in each row when it is told to sort, and
// prints "No resources found" when the field it sorts by is not there.
func TestATableCarriesWhatKubectlSortsBy(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelViewer)
	pod := fakecluster.Pod("shop-web-1-a", nil)
	event := about(fakecluster.Make("v1", "Event", "shop-web-1-a.1", nil), pod)
	event["lastTimestamp"] = "2026-01-02T03:04:05Z"
	h.cluster.Add(event)
	for path, field := range map[string]string{podsPath: "status", "/api/v1/namespaces/data/events": "lastTimestamp"} {
		status, body := h.ask(t, http.MethodGet, path+"?includeObject=Object", kubectlAccept)
		clean(t, body)
		var table struct {
			Rows []struct{ Object map[string]any }
		}
		if err := json.Unmarshal([]byte(body), &table); err != nil || status != http.StatusOK || len(table.Rows) == 0 {
			t.Fatalf("%s: %d %s", path, status, body)
		}
		for _, row := range table.Rows {
			if _, there := row.Object[field]; !there {
				t.Errorf("%s: a row's object has no %s to sort by: %v", path, field, row.Object)
			}
		}
	}
}
