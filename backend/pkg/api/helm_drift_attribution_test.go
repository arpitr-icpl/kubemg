package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

/*
 * Naming a person is the one thing here that can do them harm, so what is pinned
 * is who must not be named, and what must not be said when nobody is.
 */

// driftWrite is a patch of an object in shop, by user 7 on cluster 1.
func driftWrite(at, username, resource, name string) db.AuditEvent {
	stamp, err := time.Parse(time.RFC3339, at)
	if err != nil {
		panic(err)
	}
	return db.AuditEvent{
		At: stamp, UserID: 7, Username: username, ClusterID: 1, Verb: "patch", Status: 200,
		Path: "/api/v1/namespaces/shop/" + resource + "/" + name, Namespace: "shop", Resource: resource, Name: name,
	}
}

func driftedReport(objects int) helmDriftReport {
	report := helmDriftReport{written: time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC), Notices: []string{}}
	for i := range objects {
		report.Objects = append(report.Objects, helmDriftObject{
			Kind: "ConfigMap", Namespace: "shop", Name: fmt.Sprintf("m%d", i), Status: driftDrifted, plural: "configmaps",
		})
	}
	return report
}

func TestHelmDriftNamesOnlyAWriteThatChangedTheObject(t *testing.T) {
	later := "2026-05-01T11:00:00Z"
	edit := func(change func(*db.AuditEvent)) db.AuditEvent {
		event := driftWrite(later, "alice", "configmaps", "m0")
		change(&event)
		return event
	}
	for name, tc := range map[string]struct {
		event db.AuditEvent
		named bool
	}{
		"a patch":             {edit(func(*db.AuditEvent) {}), true},
		"a delete":            {edit(func(e *db.AuditEvent) { e.Verb = "delete" }), true},
		"a scale":             {edit(func(e *db.AuditEvent) { e.Path += "/scale" }), true},
		"before the revision": {driftWrite("2026-05-01T09:00:00Z", "alice", "configmaps", "m0"), false},
		// Helm writes its objects, then its record, whose time has no fraction.
		"the release's own, in the record's second": {driftWrite("2026-05-01T10:00:00.7Z", "alice", "configmaps", "m0"), false},
		"refused":                 {edit(func(e *db.AuditEvent) { e.Status = 403 }), false},
		"a rehearsal":             {edit(func(e *db.AuditEvent) { e.Path += "?dryRun=All" }), false},
		"a call below the object": {edit(func(e *db.AuditEvent) { e.Path += "/status" }), false},
		"a read":                  {edit(func(e *db.AuditEvent) { e.Verb = "get" }), false},
		"another object":          {driftWrite(later, "alice", "configmaps", "m1"), false},
		"another kind":            {driftWrite(later, "alice", "secrets", "m0"), false},
		"another namespace":       {edit(func(e *db.AuditEvent) { e.Namespace = "other" }), false},
		"another cluster":         {edit(func(e *db.AuditEvent) { e.ClusterID = 2 }), false},
	} {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore()
			store.audit = []db.AuditEvent{tc.event}
			report := driftedReport(1)
			attributeHelmDrift(context.Background(), store, &db.User{ID: 1, Role: db.RoleAdmin}, 1, &report, true)
			if change := report.Objects[0].Change; (change != nil) != tc.named {
				t.Errorf("named %+v", change)
			}
			if said := strings.Contains(strings.Join(report.Notices, " "), "leaves no record here"); said == tc.named {
				t.Errorf("notices %q", report.Notices)
			}
		})
	}
}

func TestHelmDriftAttributionSaysWhatItCannotKnow(t *testing.T) {
	admin, person := &db.User{ID: 1, Role: db.RoleAdmin}, &db.User{ID: 2, Role: db.RoleUser}
	ask := func(user *db.User, trail auditTrailReader, report helmDriftReport, every bool) (helmDriftReport, string) {
		attributeHelmDrift(context.Background(), trail, user, 1, &report, every)
		return report, strings.Join(report.Notices, " ")
	}
	store := newFakeStore()
	store.audit = []db.AuditEvent{driftWrite("2026-05-01T11:00:00Z", "alice", "configmaps", "m0")}

	report, said := ask(person, store, driftedReport(1), true)
	if report.Objects[0].Change != nil || !strings.Contains(said, "Only your own") || strings.Contains(said, "alice") {
		t.Errorf("somebody else's write reached a person who may not read it: %+v %q", report.Objects[0].Change, said)
	}
	if _, said = ask(admin, store, driftedReport(2), false); !strings.Contains(said, "not to keep every write") {
		t.Errorf("a trail that drops writes: %q", said)
	}
	unknown := driftedReport(1)
	unknown.written = time.Time{}
	if report, said = ask(admin, store, unknown, true); report.Objects[0].Change != nil || !strings.Contains(said, "not known") {
		t.Errorf("no time to start from: %+v %q", report.Objects[0].Change, said)
	}
	if _, said = ask(admin, failingTrail{}, driftedReport(1), true); said != attributionUnreadable {
		t.Errorf("an unreadable trail: %q", said)
	}
	matching := driftedReport(1)
	matching.Objects[0].Status = driftInSync
	if _, said = ask(admin, failingTrail{}, matching, true); said != "" {
		t.Errorf("nothing differs: %q", said)
	}
	counted := &countingTrail{}
	if _, said = ask(admin, counted, driftedReport(maxAttributedObjects+1), true); counted.reads != maxAttributedObjects ||
		!strings.Contains(said, "first 25 objects") {
		t.Errorf("%d reads, %q", counted.reads, said)
	}
}

// Fifty rehearsals do not hide that there are more rows behind them.
func TestHelmDriftTrailLongerThanItReads(t *testing.T) {
	store := newFakeStore()
	for i := range driftTrailRows + 1 {
		event := driftWrite("2026-05-01T11:00:00Z", "alice", "configmaps", "m0")
		event.At = event.At.Add(time.Duration(i) * time.Second)
		event.Path += "?dryRun=All"
		store.audit = append(store.audit, event)
	}
	report := driftedReport(1)
	attributeHelmDrift(context.Background(), store, &db.User{ID: 1, Role: db.RoleAdmin}, 1, &report, true)
	if said := strings.Join(report.Notices, " "); said != attributionUnreadable {
		t.Errorf("got %q", said)
	}
}

type failingTrail struct{}

func (failingTrail) ListAuditEvents(context.Context, db.AuditFilter) ([]db.AuditEvent, int64, error) {
	return nil, 0, errors.New("down")
}

type countingTrail struct{ reads int }

func (c *countingTrail) ListAuditEvents(context.Context, db.AuditFilter) ([]db.AuditEvent, int64, error) {
	c.reads++
	return nil, 0, nil
}
