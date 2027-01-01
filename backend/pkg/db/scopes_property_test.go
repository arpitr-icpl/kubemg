package db

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"
)

// Random grants checked against a second, deliberately plain statement of the
// rules, so that a mistake in At or in the summary is not repeated in the test.

var (
	randomRoles  = []string{K8sRoleView, K8sRoleEdit, K8sRoleClusterAdmin}
	randomPlaces = []string{"a", "b", "c", "d"}
	askedPlaces  = []string{"", "a", "b", "c", "d", "elsewhere", "a,b", "A", " a"}
)

func strength(role string) int { return slices.Index(randomRoles, role) + 1 }

// randomGrants is one to five live grants, about a third of them cluster-wide.
func randomGrants(r *rand.Rand, now time.Time) []UserClusterAccess {
	grants := make([]UserClusterAccess, 0, 5)
	for i := range 1 + r.IntN(5) {
		role, names := randomRoles[r.IntN(3)], ""
		if r.IntN(3) > 0 {
			held := []string{}
			for _, place := range randomPlaces {
				if r.IntN(2) == 0 {
					held = append(held, place)
				}
			}
			r.Shuffle(len(held), func(i, j int) { held[i], held[j] = held[j], held[i] })
			names = JoinNamespaces(held)
		}
		if r.IntN(2) == 0 {
			grants = append(grants, InheritedAccess(1, GroupClusterAccess{ClusterID: 1, K8sRole: role, Namespaces: names},
				"team-"+string(rune('a'+i))))
			continue
		}
		grant := UserClusterAccess{UserID: 1, ClusterID: 1, K8sRole: role, Namespaces: names, Source: GrantSourceLocal}
		if r.IntN(3) == 0 {
			end := now.Add(time.Duration(1+r.IntN(5)) * time.Hour)
			grant.Source, grant.ExpiresAt = GrantSourceJIT, &end
		}
		grants = append(grants, grant)
	}
	return grants
}

func mergeAll(grants []UserClusterAccess) UserClusterAccess {
	access := grants[0]
	for _, grant := range grants[1:] {
		access = MergeAccess(access, grant)
	}
	return access
}

// plainAnswer is the role and teams held in one place, worked out grant by grant.
func plainAnswer(grants []UserClusterAccess, place string) (role string, teams []string) {
	for _, grant := range grants {
		names := grant.NamespaceList()
		if len(names) > 0 && (place == "" || !slices.Contains(names, place)) {
			continue
		}
		if strength(grant.K8sRole) > strength(role) {
			role = grant.K8sRole
		}
		teams = append(teams, grant.TeamGroups...)
	}
	slices.Sort(teams)
	return role, slices.Compact(teams)
}

func TestRandomGrantsAnswerAsThePlainRuleDoes(t *testing.T) {
	r := rand.New(rand.NewPCG(20261226, 1))
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for range 5000 {
		grants := randomGrants(r, now)
		access := mergeAll(grants)

		for _, place := range askedPlaces {
			role, teams := plainAnswer(grants, place)
			here, ok := access.At(place)
			if ok != (role != "") || here.K8sRole != role || !slices.Equal(here.TeamGroups, teams) {
				t.Fatalf("%+v\nat %q: %v %q %v, want %q %v", grants, place, ok, here.K8sRole, here.TeamGroups, role, teams)
			}
		}

		// The summary holds everywhere it names, for the role and for each team.
		covered := access.NamespaceList()
		if len(covered) == 0 {
			covered = askedPlaces
		}
		for _, place := range covered {
			role, teams := plainAnswer(grants, place)
			if strength(access.K8sRole) > strength(role) {
				t.Fatalf("%+v\nthe summary says %q, and %q holds %q", grants, access.K8sRole, place, role)
			}
			for _, team := range access.TeamGroups {
				if !slices.Contains(teams, team) {
					t.Fatalf("%+v\nthe summary names %q, which %q does not hold", grants, team, place)
				}
			}
		}

		// Any other order, and any other way of pairing them up, is the same access.
		shuffled := slices.Clone(grants)
		r.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		other := mergeAll(shuffled)
		if split := 1 + r.IntN(len(shuffled)); split < len(shuffled) {
			other = MergeAccess(mergeAll(shuffled[:split]), mergeAll(shuffled[split:]))
		}
		if other.ScopesKey() != access.ScopesKey() {
			t.Fatalf("%+v\nread as %+v\nthe keys differ", grants, shuffled)
		}
		for _, place := range askedPlaces {
			x, _ := access.At(place)
			y, _ := other.At(place)
			if !reflect.DeepEqual(x, y) {
				t.Fatalf("%+v\nread as %+v\nat %q: %+v, then %+v", grants, shuffled, place, x, y)
			}
		}
		if !reflect.DeepEqual(access.MergeImpact(), other.MergeImpact()) {
			t.Fatalf("%+v\nmerge impact depends on the order", grants)
		}
	}
}

