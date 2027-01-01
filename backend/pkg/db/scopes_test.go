package db

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

func scoped(role, namespaces string) UserClusterAccess {
	return UserClusterAccess{UserID: 7, ClusterID: 1, K8sRole: role, Namespaces: namespaces, Source: GrantSourceLocal}
}

func team(name, role, namespaces string) UserClusterAccess {
	return InheritedAccess(7, GroupClusterAccess{ClusterID: 1, K8sRole: role, Namespaces: namespaces}, name)
}

// orders is every order a few grants can be read in.
func orders(grants []UserClusterAccess) [][]UserClusterAccess {
	if len(grants) <= 1 {
		return [][]UserClusterAccess{slices.Clone(grants)}
	}
	var out [][]UserClusterAccess
	for i := range grants {
		rest := slices.Delete(slices.Clone(grants), i, i+1)
		for _, tail := range orders(rest) {
			out = append(out, append([]UserClusterAccess{grants[i]}, tail...))
		}
	}
	return out
}

func joined(grants []UserClusterAccess) UserClusterAccess {
	out := grants[0]
	for _, grant := range grants[1:] {
		out = MergeAccess(out, grant)
	}
	return out
}

const refusedHere = "refused"

func TestAtAnswersForOnePlaceWhateverTheOrder(t *testing.T) {
	soon := time.Now().Add(time.Hour)
	elevation := scoped(K8sRoleClusterAdmin, "a")
	elevation.Source, elevation.ExpiresAt = GrantSourceJIT, &soon

	cases := []struct {
		name   string
		grants []UserClusterAccess
		// roles is the role at a place; "" is the cluster itself.
		roles map[string]string
		// role and namespaces are the summary.
		role, namespaces string
		teams            map[string][]string
	}{
		{
			name:   "cluster-wide view and edit in one namespace",
			grants: []UserClusterAccess{scoped(K8sRoleView, ""), scoped(K8sRoleEdit, "a")},
			roles:  map[string]string{"": K8sRoleView, "a": K8sRoleEdit, "b": K8sRoleView},
			role:   K8sRoleView,
		},
		{
			name:   "edit in one namespace and view in another",
			grants: []UserClusterAccess{scoped(K8sRoleEdit, "a"), scoped(K8sRoleView, "b")},
			roles:  map[string]string{"": refusedHere, "a": K8sRoleEdit, "b": K8sRoleView, "c": refusedHere},
			role:   K8sRoleView, namespaces: "a,b",
		},
		{
			name:   "cluster-wide edit and view in one namespace",
			grants: []UserClusterAccess{scoped(K8sRoleEdit, ""), scoped(K8sRoleView, "a")},
			roles:  map[string]string{"": K8sRoleEdit, "a": K8sRoleEdit, "b": K8sRoleEdit},
			role:   K8sRoleEdit,
		},
		{
			name:   "an elevation over a standing grant and another scope",
			grants: []UserClusterAccess{scoped(K8sRoleView, ""), elevation, scoped(K8sRoleEdit, "a,b")},
			roles:  map[string]string{"": K8sRoleView, "a": K8sRoleClusterAdmin, "b": K8sRoleEdit, "c": K8sRoleView},
			role:   K8sRoleView,
		},
		{
			name: "teams stay where their own grants are",
			grants: []UserClusterAccess{
				team("payments", K8sRoleEdit, "a"), team("sre", K8sRoleView, ""), team("ops", K8sRoleView, "a,b"),
			},
			roles: map[string]string{"": K8sRoleView, "a": K8sRoleEdit, "b": K8sRoleView, "c": K8sRoleView},
			role:  K8sRoleView,
			teams: map[string][]string{"": {"sre"}, "a": {"ops", "payments", "sre"}, "b": {"ops", "sre"}, "c": {"sre"}},
		},
		{
			name:   "roles this build does not know are ordered too",
			grants: []UserClusterAccess{scoped("alpha", "a"), scoped("beta", "a"), scoped("", "a")},
			roles:  map[string]string{"a": "", "b": refusedHere},
			role:   "alpha", namespaces: "a",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var first UserClusterAccess
			for i, order := range orders(tc.grants) {
				access := joined(order)
				if i == 0 {
					first = access
				} else if !reflect.DeepEqual(access, first) {
					t.Fatalf("order %d gives another answer:\n%+v\n%+v", i, access, first)
				}
				if access.K8sRole != tc.role || access.Namespaces != tc.namespaces {
					t.Fatalf("summary = %q in %q, want %q in %q", access.K8sRole, access.Namespaces, tc.role, tc.namespaces)
				}
				for place, want := range tc.roles {
					here, ok := access.At(place)
					if !ok {
						here.K8sRole = refusedHere
					}
					if here.K8sRole != want {
						t.Fatalf("role at %q = %q, want %q", place, here.K8sRole, want)
					}
					if tc.teams != nil && !slices.Equal(here.TeamGroups, tc.teams[place]) {
						t.Fatalf("teams at %q = %v, want %v", place, here.TeamGroups, tc.teams[place])
					}
				}
			}
		})
	}
}

