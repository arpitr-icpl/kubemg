package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kubemg/kubemg/backend/pkg/auth"
	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

/*
 * A person's own applications. These routes and kubectl's are the only ones that
 * ask for application access. Which pod belongs to which application is decided
 * in bastion, for both.
 */

// healthTimeout bounds the pod counts of the whole page. A cluster that has not
// answered by then is shown without one.
const healthTimeout = 2500 * time.Millisecond

type myApplicationCluster struct {
	ClusterID   uint              `json:"cluster_id"`
	ClusterName string            `json:"cluster_name"`
	Environment string            `json:"environment"`
	Connected   bool              `json:"connected"`
	Namespaces  []string          `json:"namespaces"`
	Level       string            `json:"level"`
	ExpiresAt   *time.Time        `json:"expires_at"`
	Pods        *bastion.PodCount `json:"pods"`
}

type myApplication struct {
	ID          uint                   `json:"id"`
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Clusters    []myApplicationCluster `json:"clusters"`
}

// applicationCaller is who is asking and what they hold, on every cluster.
func (s *server) applicationCaller(c *gin.Context) (*db.User, []db.ApplicationGrant, bool) {
	if auth.HasCaller(c.Request.Context()) {
		c.JSON(http.StatusForbidden, gin.H{"error": "an assistant cannot use access to an application"})
		return nil, nil, false
	}
	user, ok := s.currentUser(c)
	if !ok {
		return nil, nil, false
	}
	if user.IsMachine() {
		c.JSON(http.StatusForbidden, gin.H{"error": "a machine account cannot use access to an application"})
		return nil, nil, false
	}
	grants, err := bastion.UsableApplicationGrants(c.Request.Context(), s.store, user, 0)
	if err != nil {
		s.applicationFailed(c, err, "load your access to applications")
		return nil, nil, false
	}
	return user, grants, true
}

