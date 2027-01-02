package bastion

import (
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/internal/fakecluster"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

func labelled(o object, pairs ...string) object {
	labels := object{}
	for i := 0; i < len(pairs); i += 2 {
		labels[pairs[i]] = pairs[i+1]
	}
	o["metadata"].(map[string]any)["labels"] = labels
	return o
}

func appTarget(app uint, kind, value string) db.ApplicationTarget {
	return db.ApplicationTarget{ApplicationID: app, ClusterID: 7, Namespace: "data", Kind: kind, Value: value}
}

func labelGrant(value string, rivals ...db.ApplicationTarget) db.ApplicationGrant {
	grants := []db.ApplicationGrant{{ApplicationID: 1, Name: "shop", ClusterID: 7, Level: db.ApplicationLevelLogs,
		Targets: []db.ApplicationTarget{appTarget(1, db.TargetLabel, value)}}}
	db.AddRivals(grants, append([]db.ApplicationTarget{grants[0].Targets[0]}, rivals...))
	return grants[0]
}

func (h *appHarness) pods(t *testing.T) []string {
	t.Helper()
	status, body := h.ask(t, http.MethodGet, podsPath, "application/json")
	if status != http.StatusOK {
		t.Fatalf("pods: %d %s", status, body)
	}
	return podNames(t, body)
}

// The label of the object at the top decides, and nothing under it. The fake
// namespace has pods of both releases, and pods that lie about their owner, that
// all wear app=shop.
func TestALabelIsReadAtTheTopOnly(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	made := labelled(fakecluster.Workload("apps/v1", "Deployment", "cart", nil), "app", "shop")
	set := labelled(fakecluster.Workload("apps/v1", "ReplicaSet", "cart-1", made), "app", "other")
	h.cluster.Add(made, set, labelled(fakecluster.Pod("cart-1-a", set), "app", "other"))
	h.apps.set(9, labelGrant("app=shop"))

	if got := h.pods(t); !slices.Equal(got, []string{"cart-1-a", "pay-loose"}) {
		t.Fatalf("got %v", got)
	}
	for name, want := range map[string]int{"cart-1-a": 200, "pay-loose": 200,
		"shop-web-1-a": 403, "pay-fake": 403, "pay-liar": 403, "pay-web-1-a": 403} {
		if status, body := h.ask(t, http.MethodGet, podsPath+"/"+name+"/log", "*/*"); status != want {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	// Nothing but the exact pair.
	for _, value := range []string{"app=sho", "app=shop2", "app=Shop", "App=shop", "ap=shop"} {
		h.apps.set(9, labelGrant(value))
		if got := h.pods(t); len(got) != 0 {
			t.Errorf("%s reaches %v", value, got)
		}
	}
}

func TestALabelStaysInItsNamespace(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.apps.set(9, labelGrant("app=shop"))
	for _, path := range []string{"/api/v1/pods", "/api/v1/namespaces/other/pods", "/api/v1/namespaces/other/pods/pay-loose/log"} {
		if status, body := h.ask(t, http.MethodGet, path, "application/json"); status != http.StatusForbidden {
			t.Errorf("%s: %d %s", path, status, body)
		}
	}
	for name, top := range map[string]objectMeta{
		"of no namespace":    {Kind: "Cluster", Group: "x.io", Name: "a", Labels: map[string]string{"app": "shop"}},
		"of another":         {Kind: "Pod", Name: "a", Namespace: "other", Labels: map[string]string{"app": "shop"}},
		"of unclear release": {Kind: "Pod", Name: "a", Namespace: "data", Helm: helmUnclear, Labels: map[string]string{"app": "shop"}},
	} {
		if grantOwns(labelGrant("app=shop"), 7, "data", top) {
			t.Errorf("an object %s is reached", name)
		}
	}
}

// Every pair of claims two applications can have on one object, and that the page
// an administrator reads says what the proxy does.
func TestALabelGivesWayToEveryOtherClaim(t *testing.T) {
	top := objectMeta{Kind: "Deployment", Group: "apps", Name: "web", Namespace: "data",
		Labels: map[string]string{"app": "shop", "team": "pay", "tier": "front"}}
	released := top
	released.Release, released.ReleaseNamespace, released.Helm = "web", "data", helmHere

	const named, release = "Deployment.apps/web", "web"
	label := func(app uint, value string) db.ApplicationTarget { return appTarget(app, db.TargetLabel, value) }
	for name, tc := range map[string]struct {
		top     objectMeta
		targets []db.ApplicationTarget
		owner   uint
	}{
		"one label":                          {top, []db.ApplicationTarget{label(1, "app=shop")}, 1},
		"two labels of one application":      {top, []db.ApplicationTarget{label(1, "app=shop"), label(1, "team=pay")}, 1},
		"labels of two applications":         {top, []db.ApplicationTarget{label(1, "app=shop"), label(2, "team=pay")}, 0},
		"labels of three applications":       {top, []db.ApplicationTarget{label(1, "app=shop"), label(2, "team=pay"), label(3, "tier=front")}, 0},
		"another label that does not match":  {top, []db.ApplicationTarget{label(1, "app=shop"), label(2, "team=x")}, 1},
		"the object, named by the other":     {top, []db.ApplicationTarget{label(1, "app=shop"), appTarget(2, db.TargetObject, named)}, 2},
		"named over two labels":              {top, []db.ApplicationTarget{label(1, "app=shop"), label(2, "team=pay"), appTarget(3, db.TargetObject, named)}, 3},
		"the release, the other's":           {released, []db.ApplicationTarget{label(1, "app=shop"), appTarget(2, db.TargetHelmRelease, release)}, 2},
		"a release nobody has":               {released, []db.ApplicationTarget{label(1, "app=shop")}, 1},
		"its own label and its own release":  {released, []db.ApplicationTarget{label(2, "app=shop"), appTarget(2, db.TargetHelmRelease, release)}, 2},
		"both of one, a label of the other":  {released, []db.ApplicationTarget{label(1, "app=shop"), label(2, "team=pay"), appTarget(2, db.TargetHelmRelease, release)}, 2},
		"an object target a release cancels": {released, []db.ApplicationTarget{label(1, "app=shop"), appTarget(2, db.TargetObject, named)}, 1},
	} {
		apps := []db.Application{{ID: 1}, {ID: 2}, {ID: 3}}
		grants := []db.ApplicationGrant{}
		for i := range apps {
			for _, target := range tc.targets {
				if target.ApplicationID == apps[i].ID {
					apps[i].Targets = append(apps[i].Targets, target)
				}
			}
			grants = append(grants, db.ApplicationGrant{ApplicationID: apps[i].ID, ClusterID: 7, Targets: apps[i].Targets})
		}
		db.AddRivals(grants, tc.targets)
		for _, grant := range grants {
			if got, want := grantOwns(grant, 7, "data", tc.top), grant.ApplicationID == tc.owner; got != want {
				t.Errorf("%s: application %d reaches it: %v", name, grant.ApplicationID, got)
			}
		}
		shown := uint(0)
		if app := tc.top.asTop().Application(7, apps); app != nil {
			shown = app.ID
		}
		if shown != tc.owner {
			t.Errorf("%s: shown as application %d's, want %d", name, shown, tc.owner)
		}
	}
}

// Somebody who holds both applications still sees nothing of what both match:
// what an object belongs to does not depend on who is looking.
func TestHoldingBothApplicationsDoesNotSettleIt(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	h.cluster.Add(labelled(fakecluster.Pod("both", nil), "app", "shop", "team", "pay"))
	one, two := appTarget(1, db.TargetLabel, "app=shop"), appTarget(2, db.TargetLabel, "team=pay")
	grants := []db.ApplicationGrant{
		{ApplicationID: 1, Name: "shop", ClusterID: 7, Level: db.ApplicationLevelLogs, Targets: []db.ApplicationTarget{one}},
		{ApplicationID: 2, Name: "pay", ClusterID: 7, Level: db.ApplicationLevelLogs, Targets: []db.ApplicationTarget{two}},
	}
	db.AddRivals(grants, []db.ApplicationTarget{one, two})
	h.apps.set(9, grants...)
	if got := h.pods(t); !slices.Equal(got, []string{"pay-loose"}) {
		t.Fatalf("got %v", got)
	}
}

// A store that did not say what the others have is not one that said "nothing".
func TestALabelNeedsToKnowTheOthers(t *testing.T) {
	h := newAppHarness(t, db.ApplicationLevelLogs)
	grant := labelGrant("app=shop")
	grant.Rivals = nil
	h.apps.set(9, grant)
	if got := h.pods(t); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

// A label is changed in the cluster, where kubemg is not asked. An open log must
// not go on showing what a new one would be refused.
func TestAnOpenLogEndsWithTheLabel(t *testing.T) {
	relabel := func(pairs ...string) func(*appHarness, object) {
		return func(h *appHarness, made object) {
			changed := labelled(fakecluster.Workload("apps/v1", "Deployment", "cart", nil), pairs...)
			changed["metadata"].(map[string]any)["uid"] = made["metadata"].(map[string]any)["uid"]
			h.setAnswer(changed)
		}
	}
	for name, end := range map[string]func(*appHarness, object){
		"kept":                    relabel("app", "shop", "new", "label"),
		"removed":                 relabel(),
		"changed":                 relabel("app", "Shop"),
		"claimed by another, too": relabel("app", "shop", "team", "pay"),
		"unreadable":              func(h *appHarness, _ object) { h.setAnswer(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newAppHarness(t, db.ApplicationLevelLogs)
			h.proxy.recheck = 20 * time.Millisecond
			made := labelled(fakecluster.Workload("apps/v1", "Deployment", "cart", nil), "app", "shop")
			set := fakecluster.Workload("apps/v1", "ReplicaSet", "cart-1", made)
			h.cluster.Add(made, set, fakecluster.Pod("cart-1-a", set))
			h.apps.set(9, labelGrant("app=shop", appTarget(2, db.TargetLabel, "team=pay")))

			response := h.proxyRequest(http.MethodGet, "/api/v1/clusters/7/proxy"+podsPath+"/cart-1-a/log?follow=true", h.token(h.dana))
			defer response.Body.Close()
			line := make([]byte, 11)
			if _, err := io.ReadFull(response.Body, line); err != nil {
				t.Fatalf("the log did not open: %v", err)
			}
			closed := func() bool {
				events := h.audit.events()
				for _, event := range events {
					if event.Phase == PhaseClose {
						return event.Error != ""
					}
				}
				return false
			}
			time.Sleep(100 * time.Millisecond)
			if closed() {
				t.Fatal("the log ended while it was still allowed")
			}
			end(h, made)
			if name == "kept" {
				time.Sleep(100 * time.Millisecond)
				if closed() {
					t.Fatal("the log ended although the label is still there")
				}
				return
			}
			waitFor(t, closed)
		})
	}
}

// setAnswer makes the cluster answer a read of the Deployment cart with this
// object, or with a failure.
func (h *appHarness) setAnswer(cart object) {
	h.changed.Store(&cart)
}