// The answer for one namespace cannot be reused for another.
func TestAtIsGoodForItsOwnPlaceOnly(t *testing.T) {
	access := MergeAccess(scoped(K8sRoleView, ""), scoped(K8sRoleEdit, "a"))
	here, _ := access.At("a")
	if again, ok := here.At("a"); !ok || again.K8sRole != K8sRoleEdit {
		t.Fatalf("asked again for a: %+v, %v", again, ok)
	}
	for _, place := range []string{"", "b"} {
		if got, ok := here.At(place); ok {
			t.Fatalf("the answer for a was accepted at %q as %q", place, got.K8sRole)
		}
	}
}

func TestOneGrantIsItsOwnSummary(t *testing.T) {
	user, cluster := &User{ID: 7, SystemRole: SystemRoleUser}, &Cluster{ID: 1}
	for _, grant := range []UserClusterAccess{
		scoped(K8sRoleEdit, "zeta,alpha"), scoped(K8sRoleClusterAdmin, ""), team("payments", K8sRoleView, "b,a"),
	} {
		got, ok := EffectiveGrant(user, cluster, map[uint]UserClusterAccess{1: grant}, false, time.Now())
		if !ok || got.K8sRole != grant.K8sRole || got.Namespaces != grant.Namespaces ||
			!slices.Equal(got.TeamGroups, grant.TeamGroups) || got.ReadOnly != nil {
			t.Fatalf("got %+v, want the grant unchanged: %+v", got, grant)
		}
	}
}

// The summary's teams are asserted wherever the summary is used, so a team held
// in one namespace of two is not among them.
func TestSummaryNamesOnlyTeamsHeldEverywhere(t *testing.T) {
	access := joined([]UserClusterAccess{team("payments", K8sRoleView, "a"), team("ops", K8sRoleView, "a,b"), scoped(K8sRoleEdit, "b")})
	if !slices.Equal(access.TeamGroups, []string{"ops"}) {
		t.Fatalf("teams = %v, want ops alone", access.TeamGroups)
	}
}

func TestEffectiveGrantDropsAnExpiredScope(t *testing.T) {
	now := time.Now()
	end := now.Add(time.Minute)
	elevation := scoped(K8sRoleEdit, "a")
	elevation.Source, elevation.ExpiresAt = GrantSourceJIT, &end
	user, cluster := &User{ID: 7, SystemRole: SystemRoleUser}, &Cluster{ID: 1}
	grants := map[uint]UserClusterAccess{1: MergeAccess(scoped(K8sRoleView, ""), elevation)}

	role := func(at time.Time) string {
		access, _ := EffectiveGrant(user, cluster, grants, false, at)
		here, _ := access.At("a")
		return here.K8sRole
	}
	if got := role(now); got != K8sRoleEdit {
		t.Fatalf("role during the elevation = %q", got)
	}
	if got := role(end); got != K8sRoleView {
		t.Fatalf("role at the elevation's end = %q, want view", got)
	}
	only := map[uint]UserClusterAccess{1: elevation}
	if got, ok := EffectiveGrant(user, cluster, only, false, end); ok {
		t.Fatalf("an elevation alone outlived its end: %+v", got)
	}
}