func (s *server) listMyApplications(c *gin.Context) {
	user, grants, ok := s.applicationCaller(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	clusters, err := s.clustersByID(ctx)
	if err != nil {
		s.applicationFailed(c, err, "load clusters")
		return
	}
	byCluster := map[uint][]db.ApplicationGrant{}
	for _, grant := range grants {
		byCluster[grant.ClusterID] = append(byCluster[grant.ClusterID], grant)
	}

	connected := func(id uint) bool { return s.tunnels != nil && s.tunnels.Connected(id) }
	type reading struct {
		cluster uint
		counts  map[uint]bastion.PodCount
	}
	// Buffered for every cluster, so one that answers late has somewhere to put it.
	readings := make(chan reading, len(byCluster))
	asked := 0
	bounded, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	for id, held := range byCluster {
		cluster, known := clusters[id]
		if !known || s.proxy == nil || !connected(id) {
			continue
		}
		asked++
		go func() {
			readings <- reading{id, s.proxy.ApplicationHealth(bounded, user, &cluster, held)}
		}()
	}
	health := map[uint]map[uint]bastion.PodCount{}
	for range asked {
		select {
		case one := <-readings:
			health[one.cluster] = one.counts
			continue
		case <-bounded.Done():
		}
		break
	}

	items := []myApplication{}
	for _, grant := range grants {
		cluster, known := clusters[grant.ClusterID]
		if !known {
			continue
		}
		at := slices.IndexFunc(items, func(one myApplication) bool { return one.ID == grant.ApplicationID })
		if at < 0 {
			at = len(items)
			items = append(items, myApplication{ID: grant.ApplicationID, Name: grant.Name,
				Description: grant.Description, Clusters: []myApplicationCluster{}})
		}
		entry := myApplicationCluster{ClusterID: cluster.ID, ClusterName: cluster.Name,
			Environment: cluster.Environment, Connected: connected(cluster.ID),
			Namespaces: grant.Namespaces(), Level: grant.Level, ExpiresAt: grant.ExpiresAt}
		if count, read := health[cluster.ID][grant.ApplicationID]; read {
			entry.Pods = &count
		}
		items[at].Clusters = append(items[at].Clusters, entry)
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// myApplicationOn is the caller's own access to the application and cluster a
// route names. Anything else there is, whoever's, answers as if it did not exist.
func (s *server) myApplicationOn(c *gin.Context) (*db.User, *db.Cluster, db.ApplicationGrant, bool) {
	var none db.ApplicationGrant
	user, grants, ok := s.applicationCaller(c)
	if !ok {
		return nil, nil, none, false
	}
	missing := func() { c.JSON(http.StatusNotFound, gin.H{"error": "application not found"}) }
	appID, appErr := strconv.ParseUint(c.Param("id"), 10, 64)
	clusterID, clusterErr := strconv.ParseUint(c.Param("cluster"), 10, 64)
	at := slices.IndexFunc(grants, func(grant db.ApplicationGrant) bool {
		return uint64(grant.ApplicationID) == appID && uint64(grant.ClusterID) == clusterID
	})
	if appErr != nil || clusterErr != nil || at < 0 {
		missing()
		return nil, nil, none, false
	}
	cluster, err := s.store.ClusterByID(c.Request.Context(), grants[at].ClusterID)
	if errors.Is(err, db.ErrNotFound) || (err == nil && !cluster.UsesAgent()) {
		missing()
		return nil, nil, none, false
	}
	if err != nil {
		s.applicationFailed(c, err, "load the cluster")
		return nil, nil, none, false
	}
	return user, cluster, grants[at], true
}

// answerCallError is a refused or failed read in the shape the API uses.
func answerCallError(c *gin.Context, refused *bastion.CallError) {
	if refused.RetryAfter > 0 {
		c.Header("Retry-After", strconv.Itoa(refused.RetryAfter))
	}
	c.JSON(refused.Status, gin.H{"error": refused.Message})
}

func (s *server) listMyApplicationPods(c *gin.Context) {
	user, cluster, grant, ok := s.myApplicationOn(c)
	if !ok {
		return
	}
	pods, next, refused := s.proxy.ApplicationPods(c.Request.Context(), user, cluster, grant, c.Query("continue"))
	if refused != nil {
		answerCallError(c, refused)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": pods, "continue": next})
}

func (s *server) listMyApplicationWorkloads(c *gin.Context) {
	user, cluster, grant, ok := s.myApplicationOn(c)
	if !ok {
		return
	}
	workloads, refused := s.proxy.ApplicationWorkloads(c.Request.Context(), user, cluster, grant)
	if refused != nil {
		answerCallError(c, refused)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": workloads})
}

// The number of lines a log answer starts from.
const (
	defaultApplicationTail = 500
	maxApplicationTail     = 5000
)

func (s *server) myApplicationLog(c *gin.Context) {
	user, cluster, grant, ok := s.myApplicationOn(c)
	if !ok {
		return
	}
	tail := defaultApplicationTail
	if raw := c.Query("tail"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxApplicationTail {
			c.JSON(http.StatusBadRequest, gin.H{"error": "tail must be between 1 and " + strconv.Itoa(maxApplicationTail)})
			return
		}
		tail = parsed
	}
	namespace, namespaces := strings.TrimSpace(c.Query("namespace")), grant.Namespaces()
	if namespace == "" {
		if len(namespaces) != 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "name the namespace: " + grant.Name + " is in " +
				strings.Join(namespaces, ", ")})
			return
		}
		namespace = namespaces[0]
	}
	missing := &bastion.CallError{Status: http.StatusNotFound, Message: "pod not found in this application"}
	if !slices.Contains(namespaces, namespace) {
		answerCallError(c, missing)
		return
	}
	query := url.Values{"tailLines": {strconv.Itoa(tail)}}
	if container := c.Query("container"); container != "" {
		query.Set("container", container)
	}
	for _, name := range []string{"previous", "follow"} {
		if c.Query(name) == "true" {
			query.Set(name, "true")
		}
	}
	s.proxy.ApplicationLog(c, user, cluster, grant, namespace, c.Param("pod"), query, missing)
}
