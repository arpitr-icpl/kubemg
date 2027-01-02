package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// These need PostgreSQL; see postgresStore.

// Changes made at the same time: one release ends in one application, one
// person has one row, and nothing is left behind by a deletion.
func TestApplicationChangesAtOncePostgres(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	user, clusters := seedTeam(t, gdb)
	apps := []*Application{{Name: "shop"}, {Name: "pay"}}
	for _, app := range apps {
		if err := store.CreateApplication(ctx, app); err != nil {
			t.Fatal(err)
		}
	}
	target := ApplicationTarget{ClusterID: clusters[0].ID, Namespace: "data", Kind: TargetHelmRelease, Value: "contested"}
	atOnce := func(count int, do func(int)) {
		var group sync.WaitGroup
		for i := range count {
			group.Add(1)
			go func() { defer group.Done(); do(i) }()
		}
		group.Wait()
	}
	for range 10 {
		for _, app := range apps {
			if err := store.SetApplicationTargets(ctx, app.ID, nil); err != nil {
				t.Fatal(err)
			}
		}
		atOnce(8, func(i int) {
			if err := store.SetApplicationTargets(ctx, apps[i%2].ID, []ApplicationTarget{target}); err != nil && !errors.Is(err, ErrConflict) {
				t.Errorf("a race answered %v", err)
			}
		})
		var rows int64
		if gdb.Model(&ApplicationTarget{}).Count(&rows); rows != 1 {
			t.Fatalf("the release is held %d times", rows)
		}
	}
	owner := ApplicationTarget{}
	if err := gdb.First(&owner).Error; err != nil {
		t.Fatal(err)
	}
	atOnce(8, func(i int) {
		level := []string{ApplicationLevelLogs, ApplicationLevelViewer}[i%2]
		if _, err := store.SetApplicationAccess(ctx, &ApplicationAccess{ApplicationID: owner.ApplicationID, ClusterID: clusters[0].ID,
			UserID: &user.ID, Level: level}); err != nil {
			t.Errorf("give access: %v", err)
		}
	})
	if rows, _ := store.ApplicationAccessList(ctx, owner.ApplicationID); len(rows) != 1 {
		t.Errorf("one person has %d rows", len(rows))
	}
	atOnce(6, func(i int) {
		if i == 0 {
			_ = store.DeleteApplication(ctx, owner.ApplicationID)
			return
		}
		_, _ = store.SetApplicationAccess(ctx, &ApplicationAccess{ApplicationID: owner.ApplicationID, ClusterID: clusters[0].ID,
			UserID: &user.ID, Level: ApplicationLevelLogs})
	})
	var left int64
	if gdb.Model(&ApplicationAccess{}).Count(&left); left != 0 {
		t.Errorf("%d rows outlived their application", left)
	}
}

func TestApplicationGrantsEndByTheClockPostgres(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	user, clusters := seedTeam(t, gdb)
	app := &Application{Name: "shop"}
	if err := store.CreateApplication(ctx, app); err != nil {
		t.Fatal(err)
	}
	if err := store.SetApplicationTargets(ctx, app.ID, []ApplicationTarget{{ClusterID: clusters[0].ID, Namespace: "data",
		Kind: TargetHelmRelease, Value: "shop"}}); err != nil {
		t.Fatal(err)
	}
	ends := time.Now().UTC().Add(700 * time.Millisecond)
	if _, err := store.SetApplicationAccess(ctx, &ApplicationAccess{ApplicationID: app.ID, ClusterID: clusters[0].ID,
		UserID: &user.ID, Level: ApplicationLevelLogs, ExpiresAt: &ends}); err != nil {
		t.Fatal(err)
	}
	if held, err := store.ApplicationGrants(ctx, user.ID, 0); err != nil || len(held) != 1 {
		t.Fatalf("before: %+v %v", held, err)
	}
	time.Sleep(time.Until(ends) + 20*time.Millisecond)
	if held, err := store.ApplicationGrants(ctx, user.ID, 0); err != nil || len(held) != 0 {
		t.Errorf("after: %+v %v", held, err)
	}
}

