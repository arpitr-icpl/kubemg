package api

import (
	"cmp"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

// scopeSourceAdmin is the source of an administrator's scope: cluster-admin on
// every cluster, from the account's role and from no grant.
const scopeSourceAdmin = "admin"

// scopeView is one live grant as the console draws it: a role and where it
// counts. Several on one cluster do not add up to a wider one.
type scopeView struct {
	Role string `json:"role"`
	// Namespaces empty means the whole cluster.
	Namespaces []string `json:"namespaces"`
	// TeamGroups is the Kubernetes groups asserted here beside the role, by the
	// names the cluster sees. Empty when they are withheld.
	TeamGroups []string `json:"team_groups"`
	// Source is local, sso, jit, group or admin.
	Source    string     `json:"source"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// scopeViews renders the scopes a person reaches a cluster with. The grant is
// one db.EffectiveGrant has answered, so a role and its team groups are what is
// enforced now, read-only mode included. TeamGroups come from the function that
// writes the impersonation headers.
func scopeViews(user *db.User, cluster *db.Cluster, grant db.UserClusterAccess) []scopeView {
	out := []scopeView{}
	for _, scope := range grant.ScopeList() {
		teams, _ := bastion.TeamGroups(
			db.UserClusterAccess{TeamGroups: scope.TeamGroups, ReadOnly: scope.ReadOnly}, cluster)
		view := scopeView{
			Role:       scope.K8sRole,
			Namespaces: scope.NamespaceList(),
			TeamGroups: append([]string{}, teams...),
			Source:     cmp.Or(scope.Source, db.GrantSourceLocal),
			ExpiresAt:  scope.ExpiresAt,
		}
		if user.IsAdmin() {
			view.Source = scopeSourceAdmin
		}
		out = append(out, view)
	}
	return out
}

const (
	mergeImpactPage    = 100
	mergeImpactPageMax = 500
)

// mergeImpactRow is one place where one person's role is weaker than it was when
// all their grants on a cluster were joined into one.
type mergeImpactRow struct {
	UserID    uint   `json:"user_id"`
	Username  string `json:"username"`
	ClusterID uint   `json:"cluster_id"`
	Cluster   string `json:"cluster"`
	// Namespace is empty for every namespace no other row names.
	Namespace  string `json:"namespace"`
	RoleBefore string `json:"role_before"`
	// RoleAfter is empty for no access.
	RoleAfter string `json:"role_after"`
}

// listMergeImpact answers GET /permissions/merge-impact (admin only): whose
// access is smaller now that a grant counts only where it was given.
//
// It is worked out from the grants as they are now, not remembered from the
// upgrade, so a row goes away once an administrator has changed the grants.
// Administrators are left out because they hold no grants, and so are disabled
// accounts, which reach nothing.
func (s *server) listMergeImpact(c *gin.Context) {
	ctx := c.Request.Context()
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load users"})
		return
	}
	clusters, err := s.store.Clusters(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load clusters"})
		return
	}
	names := make(map[uint]string, len(clusters))
	for _, cluster := range clusters {
		names[cluster.ID] = cluster.Name
	}

	rows := []mergeImpactRow{}
	for i := range users {
		user := &users[i]
		user.Normalize()
		if user.IsAdmin() || !user.IsActive {
			continue
		}
		access, err := s.store.AccessForUser(ctx, user.ID)
		if err != nil {
			// A list with somebody missing would read as nobody being affected.
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load cluster access"})
			return
		}
		for clusterID, grant := range access {
			cluster, known := names[clusterID]
			if !known {
				continue
			}
			for _, change := range grant.MergeImpact() {
				rows = append(rows, mergeImpactRow{
					UserID: user.ID, Username: user.Username,
					ClusterID: clusterID, Cluster: cluster,
					Namespace: change.Namespace, RoleBefore: change.Before, RoleAfter: change.After,
				})
			}
		}
	}
	slices.SortFunc(rows, func(a, b mergeImpactRow) int {
		return cmp.Or(cmp.Compare(a.Username, b.Username), cmp.Compare(a.UserID, b.UserID),
			cmp.Compare(a.Cluster, b.Cluster), cmp.Compare(a.ClusterID, b.ClusterID),
			cmp.Compare(a.Namespace, b.Namespace))
	})

	limit, offset := pageParams(c)
	if limit <= 0 {
		limit = mergeImpactPage
	}
	limit = min(limit, mergeImpactPageMax)
	total := len(rows)
	start := min(offset, total)
	listResponse(c, gin.H{
		"changes": rows[start : start+min(limit, total-start)],
		"total":   total,
		"limit":   limit,
		"offset":  offset,
	})
}
