package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/observability"
)

/*
 * What is new, and what is not. An alarm that fires for what was already there
 * gets muted, and one that stays quiet for what is new is worse than none.
 */

func TestNewHelmDrift(t *testing.T) {
	row := func(status string, drifted, unread []string) db.HelmDriftRelease {
		return db.HelmDriftRelease{Revision: 2, ComparedRevision: 2, Status: status, Drifted: drifted, Unread: unread}
	}
	baseline := func(known ...string) *db.HelmDriftRelease {
		return &db.HelmDriftRelease{Known: append([]string{}, known...)}
	}
	upgrading := row(driftDrifted, []string{"a"}, nil)
	upgrading.Revision = 3

	for _, tc := range []struct {
		name         string
		before       *db.HelmDriftRelease
		now          db.HelmDriftRelease
		found, known string // known "null" is no baseline
	}{
		{"a release seen for the first time", nil, row(driftDrifted, []string{"a"}, nil), "", "a"},
		{"a release never compared before", &db.HelmDriftRelease{}, row(driftDrifted, []string{"a"}, nil), "", "a"},
		{"an object that starts to differ", baseline(), row(driftDrifted, []string{"a"}, nil), "a", "a"},
		{"one that already did", baseline("a"), row(driftDrifted, []string{"a"}, nil), "", "a"},
		{"a second one", baseline("a"), row(driftDrifted, []string{"a", "b"}, nil), "b", "a b"},
		{"one that is put right", baseline("a"), row(driftInSync, nil, nil), "", ""},
		{"known drift that cannot be read", baseline("a"), row(driftUnknown, nil, []string{"a", "b"}), "", "a"},
		{"an object unread from the start", nil, row(driftUnknown, nil, []string{"a"}), "", "a"},
		{"a release that could not be compared", baseline("a"), row(driftUnknown, nil, nil), "", "a"},
		{"one that could not be, ever", nil, row(driftUnknown, nil, nil), "", "null"},
		{"an upgrade that has not succeeded", baseline(), upgrading, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found := newHelmDrift(tc.before, &tc.now)
			known := strings.Join(tc.now.Known, " ")
			if tc.now.Known == nil {
				known = "null"
			}
			if got := strings.Join(found, " "); got != tc.found || known != tc.known {
				t.Errorf("found %q, known %q; want %q, %q", got, known, tc.found, tc.known)
			}
		})
	}
}

// driftAlarms drives the check over one release of one object, which each test
// changes between passes.
type driftAlarms struct {
	env     *testEnv
	cluster *db.Cluster
	watch   *helmDriftWatch
	now     time.Time
	table   *driftTable
	signals []observability.Signal
}

func newDriftAlarms(t *testing.T) *driftAlarms {
	d := &driftAlarms{env: newTestEnv(t), now: time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC), table: fleetTable(t)}
	d.cluster = d.env.store.addAgentCluster("edge", "dev", "agent-token")
	d.watch = driftWatch(d.env.store, &d.now, 1, func(uint) (trafficReader, bool) { return d.table, true })
	d.watch.rules = func() []db.AlarmRule { return []db.AlarmRule{{Trigger: db.TriggerHelmDrift, Enabled: true}} }
	d.watch.observe = func(signal observability.Signal) { d.signals = append(d.signals, signal) }
	d.release(t, stored(1, "deployed", "---\n"+configMap("a", "1")))
	return d
}

// release puts the release in the cluster, in its list and in its history.
func (d *driftAlarms) release(t *testing.T, revisions ...helmStoredRevision) {
	t.Helper()
	d.table.set(helmPage(helmStatusPath("deployed"), helmPageSize, ""), 200, secretPage(t, "", revisions[len(revisions)-1]))
	d.table.set(helmPage(helmSecretsPath("shop", "web"), helmPageSize, ""), 200, secretPage(t, "", revisions...))
}

func (d *driftAlarms) pass() int {
	d.signals = nil
	d.now = d.now.Add(time.Hour)
	d.watch.tick(context.Background())
	return len(d.signals)
}

func (d *driftAlarms) live(value string) { d.table.set(mapPath+"a", 200, configMap("a", value)) }

func TestHelmDriftAlarmsOnceOnNewDrift(t *testing.T) {
	d := newDriftAlarms(t)
	d.live("2")
	if d.pass() != 0 {
		t.Fatalf("the first check alarmed on what was already there: %+v", d.signals)
	}
	d.live("1")
	d.pass()
	d.live("s3cret-looking-value")
	if d.pass() != 1 {
		t.Fatalf("%d alarms for one new drift", len(d.signals))
	}
	signal := d.signals[0]
	if signal.Source != observability.SourceHelmDrift || signal.ClusterID != d.cluster.ID || signal.Namespace != "shop" ||
		signal.Application != "web" || !strings.Contains(signal.Message, "ConfigMap/a") {
		t.Errorf("got %+v", signal)
	}
	if strings.Contains(signal.Message, "s3cret") {
		t.Errorf("a value left in the alarm: %s", signal.Message)
	}
	if d.pass() != 0 {
		t.Error("the same drift alarmed twice")
	}
}

