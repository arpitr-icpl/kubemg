package db

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestTargetCheck(t *testing.T) {
	for value, ok := range map[ApplicationTarget]bool{
		{ClusterID: 1, Namespace: "data", Kind: TargetHelmRelease, Value: "shop"}:                       true,
		{ClusterID: 1, Namespace: "data", Kind: TargetObject, Value: "Service/shop"}:                    true,
		{ClusterID: 1, Namespace: "data", Kind: TargetObject, Value: "Kafka.kafka.strimzi.io/shop-bus"}: true,
		{ClusterID: 0, Namespace: "data", Kind: TargetHelmRelease, Value: "shop"}:                       false,
		{ClusterID: 1, Namespace: "", Kind: TargetHelmRelease, Value: "shop"}:                           false,
		{ClusterID: 1, Namespace: "data", Kind: TargetHelmRelease, Value: "Shop"}:                       false,
		{ClusterID: 1, Namespace: "data", Kind: TargetObject, Value: "Service./shop"}:                   false,
		{ClusterID: 1, Namespace: "data", Kind: TargetObject, Value: "Service/a/b"}:                     false,
		{ClusterID: 1, Namespace: "data", Kind: "selector", Value: "app=shop"}:                          false,
		{ClusterID: 1, Namespace: "", Kind: TargetLabel, Value: "app=shop"}:                             false,
		{ClusterID: 1, Namespace: "data", Kind: TargetLabel, Value: "app=shop"}:                         true,
		{ClusterID: 1, Namespace: "data", Kind: TargetLabel, Value: "app.kubernetes.io/part-of=shop"}:   true,
		{ClusterID: 1, Namespace: "data", Kind: TargetLabel, Value: "app="}:                             false,
		{ClusterID: 1, Namespace: "data", Kind: TargetLabel, Value: "app"}:                              false,
		{ClusterID: 1, Namespace: "data", Kind: TargetLabel, Value: "=shop"}:                            false,
		{ClusterID: 1, Namespace: "data", Kind: TargetLabel, Value: "app=sh*p"}:                         false,
		{ClusterID: 1, Namespace: "data", Kind: TargetLabel, Value: "app=shop,tier=web"}:                false,
		{ClusterID: 1, Namespace: "data", Kind: TargetLabel, Value: "app=a=b"}:                          false,
		{ClusterID: 1, Namespace: "data", Kind: TargetLabel, Value: "a/b/c=shop"}:                       false,
		{ClusterID: 1, Namespace: "data", Kind: TargetLabel, Value: "app=shop "}:                        false,
	} {
		if err := value.Check(); (err == nil) != ok {
			t.Errorf("%+v: %v", value, err)
		}
	}
	if got := ObjectTarget("Service", "", "x"); got != "Service/x" {
		t.Errorf("a core object is written %s", got)
	}
}

func TestJoinApplicationGrants(t *testing.T) {
	now := time.Now()
	soon, later, past := now.Add(time.Hour), now.Add(2*time.Hour), now.Add(-time.Hour)
	apps := []Application{{ID: 1, Name: "shop", Targets: []ApplicationTarget{{ClusterID: 7, Namespace: "data"}}}}
	row := func(cluster uint, level string, ends *time.Time) ApplicationAccess {
		return ApplicationAccess{ApplicationID: 1, ClusterID: cluster, Level: level, ExpiresAt: ends}
	}
	for name, tc := range map[string]struct {
		rows  []ApplicationAccess
		level string
		ends  *time.Time
	}{
		"nothing":                   {nil, "", nil},
		"ended":                     {[]ApplicationAccess{row(7, "logs", &past)}, "", nil},
		"no target there":           {[]ApplicationAccess{row(8, "logs", nil)}, "", nil},
		"a level nobody knows":      {[]ApplicationAccess{row(7, "admin", nil)}, "", nil},
		"the stronger wins":         {[]ApplicationAccess{row(7, "viewer", &soon), row(7, "logs", nil)}, "viewer", &soon},
		"the later end of a level":  {[]ApplicationAccess{row(7, "logs", &soon), row(7, "logs", &later)}, "logs", &later},
		"never ending beats an end": {[]ApplicationAccess{row(7, "logs", nil), row(7, "logs", &later)}, "logs", nil},
	} {
		grants := JoinApplicationGrants(apps, tc.rows, now)
		if tc.level == "" {
			if len(grants) != 0 {
				t.Errorf("%s: %+v", name, grants)
			}
			continue
		}
		if len(grants) != 1 || grants[0].Level != tc.level || (grants[0].ExpiresAt == nil) != (tc.ends == nil) ||
			(tc.ends != nil && !grants[0].ExpiresAt.Equal(*tc.ends)) {
			t.Errorf("%s: %+v", name, grants)
		}
	}
}