// Taking an application's last target off a cluster takes the access there with
// it. Left behind, it comes back to life when anything is added on that cluster
// again, for people nobody chose this time.
func TestRemovingTheLastTargetOnAClusterRemovesItsAccessPostgres(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	user, clusters := seedTeam(t, gdb)
	app := &Application{Name: "shop"}
	if err := store.CreateApplication(ctx, app); err != nil {
		t.Fatal(err)
	}
	here := ApplicationTarget{ClusterID: clusters[0].ID, Namespace: "data", Kind: TargetHelmRelease, Value: "shop"}
	there := here
	there.ClusterID = clusters[1].ID
	set := func(targets ...ApplicationTarget) {
		t.Helper()
		if err := store.SetApplicationTargets(ctx, app.ID, targets); err != nil {
			t.Fatal(err)
		}
	}
	set(here, there)
	for _, cluster := range clusters[:2] {
		if _, err := store.SetApplicationAccess(ctx, &ApplicationAccess{ApplicationID: app.ID, ClusterID: cluster.ID,
			UserID: &user.ID, Level: ApplicationLevelViewer}); err != nil {
			t.Fatal(err)
		}
	}
	set(there)
	if rows, _ := store.ApplicationAccessList(ctx, app.ID); len(rows) != 1 || rows[0].ClusterID != clusters[1].ID {
		t.Errorf("access left after the last target on a cluster went: %+v", rows)
	}
	other := here
	other.Value = "something-else"
	set(there, other)
	if held, _ := store.ApplicationGrants(ctx, user.ID, clusters[0].ID); len(held) != 0 {
		t.Errorf("a new target brought old access back: %+v", held)
	}
}

