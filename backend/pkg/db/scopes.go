package db

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

/*
 * One person can hold several grants on one cluster: a standing one, one from
 * the directory, one through each group, a live elevation. Each counts only
 * where it was given. `view` on the cluster and `edit` in one namespace is
 * `edit` in that namespace and `view` everywhere else, never `edit` everywhere.
 *
 * So the grants are kept apart, as scopes, and At answers for one place. The
 * role and namespaces on UserClusterAccess itself are a summary for code that
 * has no place to ask about. The summary may say less than a person holds
 * somewhere and never more.
 */

// GrantSourceGroup is the source of a scope inherited through a group. It is
// never stored: a group's grant is in a table of its own.
const GrantSourceGroup = "group"

// AccessScope is one live grant inside a UserClusterAccess, unjoined.
type AccessScope struct {
	K8sRole string
	// Namespaces is stored the way a grant's is. Empty means the whole cluster.
	Namespaces string
	Source     string
	// TeamGroups is the group this grant came through. It is asserted only where
	// this scope covers the call.
	TeamGroups []string
	ExpiresAt  *time.Time
	// ReadOnly is set once EffectiveGrant has lowered this scope.
	ReadOnly *ReadOnlyLimit
}

// NamespaceList splits the scope's namespaces. Empty means the whole cluster.
func (s AccessScope) NamespaceList() []string { return splitNamespaces(s.Namespaces) }

func (s AccessScope) clusterWide() bool { return len(s.NamespaceList()) == 0 }

// covers reports whether the scope reaches a namespace. No namespace is a call
// on the cluster itself, which only a cluster-wide scope reaches.
func (s AccessScope) covers(namespace string) bool {
	names := s.NamespaceList()
	return len(names) == 0 || (namespace != "" && slices.Contains(names, namespace))
}

func (s AccessScope) heldRole() string {
	if s.ReadOnly != nil {
		return s.ReadOnly.HeldRole
	}
	return s.K8sRole
}

// key names everything about a scope that can change an answer. It orders
// scopes, so the order grants were read in never shows.
func (s AccessScope) key() string {
	names, teams := s.NamespaceList(), slices.Clone(s.TeamGroups)
	slices.Sort(names)
	slices.Sort(teams)
	expires := ""
	if s.ExpiresAt != nil {
		expires = s.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%q %q %q %q %q %q", s.K8sRole, s.heldRole(), names, s.Source, teams, expires)
}

// compareRoles orders two roles by privilege. An empty role is asserted to the
// cluster as view, so it ranks as view. Roles of one rank fall back to their
// names, so that the answer is the same whichever was read first.
func compareRoles(a, b string) int {
	rank := func(role string) int {
		if role == "" {
			role = K8sRoleView
		}
		return k8sRoleRank(role)
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a, b))
}

// ScopeList is the live grants behind this access. One that was never joined
// with another is its own only scope.
func (a UserClusterAccess) ScopeList() []AccessScope {
	if len(a.Scopes) > 0 {
		return a.Scopes
	}
	return []AccessScope{{
		K8sRole:    a.K8sRole,
		Namespaces: a.Namespaces,
		Source:     a.Source,
		TeamGroups: a.TeamGroups,
		ExpiresAt:  a.ExpiresAt,
		ReadOnly:   a.ReadOnly,
	}}
}

// ScopesKey is a string that differs whenever the scopes do.
func (a UserClusterAccess) ScopesKey() string {
	keys := make([]string, 0, len(a.ScopeList()))
	for _, scope := range a.ScopeList() {
		keys = append(keys, scope.key())
	}
	slices.Sort(keys)
	return strings.Join(keys, "\n")
}

// At is the grant for one place: the strongest role among the scopes covering a
// namespace, with the team groups of those scopes and no others. An empty
// namespace is the cluster itself, where only cluster-wide scopes count.
//
// False means no scope covers the place, and the caller must refuse: the access
// returned beside it is empty.
//
// The result answers for that place only. Its scopes are cut down to the
// namespace, so asking it about another one is refused.
func (a UserClusterAccess) At(namespace string) (UserClusterAccess, bool) {
	covering := []AccessScope{}
	for _, scope := range a.ScopeList() {
		if scope.covers(namespace) {
			covering = append(covering, scope)
		}
	}
	if len(covering) == 0 {
		return UserClusterAccess{}, false
	}

	// Compared by the role held before any read-only limit: the limit makes them
	// all view, and what a lowered grant may still see depends on what it was. A
	// cluster-wide scope wins a tie, for the same question.
	best := covering[0]
	for _, scope := range covering[1:] {
		order := compareRoles(scope.heldRole(), best.heldRole())
		if order > 0 || (order == 0 && scope.clusterWide() && !best.clusterWide()) {
			best = scope
		}
	}

	out := a
	out.K8sRole, out.ReadOnly = best.K8sRole, best.ReadOnly
	out.Namespaces = namespace
	if best.clusterWide() {
		out.Namespaces = ""
	}
	out.TeamGroups = nil
	holding := []AccessScope{}
	for i := range covering {
		out.TeamGroups = mergeTeamGroups(out.TeamGroups, covering[i].TeamGroups)
		if covering[i].heldRole() == best.heldRole() {
			holding = append(holding, covering[i])
		}
		covering[i].Namespaces = namespace
	}
	out.ExpiresAt = lastExpiry(holding)
	out.Scopes = covering
	return out, true
}

