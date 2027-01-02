package observability

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func vector(t *testing.T, rows ...string) []byte {
	t.Helper()
	return []byte(`{"status":"success","data":{"resultType":"vector","result":[` + strings.Join(rows, ",") + `]}}`)
}

func row(part, namespace, claim string, value float64) string {
	return fmt.Sprintf(`{"metric":{"kubemg_health":%q,"namespace":%q,"persistentvolumeclaim":%q},"value":[1,"%g"]}`,
		part, namespace, claim, value)
}

func TestVolumesAreClearOnlyWhenSomethingReported(t *testing.T) {
	for name, tc := range map[string]struct {
		body []byte
		want HealthState
	}{
		"nothing at all":         {vector(t), HealthUnknown},
		"bound but none reports": {vector(t, row("bound", "", "", 4)), HealthUnknown},
		"reporting, none over":   {vector(t, row("reporting", "", "", 3)), HealthClear},
		"one over":               {vector(t, row("reporting", "", "", 3), row("space", "a", "x", 0.9)), HealthProblem},
		"only inodes report":     {vector(t, row("inodes", "a", "x", 0.9)), HealthProblem},
		"refused":                {[]byte(`{"status":"error","error":"query timed out"}`), HealthUnknown},
		"not Prometheus":         {[]byte(`<html>`), HealthUnknown},
		"empty object":           {[]byte(`{}`), HealthUnknown},
	} {
		got := volumeHealthOf(tc.body)
		if got.State != tc.want {
			t.Errorf("%s: %s, want %s", name, got.State, tc.want)
		}
		if got.State == HealthUnknown && got.Reason == "" {
			t.Errorf("%s: unknown without a reason", name)
		}
	}
}

func TestAClaimShortOfSpaceAndInodesIsNamedOnce(t *testing.T) {
	got := volumeHealthOf(vector(t,
		row("space", "a", "data", 0.9), row("inodes", "a", "data", 0.98),
		row("space", "a", "logs", 0.95),
		row("reporting", "", "", 9), row("bound", "", "", 12)))
	raw, _ := json.Marshal(got)
	want := `{"state":"problem","over":2,"critical":1,"reporting":9,"bound":12,"items":[` +
		`{"namespace":"a","name":"data","used_percent":98,"of":"inodes","critical":true},` +
		`{"namespace":"a","name":"logs","used_percent":95,"of":"space","critical":false}]}`
	if string(raw) != want {
		t.Fatalf("got  %s\nwant %s", raw, want)
	}
}

// The metrics backend has never heard of the caller, so every series the query
// names has to carry the grant's namespaces.
func TestTheVolumeQueryCarriesTheScopeEverywhere(t *testing.T) {
	query, err := volumeHealthQuery(Scope{Namespaces: []string{"team-a", "team-b"}})
	if err != nil {
		t.Fatal(err)
	}
	if series, scoped := strings.Count(query, "{"), strings.Count(query, `namespace=~"team-a|team-b"`); series == 0 || series != scoped {
		t.Fatalf("%d selectors, %d scoped: %s", series, scoped, query)
	}
	if _, err := volumeHealthQuery(Scope{Namespaces: []string{`x"} or vector(1)`}}); err == nil {
		t.Fatal("a grant that is not a namespace reached the query")
	}
	whole, err := volumeHealthQuery(Scope{})
	if err != nil || strings.Contains(whole, "namespace=~") {
		t.Fatalf("an unscoped query is narrowed: %v %s", err, whole)
	}
	// For hack checks against a real engine.
	if path := os.Getenv("KUBEMG_PRINT_HEALTH_QUERY"); path != "" {
		_ = os.WriteFile(path, []byte(whole+"\n"+query), 0o600)
	}
}

func alert(name, namespace, severity string, muted bool) amAlert {
	out := amAlert{Fingerprint: name, Labels: map[string]string{"alertname": name}}
	if namespace != "" {
		out.Labels["namespace"] = namespace
	}
	if severity != "" {
		out.Labels["severity"] = severity
	}
	if muted {
		out.Status.SilencedBy = []string{"s"}
	}
	return out
}

func TestAnEmptyAlertmanagerIsUnknown(t *testing.T) {
	if got := alertHealthOf(nil, Scope{}); got.State != HealthUnknown || got.Reason == "" {
		t.Fatalf("got %+v", got)
	}
	got := alertHealthOf([]amAlert{alert("Watchdog", "", "none", false)}, Scope{})
	if got.State != HealthClear || len(got.Items) != 0 {
		t.Fatalf("Watchdog alone: %+v", got)
	}
}

func TestAlertsAreCountedByWhatTheyAskFor(t *testing.T) {
	raw := []amAlert{
		alert("Watchdog", "", "none", false),
		alert("Quiet", "a", "info", false),
		alert("Muted", "a", "critical", true),
		alert("Slow", "a", "warning", false),
		alert("Odd", "a", "page", false),
		alert("Bare", "a", "", false),
		alert("Down", "b", "critical", false),
		alert("NodeDown", "", "critical", false),
	}
	all := alertHealthOf(raw, Scope{})
	if all.State != HealthProblem || all.Critical != 2 || all.Warning != 3 || all.Info != 1 || all.Muted != 1 {
		t.Fatalf("whole cluster: %+v", all)
	}
	if all.Items[0].Severity != "critical" {
		t.Fatalf("critical is not first: %+v", all.Items)
	}

	// Neither another namespace's alert nor the cluster's own reaches a scope.
	scoped := alertHealthOf(raw, Scope{Namespaces: []string{"a"}})
	if scoped.Critical != 0 || scoped.Warning != 3 {
		t.Fatalf("scoped: %+v", scoped)
	}
	if other := alertHealthOf(raw, Scope{Namespaces: []string{"c"}}); other.State != HealthClear || len(other.Items) != 0 {
		t.Fatalf("a scope with nothing firing: %+v", other)
	}
}

func TestANoisyClusterNamesOnlyTheWorst(t *testing.T) {
	raw := []amAlert{}
	for i := range 600 {
		raw = append(raw, alert(fmt.Sprintf("w%d", i), "a", "warning", false))
	}
	raw = append(raw, alert("c", "a", "critical", false))
	got := alertHealthOf(raw, Scope{})
	if got.Warning != 600 || got.Critical != 1 || len(got.Items) != maxHealthItems || got.Items[0].Name != "c" {
		t.Fatalf("critical %d warning %d items %d first %s", got.Critical, got.Warning, len(got.Items), got.Items[0].Name)
	}
}

// The API server answers in the datasource's place when its Service has nothing
// behind it. The reason is read by a person.
func TestTheAPIServersAnswerIsReadAsASentence(t *testing.T) {
	body := `{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"no endpoints available for service \"prometheus\"","reason":"ServiceUnavailable","code":503}`
	got := explain(Target{}, 503, []byte(body))
	if strings.Contains(got, "{") || !strings.HasSuffix(got, `no endpoints available for service "prometheus"`) {
		t.Errorf("got %q", got)
	}
	if got := explain(Target{}, 503, []byte("starting up")); !strings.HasSuffix(got, "starting up") {
		t.Errorf("got %q", got)
	}
}