func TestReadOnlyLowersEveryScope(t *testing.T) {
	user := &User{ID: 7, SystemRole: SystemRoleUser}
	cluster := &Cluster{ID: 1, Environment: EnvProd}
	grants := map[uint]UserClusterAccess{1: joined([]UserClusterAccess{
		scoped(K8sRoleView, ""), scoped(K8sRoleClusterAdmin, "a"), team("payments", K8sRoleEdit, "b")})}

	check := func(name string, credential bool) {
		access, _ := EffectiveGrant(user, cluster, grants, credential, time.Now())
		for _, scope := range access.ScopeList() {
			if scope.K8sRole != K8sRoleView || scope.ReadOnly == nil {
				t.Fatalf("%s: scope %+v was not lowered", name, scope)
			}
		}
		for _, place := range []string{"", "a", "b", "c"} {
			here, ok := access.At(place)
			if !ok || here.K8sRole != K8sRoleView || here.ReadOnly == nil || !here.ReadOnly.TeamsWithheld {
				t.Fatalf("%s: at %q = %+v", name, place, here)
			}
			// cluster-admin in one namespace never showed nodes, and being
			// lowered from it must not start to.
			if here.ReadsClusterScope() {
				t.Fatalf("%s: at %q the limit gave access to the cluster's nodes", name, place)
			}
		}
		if here, _ := access.At("a"); here.HeldRole() != K8sRoleClusterAdmin {
			t.Fatalf("%s: held role at a = %q", name, here.HeldRole())
		}
	}
	check("credential", true)
	user.ReadOnlyScope = ReadOnlyScopeAll
	check("mode", false)
}

func TestScopesKey(t *testing.T) {
	soon, later := time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
	until := func(end *time.Time) UserClusterAccess {
		grant := scoped(K8sRoleEdit, "a")
		grant.ExpiresAt = end
		return grant
	}
	view := scoped(K8sRoleView, "")
	seen := map[string]int{}
	for i, access := range []UserClusterAccess{
		view, scoped(K8sRoleEdit, ""), scoped(K8sRoleView, "a"),
		MergeAccess(view, scoped(K8sRoleEdit, "a")), MergeAccess(view, scoped(K8sRoleEdit, "b")),
		MergeAccess(view, until(&soon)), MergeAccess(view, until(&later)),
		MergeAccess(view, team("payments", K8sRoleEdit, "a")), MergeAccess(view, team("ops", K8sRoleEdit, "a")),
	} {
		if other, taken := seen[access.ScopesKey()]; taken {
			t.Fatalf("accesses %d and %d share a key", i, other)
		}
		seen[access.ScopesKey()] = i
	}
	if MergeAccess(view, until(&soon)).ScopesKey() != MergeAccess(until(&soon), view).ScopesKey() {
		t.Fatal("the key depends on the order the grants were read in")
	}
}

func TestMergeImpact(t *testing.T) {
	cases := []struct {
		name   string
		grants []UserClusterAccess
		want   []RoleChange
	}{
		{"one grant", []UserClusterAccess{scoped(K8sRoleEdit, "a")}, []RoleChange{}},
		{"cluster-wide view, edit in a", []UserClusterAccess{scoped(K8sRoleView, ""), scoped(K8sRoleEdit, "a")},
			[]RoleChange{{"", K8sRoleEdit, K8sRoleView}}},
		{"cluster-wide edit, view in a", []UserClusterAccess{scoped(K8sRoleEdit, ""), scoped(K8sRoleView, "a")}, []RoleChange{}},
		// c was refused before and is refused now, so it is not a change.
		{"edit in a, view in b", []UserClusterAccess{scoped(K8sRoleEdit, "a"), scoped(K8sRoleView, "b")},
			[]RoleChange{{"b", K8sRoleEdit, K8sRoleView}}},
		{"three roles", []UserClusterAccess{scoped(K8sRoleView, ""), scoped(K8sRoleEdit, "b"), scoped(K8sRoleClusterAdmin, "a")},
			[]RoleChange{{"", K8sRoleClusterAdmin, K8sRoleView}, {"b", K8sRoleClusterAdmin, K8sRoleEdit}}},
	}
	for _, tc := range cases {
		for _, order := range orders(tc.grants) {
			if got := joined(order).MergeImpact(); !slices.Equal(got, tc.want) {
				t.Fatalf("%s: %+v, want %+v", tc.name, got, tc.want)
			}
		}
	}
}

// Two directory rules still end up in one stored row. Nothing about how grants
// are stored changed.
func TestJoinDerivedKeepsTheStoredShape(t *testing.T) {
	got := joinDerived(scoped(K8sRoleView, "a"), scoped(K8sRoleEdit, "b"))
	if got.K8sRole != K8sRoleEdit || got.Namespaces != "a,b" || got.Scopes != nil {
		t.Fatalf("joined rules = %+v", got)
	}
	if got := joinDerived(scoped(K8sRoleEdit, "b"), scoped(K8sRoleView, "")); got.K8sRole != K8sRoleEdit || got.Namespaces != "" {
		t.Fatalf("joined rules = %+v", got)
	}
}