// lastExpiry is when the last of several scopes ends, or nil when one never does.
func lastExpiry(scopes []AccessScope) *time.Time {
	var last *time.Time
	for _, scope := range scopes {
		if scope.ExpiresAt == nil {
			return nil
		}
		if last == nil || scope.ExpiresAt.After(*last) {
			last = scope.ExpiresAt
		}
	}
	return last
}

// withScopes rebuilds an access from its live grants, summary included.
//
// With a cluster-wide scope the summary is that scope's: the strongest
// cluster-wide role, no namespaces. Without one it is every namespace held and
// the weakest role held in any of them, so it is true in all of them. A lone
// grant is its own summary, unchanged.
func (a UserClusterAccess) withScopes(scopes []AccessScope) UserClusterAccess {
	scopes = slices.Clone(scopes)
	slices.SortFunc(scopes, func(x, y AccessScope) int { return cmp.Compare(x.key(), y.key()) })
	out := a
	out.Scopes = scopes

	wide := []AccessScope{}
	for _, scope := range scopes {
		if scope.clusterWide() {
			wide = append(wide, scope)
		}
	}
	if len(wide) > 0 {
		out, _ = out.At("")
		out.ExpiresAt = lastExpiry(wide)
		out.Scopes = scopes
		return out
	}

	weakest := scopes[0]
	names := []string{}
	for _, scope := range scopes {
		names = append(names, scope.NamespaceList()...)
		if compareRoles(scope.heldRole(), weakest.heldRole()) < 0 {
			weakest = scope
		}
	}
	out.K8sRole, out.ReadOnly = weakest.K8sRole, weakest.ReadOnly
	out.ExpiresAt = lastExpiry(scopes)
	if len(scopes) == 1 {
		// The stored order is kept: the first namespace is the default one.
		out.Namespaces, out.TeamGroups = weakest.Namespaces, weakest.TeamGroups
		return out
	}
	slices.Sort(names)
	names = slices.Compact(names)
	out.Namespaces = JoinNamespaces(names)
	out.TeamGroups = teamsEverywhere(scopes, names)
	return out
}

// teamsEverywhere is the team groups whose own grants cover every one of these
// namespaces, which are the only ones a summary may name.
func teamsEverywhere(scopes []AccessScope, names []string) []string {
	var out []string
	for i, name := range names {
		var here []string
		for _, scope := range scopes {
			if scope.covers(name) {
				here = mergeTeamGroups(here, scope.TeamGroups)
			}
		}
		if i == 0 {
			out = here
			continue
		}
		out = slices.DeleteFunc(out, func(team string) bool { return !slices.Contains(here, team) })
	}
	return out
}

// MergeAccess puts two grants for one cluster side by side. Neither widens the
// other: At answers for a place, and the fields of the result are the summary
// described on withScopes. The order the grants are merged in changes nothing.
func MergeAccess(a, b UserClusterAccess) UserClusterAccess {
	base := a
	if a.ID != b.ID {
		base.ID = 0
	}
	if a.Source != b.Source {
		base.Source = ""
	}
	return base.withScopes(slices.Concat(a.ScopeList(), b.ScopeList()))
}

// InheritedAccess is a group's grant as one of its members holds it. The team is
// the group's Kubernetes name; it stays on this grant's scope, so it is asserted
// only on this cluster and only where the grant reaches. A group with no name is
// asserted nowhere, and its grant still counts.
func InheritedAccess(userID uint, grant GroupClusterAccess, team string) UserClusterAccess {
	out := UserClusterAccess{
		UserID:     userID,
		ClusterID:  grant.ClusterID,
		K8sRole:    grant.K8sRole,
		Namespaces: grant.Namespaces,
	}
	if team != "" {
		out.TeamGroups = []string{team}
	}
	scope := out.ScopeList()[0]
	scope.Source = GrantSourceGroup
	out.Scopes = []AccessScope{scope}
	return out
}

// RoleChange is one place where a person's role is weaker than it was when the
// grants on a cluster were joined into one.
type RoleChange struct {
	// Namespace is empty for every namespace not named by a grant.
	Namespace string
	Before    string
	// After is empty for no access.
	After string
}

// MergeImpact lists where this access is weaker than it was before each grant
// was held to its own scope. Every place used to get the strongest role of any
// grant. Cluster-wide comes first, then the namespaces by name.
func (a UserClusterAccess) MergeImpact() []RoleChange {
	before, wide, names := "", false, []string{}
	for i, scope := range a.ScopeList() {
		if i == 0 || compareRoles(scope.K8sRole, before) > 0 {
			before = scope.K8sRole
		}
		wide = wide || scope.clusterWide()
		names = append(names, scope.NamespaceList()...)
	}
	slices.Sort(names)
	places := slices.Compact(names)
	if wide {
		// Without a cluster-wide grant there was no access outside the named
		// namespaces before either.
		places = append([]string{""}, places...)
	}

	out := []RoleChange{}
	for _, place := range places {
		here, ok := a.At(place)
		if ok && compareRoles(before, here.K8sRole) <= 0 {
			continue
		}
		out = append(out, RoleChange{Namespace: place, Before: before, After: here.K8sRole})
	}
	return out
}