// Removing a cluster takes an application's targets and access there with it,
// for a person and a group, and leaves the same application's other cluster alone.
func TestDeletingAClusterWithApplicationTargetsPostgres(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	user, clusters := seedTeam(t, gdb)
	group := seedGroup(t, store, gdb, "Payments Team", "payments", user, clusters[0])
	app := &Application{Name: "shop"}
	if err := store.CreateApplication(ctx, app); err != nil {
		t.Fatal(err)
	}
	var targets []ApplicationTarget
	for _, cluster := range clusters {
		targets = append(targets,
			ApplicationTarget{ClusterID: cluster.ID, Namespace: "data", Kind: TargetHelmRelease, Value: "shop"},
			ApplicationTarget{ClusterID: cluster.ID, Namespace: "data", Kind: TargetObject, Value: "Service/shop"})
	}
	if err := store.SetApplicationTargets(ctx, app.ID, targets); err != nil {
		t.Fatal(err)
	}
	for _, cluster := range clusters {
		for _, row := range []ApplicationAccess{{UserID: &user.ID}, {GroupID: &group.ID}} {
			row.ApplicationID, row.ClusterID, row.Level = app.ID, cluster.ID, ApplicationLevelViewer
			if _, err := store.SetApplicationAccess(ctx, &row); err != nil {
				t.Fatal(err)
			}
		}
	}

	name, err := store.DeleteCluster(ctx, clusters[0].ID)
	if err != nil || name != clusters[0].Name {
		t.Fatalf("deleted %q, %v; want %q", name, err, clusters[0].Name)
	}
	left, err := store.ApplicationByID(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(left.Targets) != 2 || left.Targets[0].ClusterID != clusters[1].ID || left.Targets[1].ClusterID != clusters[1].ID {
		t.Errorf("targets left: %+v", left.Targets)
	}
	rows, err := store.ApplicationAccessList(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ClusterID != clusters[1].ID || rows[1].ClusterID != clusters[1].ID {
		t.Errorf("access left: %+v", rows)
	}
	if _, err := store.DeleteCluster(ctx, clusters[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted twice: %v", err)
	}
}

// The other ways an application's last target on a cluster goes: moved to another
// cluster, all of them at once, and while somebody is being given access. What
// ended has not come back when the cluster is used again, for a group either.
func TestNoAccessOutlivesItsTargetsPostgres(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	user, clusters := seedTeam(t, gdb)
	group := &Group{Name: "support"}
	if err := gdb.Create(group).Error; err != nil {
		t.Fatal(err)
	}
	app, bystander := &Application{Name: "shop"}, &Application{Name: "pay"}
	for _, one := range []*Application{app, bystander} {
		if err := store.CreateApplication(ctx, one); err != nil {
			t.Fatal(err)
		}
	}
	on := func(at int, value string) ApplicationTarget {
		return ApplicationTarget{ClusterID: clusters[at].ID, Namespace: "data", Kind: TargetHelmRelease, Value: value}
	}
	set := func(id uint, targets ...ApplicationTarget) []ApplicationAccess {
		t.Helper()
		ended, err := store.ReplaceApplicationTargets(ctx, id, targets)
		if err != nil {
			t.Fatal(err)
		}
		return ended
	}
	give := func(id uint, at int) {
		t.Helper()
		ended := time.Now().Add(-time.Hour)
		for _, access := range []ApplicationAccess{{UserID: &user.ID}, {GroupID: &group.ID, ExpiresAt: &ended}} {
			access.ApplicationID, access.ClusterID, access.Level = id, clusters[at].ID, ApplicationLevelViewer
			if _, err := store.SetApplicationAccess(ctx, &access); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows := func(id uint) int {
		t.Helper()
		all, err := store.ApplicationAccessList(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return len(all)
	}
	set(bystander.ID, on(0, "pay"))
	give(bystander.ID, 0)

	set(app.ID, on(0, "shop"))
	give(app.ID, 0)
	if ended := set(app.ID, on(1, "shop")); len(ended) != 2 || rows(app.ID) != 0 {
		t.Errorf("moved to another cluster: %d ended, %d left", len(ended), rows(app.ID))
	}
	set(app.ID, on(0, "shop"), on(1, "shop"))
	if rows(app.ID) != 0 {
		t.Error("access came back with the cluster")
	}
	give(app.ID, 0)
	give(app.ID, 1)
	if ended := set(app.ID); len(ended) != 4 || rows(app.ID) != 0 {
		t.Errorf("all targets taken out: %d ended, %d left", len(ended), rows(app.ID))
	}
	// Refused for a release of the other application, nothing changes.
	set(app.ID, on(0, "shop"))
	give(app.ID, 0)
	var owned *TargetOwnedError
	if _, err := store.ReplaceApplicationTargets(ctx, app.ID, []ApplicationTarget{on(0, "pay")}); !errors.As(err, &owned) || rows(app.ID) != 2 {
		t.Errorf("a refused change: %v, %d left", err, rows(app.ID))
	}
	for range 20 {
		set(app.ID, on(0, "shop"))
		var both sync.WaitGroup
		both.Add(2)
		go func() { defer both.Done(); _, _ = store.ReplaceApplicationTargets(ctx, app.ID, nil) }()
		go func() {
			defer both.Done()
			_, err := store.SetApplicationAccess(ctx, &ApplicationAccess{ApplicationID: app.ID, ClusterID: clusters[0].ID,
				UserID: &user.ID, Level: ApplicationLevelLogs})
			if err != nil && !errors.Is(err, ErrNoTargetOnCluster) {
				t.Errorf("giving access meanwhile: %v", err)
			}
		}()
		both.Wait()
		if left := rows(app.ID); left != 0 {
			t.Fatalf("%d rows given while the last target went", left)
		}
	}
	// Deleted, and made again under the same name.
	set(app.ID, on(0, "shop"))
	give(app.ID, 0)
	if err := store.DeleteApplication(ctx, app.ID); err != nil {
		t.Fatal(err)
	}
	again := &Application{Name: "shop"}
	if err := store.CreateApplication(ctx, again); err != nil {
		t.Fatal(err)
	}
	set(again.ID, on(0, "shop"))
	if rows(again.ID) != 0 || rows(app.ID) != 0 {
		t.Error("access outlived its application")
	}
	if held, _ := store.ApplicationGrants(ctx, user.ID, clusters[0].ID); len(held) != 1 || held[0].ApplicationID != bystander.ID {
		t.Errorf("she holds %+v", held)
	}
	if rows(bystander.ID) != 2 {
		t.Errorf("the other application has %d rows", rows(bystander.ID))
	}
}