func TestAccessWithoutTargets(t *testing.T) {
	rows := []ApplicationAccess{{ID: 1, ClusterID: 7}, {ID: 2, ClusterID: 8}, {ID: 3, ClusterID: 7}}
	ended := AccessWithoutTargets(rows, []ApplicationTarget{{ClusterID: 8}, {ClusterID: 9}})
	if len(ended) != 2 || ended[0].ID != 1 || ended[1].ID != 3 {
		t.Errorf("ended: %+v", ended)
	}
	if ended = AccessWithoutTargets(rows, nil); len(ended) != 3 {
		t.Errorf("with no targets left: %+v", ended)
	}
}

// The rules only the database can keep. Skipped without one; see postgresStore.
func TestApplicationStorePostgres(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	user, clusters := seedTeam(t, gdb)
	group := Group{Name: "shop people", K8sName: "shop-people"}
	if err := gdb.Create(&group).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&UserGroup{UserID: user.ID, GroupID: group.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := Migrate(gdb); err != nil {
		t.Fatalf("a second migration: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	shop, pay := &Application{Name: "shop"}, &Application{Name: "pay"}
	must(store.CreateApplication(ctx, shop))
	must(store.CreateApplication(ctx, pay))
	if err := store.CreateApplication(ctx, &Application{Name: "shop"}); !errors.Is(err, ErrConflict) {
		t.Errorf("a second shop: %v", err)
	}
	if err := store.UpdateApplication(ctx, pay.ID, "shop", ""); !errors.Is(err, ErrConflict) {
		t.Errorf("renamed onto shop: %v", err)
	}
	first := ApplicationTarget{ClusterID: clusters[0].ID, Namespace: "data", Kind: TargetHelmRelease, Value: "shop"}
	second := first
	second.ClusterID = clusters[1].ID
	must(store.SetApplicationTargets(ctx, shop.ID, []ApplicationTarget{first}))
	kept, _ := store.ApplicationByID(ctx, shop.ID)
	must(store.SetApplicationTargets(ctx, shop.ID, []ApplicationTarget{first, second}))
	now, err := store.ApplicationByID(ctx, shop.ID)
	must(err)
	if len(now.Targets) != 2 || now.Targets[0].ID != kept.Targets[0].ID {
		t.Errorf("targets: %+v", now.Targets)
	}
	var owned *TargetOwnedError
	if err := store.SetApplicationTargets(ctx, pay.ID, []ApplicationTarget{second}); !errors.As(err, &owned) || owned.Application.Name != "shop" {
		t.Errorf("taking shop's target: %v", err)
	}

	give := func(row ApplicationAccess) *ApplicationAccess {
		t.Helper()
		before, err := store.SetApplicationAccess(ctx, &row)
		must(err)
		return before
	}
	give(ApplicationAccess{ApplicationID: shop.ID, ClusterID: clusters[0].ID, UserID: &user.ID, Level: "logs"})
	ends := time.Now().Add(time.Hour)
	if before := give(ApplicationAccess{ApplicationID: shop.ID, ClusterID: clusters[0].ID, UserID: &user.ID, Level: "viewer", ExpiresAt: &ends}); before == nil || before.Level != "logs" {
		t.Errorf("a repeat replaced %+v", before)
	}
	give(ApplicationAccess{ApplicationID: shop.ID, ClusterID: clusters[1].ID, GroupID: &group.ID, Level: "logs"})
	if _, err := store.SetApplicationAccess(ctx, &ApplicationAccess{ApplicationID: pay.ID, ClusterID: clusters[0].ID, UserID: &user.ID, Level: "logs"}); !errors.Is(err, ErrNoTargetOnCluster) {
		t.Errorf("access where pay has nothing: %v", err)
	}
	grants, err := store.ApplicationGrants(ctx, user.ID, 0)
	must(err)
	if len(grants) != 2 || grants[0].Level != "viewer" || grants[1].Level != "logs" {
		t.Errorf("grants: %+v", grants)
	}
	if one, _ := store.ApplicationGrants(ctx, user.ID, clusters[1].ID); len(one) != 1 {
		t.Errorf("on one cluster: %+v", one)
	}
	// The rule everything rests on: none of this is a grant on a cluster.
	if access, _ := store.AccessForUser(ctx, user.ID); len(access) != 0 {
		t.Errorf("application access became cluster access: %+v", access)
	}

	rows, _ := store.ApplicationAccessList(ctx, shop.ID)
	if gone, err := store.DeleteApplicationAccess(ctx, shop.ID, rows[0].ID); err != nil || gone.Level != "viewer" {
		t.Errorf("deleted %+v, %v", gone, err)
	}
	if _, err := store.DeleteApplicationAccess(ctx, pay.ID, rows[1].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another application's access: %v", err)
	}
	must(store.DeleteGroup(ctx, group.ID))
	if left, _ := store.ApplicationAccessList(ctx, shop.ID); len(left) != 0 {
		t.Errorf("a deleted group still holds %+v", left)
	}
	give(ApplicationAccess{ApplicationID: shop.ID, ClusterID: clusters[0].ID, UserID: &user.ID, Level: "logs"})
	must(store.DeleteUser(ctx, user.ID))
	_, err = store.DeleteCluster(ctx, clusters[1].ID)
	must(err)
	now, err = store.ApplicationByID(ctx, shop.ID)
	must(err)
	if now.AccessCount != 0 || len(now.Targets) != 1 {
		t.Errorf("after the user and a cluster went: %+v", now)
	}
	must(store.DeleteApplication(ctx, shop.ID))
	if err := store.DeleteApplication(ctx, shop.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted twice: %v", err)
	}
}

// A label target needs what the others have in the same place, read in the same
// call, and nothing else does.
func TestLabelRivalsPostgres(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	user, clusters := seedTeam(t, gdb)
	at := func(cluster int, namespace, kind, value string) ApplicationTarget {
		return ApplicationTarget{ClusterID: clusters[cluster].ID, Namespace: namespace, Kind: kind, Value: value}
	}
	ids := map[string]uint{}
	for name, targets := range map[string][]ApplicationTarget{
		"shop": {at(0, "data", TargetLabel, "app=shop"), at(1, "data", TargetHelmRelease, "shop")},
		"pay": {at(0, "data", TargetHelmRelease, "pay"), at(0, "data", TargetLabel, "team=pay"),
			at(0, "other", TargetHelmRelease, "pay"), at(1, "data", TargetHelmRelease, "pay")},
	} {
		app := &Application{Name: name}
		if err := store.CreateApplication(ctx, app); err != nil {
			t.Fatal(err)
		}
		if err := store.SetApplicationTargets(ctx, app.ID, targets); err != nil {
			t.Fatal(err)
		}
		ids[name] = app.ID
		for _, cluster := range clusters[:2] {
			if _, err := store.SetApplicationAccess(ctx, &ApplicationAccess{ApplicationID: app.ID, ClusterID: cluster.ID,
				UserID: &user.ID, Level: "logs"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	grants, err := store.ApplicationGrants(ctx, user.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, grant := range grants {
		if grant.Rivals == nil {
			t.Errorf("%s on %d was not looked up", grant.Name, grant.ClusterID)
		}
		for _, rival := range grant.Rivals {
			if rival.ApplicationID == grant.ApplicationID {
				t.Errorf("%s is its own rival", grant.Name)
			}
			key := grant.Name + " " + rival.Namespace
			got[key] = append(got[key], rival.Value)
		}
	}
	for _, values := range got {
		slices.Sort(values)
	}
	if len(got) != 2 || !slices.Equal(got["shop data"], []string{"pay", "team=pay"}) || !slices.Equal(got["pay data"], []string{"app=shop"}) {
		t.Errorf("rivals: %v", got)
	}
}