func TestHelmDriftAlarmNamesTheLastWrite(t *testing.T) {
	d := newDriftAlarms(t)
	revision := stored(1, "deployed", "---\n"+configMap("a", "1"))
	page := secretPage(t, "", revision)
	page = strings.Replace(page, `"metadata":{"labels"`, `"metadata":{"managedFields":[{"manager":"helm","time":"2026-05-01T09:00:00Z"}],"labels"`, 1)
	d.table.set(helmPage(helmStatusPath("deployed"), helmPageSize, ""), 200, page)
	d.table.set(helmPage(helmSecretsPath("shop", "web"), helmPageSize, ""), 200, page)
	drift := func(value string) observability.Signal {
		t.Helper()
		d.live("1")
		d.pass()
		d.live(value)
		if d.pass() != 1 {
			t.Fatalf("%d alarms", len(d.signals))
		}
		return d.signals[0]
	}

	if signal := drift("2"); signal.Username != "" || !strings.Contains(signal.Message, "outside KubeMG leaves no record") {
		t.Errorf("no write found: %+v", signal)
	}
	d.watch.keepsEveryWrite = func(context.Context) bool { return false }
	if signal := drift("3"); strings.Contains(signal.Message, "No write") {
		t.Errorf("a trail that drops writes was taken for proof: %s", signal.Message)
	}
	write := driftWrite("2026-05-01T12:00:00Z", "alice", "configmaps", "a")
	write.ClusterID = d.cluster.ID
	d.env.store.audit = append(d.env.store.audit, write)
	if signal := drift("4"); signal.Username != "alice" || !strings.Contains(signal.Message, "patch of ConfigMap/a by alice") {
		t.Errorf("the write is not named: %+v", signal)
	}
}

// Drift while the cluster was away, or while the object was unreadable, is new
// once it is seen.
func TestHelmDriftAlarmsAfterAGap(t *testing.T) {
	d := newDriftAlarms(t)
	d.pass()
	d.table.set(mapPath+"a", 403, `{"message":"forbidden"}`)
	if d.pass() != 0 {
		t.Fatal("an unreadable object alarmed")
	}
	d.live("2")
	if d.pass() != 1 {
		t.Fatal("drift behind a gap was lost")
	}
}

func TestHelmDriftReadsTwiceBeforeItAlarms(t *testing.T) {
	// The object reads as changed once, and as it should be from then on.
	d := newDriftAlarms(t)
	d.pass()
	reads := 0
	d.table.answers[mapPath+"a"] = func() (int, string, error) {
		if reads++; reads == 1 {
			return 200, configMap("a", "2"), nil
		}
		return 200, configMap("a", "1"), nil
	}
	if d.pass() != 0 {
		t.Error("a passing difference alarmed")
	}

	// An upgrade began while the check was running.
	d = newDriftAlarms(t)
	d.pass()
	d.live("2")
	d.table.set(helmPage(helmSecretsPath("shop", "web"), helmPageSize, ""), 200, secretPage(t, "",
		stored(2, "pending-upgrade", "---\n"+configMap("a", "2")), stored(1, "deployed", "---\n"+configMap("a", "1"))))
	if d.pass() != 0 {
		t.Error("an upgrade in progress alarmed")
	}

	// It could not be read again: not now, but not never.
	d = newDriftAlarms(t)
	d.pass()
	d.live("2")
	history := helmPage(helmSecretsPath("shop", "web"), helmPageSize, "")
	answer := d.table.answers[history]
	d.table.answers[history] = func() (int, string, error) { return 0, "", errors.New("closed") }
	if d.pass() != 0 {
		t.Error("unconfirmed drift alarmed")
	}
	d.table.answers[history] = answer
	if d.pass() != 1 {
		t.Error("unconfirmed drift was forgotten")
	}
}

// Switching a rule on is not news: what differs by then is on the page.
func TestHelmDriftRuleSwitchedOnLater(t *testing.T) {
	d := newDriftAlarms(t)
	rules := d.watch.rules
	d.watch.rules = func() []db.AlarmRule {
		return []db.AlarmRule{{Trigger: db.TriggerHelmDrift, Enabled: true, ClusterID: d.cluster.ID + 1}}
	}
	d.pass()
	d.live("2")
	if d.pass() != 0 {
		t.Error("a rule for another cluster alarmed")
	}
	d.watch.rules = rules
	if d.pass() != 0 {
		t.Error("drift from before the rule alarmed")
	}
}

func TestHelmDriftRule(t *testing.T) {
	env := newTestEnv(t)
	token := env.tokenFor(t, env.store.addUser("admin", "secret123", "admin"))
	channel := env.store.addAlarmChannel(db.AlarmChannel{
		Name: "hook", Kind: db.ChannelWebhook, URL: "https://hook.example.com/x", Enabled: true,
	})
	rec := env.do(t, http.MethodPost, "/api/v1/alarms/rules", token, map[string]any{
		"name": "drift", "trigger": db.TriggerHelmDrift, "channel_id": channel.ID, "namespaces": []string{"shop"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	signal := helmDriftSignal(&db.Cluster{ID: 1, Name: "edge"},
		db.HelmDriftRelease{Namespace: "shop", Name: "web", ComparedRevision: 2}, []string{"ConfigMap/a", "Service/b"}, time.Now())
	rule := db.AlarmRule{Trigger: db.TriggerHelmDrift, Namespaces: "shop"}
	if !observability.Matches(rule, signal) {
		t.Error("a rule for the release's namespace does not match")
	}
	rule.Namespaces = "other"
	if observability.Matches(rule, signal) {
		t.Error("a rule for another namespace matches")
	}
}
