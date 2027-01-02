package db

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestHelmDriftRowsAreReplacedWholeAndSurviveAFailure(t *testing.T) {
	store, gdb := postgresStore(t)
	_, clusters := seedTeam(t, gdb)
	ctx := context.Background()
	first := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	row := func(name string) HelmDriftRelease {
		return HelmDriftRelease{Namespace: "shop", Name: name, Status: "drifted", Drifted: []string{"Deployment/" + name}}
	}
	write := func(id uint, at time.Time, names ...string) {
		t.Helper()
		var rows []HelmDriftRelease
		for _, name := range names {
			rows = append(rows, row(name))
		}
		if err := store.ReplaceHelmDrift(ctx, id, at, rows); err != nil {
			t.Fatal(err)
		}
	}
	write(clusters[0].ID, first, "a", "b")
	write(clusters[1].ID, first, "c")
	write(clusters[0].ID, first.Add(time.Hour), "b")
	if err := store.RecordHelmDriftFailure(ctx, clusters[0].ID, first.Add(2*time.Hour), "gone"); err != nil {
		t.Fatal(err)
	}

	rows, err := store.HelmDriftReleases(ctx, []uint{clusters[0].ID})
	if err != nil || len(rows) != 1 || rows[0].Name != "b" || len(rows[0].Drifted) != 1 {
		t.Fatalf("%v %+v", err, rows)
	}
	checks, err := store.HelmDriftClusters(ctx)
	if err != nil || len(checks) != 2 {
		t.Fatalf("%v %+v", err, checks)
	}
	failed := checks[0]
	if failed.Message != "gone" || failed.CheckedAt == nil || !failed.CheckedAt.Equal(first.Add(time.Hour)) ||
		!failed.AttemptedAt.Equal(first.Add(2*time.Hour)) {
		t.Errorf("a failure lost when the last good check was: %+v", failed)
	}
	write(clusters[0].ID, first.Add(3*time.Hour))
	if checks, _ = store.HelmDriftClusters(ctx); checks[0].Message != "" {
		t.Errorf("a finished check kept the old failure: %+v", checks[0])
	}

	if err := store.DeleteCluster(ctx, clusters[1].ID); err != nil {
		t.Fatal(err)
	}
	if rows, _ = store.HelmDriftReleases(ctx, []uint{clusters[1].ID}); len(rows) != 0 {
		t.Errorf("a removed cluster left %+v", rows)
	}
	if err := store.ReplaceHelmDrift(ctx, clusters[1].ID, first, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed cluster was written to: %v", err)
	}
}

// "Never compared" and "nothing known" are different answers to the alarm.
func TestHelmDriftKnownObjectsKeepNullApartFromEmpty(t *testing.T) {
	store, gdb := postgresStore(t)
	_, clusters := seedTeam(t, gdb)
	ctx := context.Background()
	want := map[string][]string{"empty": {}, "never": nil, "some": {"ConfigMap/a"}}
	var rows []HelmDriftRelease
	for name, known := range want {
		rows = append(rows, HelmDriftRelease{Namespace: "shop", Name: name, Status: "unknown", Known: known})
	}
	if err := store.ReplaceHelmDrift(ctx, clusters[0].ID, time.Now(), rows); err != nil {
		t.Fatal(err)
	}
	got, err := store.HelmDriftReleases(ctx, []uint{clusters[0].ID})
	if err != nil || len(got) != len(want) {
		t.Fatalf("%v %+v", err, got)
	}
	for _, row := range got {
		if known := want[row.Name]; (row.Known == nil) != (known == nil) || len(row.Known) != len(known) {
			t.Errorf("%s: wrote %#v, read %#v", row.Name, known, row.Known)
		}
	}
}

// The reference files run over what the server built, and alone on an empty
// database, and the server starts on the result.
func TestHelmDriftReferenceMigration(t *testing.T) {
	_, gdb := postgresStore(t)
	var script []byte
	for _, name := range []string{"036_helm_drift.sql", "037_helm_drift_alarms.sql"} {
		part, err := os.ReadFile("../../migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		script = append(script, part...)
	}
	if err := gdb.Exec(string(script)).Error; err != nil {
		t.Fatalf("over the server's own schema: %v", err)
	}
	if err := gdb.Migrator().DropTable(&HelmDriftRelease{}, &HelmDriftCluster{}); err != nil {
		t.Fatal(err)
	}
	if err := gdb.Exec(string(script)).Error; err != nil {
		t.Fatalf("on its own: %v", err)
	}
	if err := Migrate(gdb); err != nil {
		t.Fatalf("the server does not start on it: %v", err)
	}
}