// The list an administrator reads after the upgrade names exactly the places
// where the role that used to be sent was stronger than the one sent now.
func TestRandomMergeImpactIsTheDifferenceFromTheOldJoin(t *testing.T) {
	r := rand.New(rand.NewPCG(20261226, 2))
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	for range 5000 {
		grants := randomGrants(r, now)
		listed := map[string]RoleChange{}
		for _, change := range mergeAll(grants).MergeImpact() {
			listed[change.Namespace] = change
		}

		joined, wide := "", false
		for _, grant := range grants {
			if strength(grant.K8sRole) > strength(joined) {
				joined = grant.K8sRole
			}
			wide = wide || grant.Namespaces == ""
		}
		for _, place := range append([]string{""}, randomPlaces...) {
			role, _ := plainAnswer(grants, place)
			named := slices.ContainsFunc(grants, func(g UserClusterAccess) bool {
				return slices.Contains(g.NamespaceList(), place)
			})
			change, isListed := listed[place]
			if isListed && (change.Before != joined || change.After != role) {
				t.Fatalf("%+v\n%q is listed as %+v, want %q to %q", grants, place, change, joined, role)
			}
			// A place no grant names is covered by the "" row, not one of its own.
			want := strength(joined) > strength(role) && ((place == "" && wide) || (place != "" && named))
			if isListed != want {
				t.Fatalf("%+v\n%q listed: %v, want %v", grants, place, isListed, want)
			}
		}
	}
}

// Read-only mode or a read-only credential leaves nothing above view anywhere,
// and an elevation that has run out leaves nothing at all.
func TestRandomGrantsUnderReadOnlyAndAfterTheirEnd(t *testing.T) {
	r := rand.New(rand.NewPCG(20261226, 3))
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cluster := &Cluster{ID: 1, Environment: EnvProd}
	inMode := &User{ID: 1, SystemRole: SystemRoleUser, ReadOnlyScope: ReadOnlyScopeAll}
	free := &User{ID: 1, SystemRole: SystemRoleUser}
	for range 5000 {
		grants := randomGrants(r, now)
		held := map[uint]UserClusterAccess{1: mergeAll(grants)}

		for name, lower := range map[string]func() (UserClusterAccess, bool){
			"mode":       func() (UserClusterAccess, bool) { return EffectiveGrant(inMode, cluster, held, false, now) },
			"credential": func() (UserClusterAccess, bool) { return EffectiveGrant(free, cluster, held, true, now) },
		} {
			access, ok := lower()
			if !ok {
				t.Fatalf("%s: %+v\nno access at all", name, grants)
			}
			for _, place := range askedPlaces {
				before, _ := plainAnswer(grants, place)
				here, ok := access.At(place)
				if ok != (before != "") {
					t.Fatalf("%s: %+v\nat %q: held %v, was %q", name, grants, place, ok, before)
				}
				if ok && (here.K8sRole != K8sRoleView || here.ReadOnly == nil || !here.ReadOnly.TeamsWithheld ||
					here.HeldRole() != before) {
					t.Fatalf("%s: %+v\nat %q: %+v", name, grants, place, here)
				}
				// Nodes and storage are only for who held cluster-admin over them.
				wide, _ := plainAnswer(grants, "")
				if here.ReadsClusterScope() && wide != K8sRoleClusterAdmin {
					t.Fatalf("%s: %+v\nat %q the cluster's own objects may be read", name, grants, place)
				}
			}
		}

		later := now.Add(time.Duration(r.IntN(7)) * time.Hour)
		left := slices.DeleteFunc(slices.Clone(grants), func(g UserClusterAccess) bool {
			return g.ExpiresAt != nil && !g.ExpiresAt.After(later)
		})
		access, ok := EffectiveGrant(free, cluster, held, false, later)
		if ok != (len(left) > 0) {
			t.Fatalf("%+v\nat %s: held %v, want %v", grants, later, ok, len(left) > 0)
		}
		for _, place := range askedPlaces {
			role, teams := plainAnswer(left, place)
			here, _ := access.At(place)
			if here.K8sRole != role || !slices.Equal(here.TeamGroups, teams) {
				t.Fatalf("%+v\n%s, at %q: %q %v, want %q %v", grants, later, place, here.K8sRole, here.TeamGroups, role, teams)
			}
		}
	}
}
