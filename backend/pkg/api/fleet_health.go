package api

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/observability"
)

// clusterHealth answers one cluster's line on the fleet health page.
//
// The two halves are read side by side and neither fails the other, or the
// request: a cluster with no datasource is an ordinary answer here, "unknown"
// and why. Refusing it would put a row in the audit trail for every such cluster
// each time somebody opened the page.
func (s *server) clusterHealth(c *gin.Context) {
	user, cluster, grant, _, ok := s.loadAuthorizedCluster(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	scope, tunnel := queryScope(user, grant), s.tunnelCall(user, cluster)

	var volumes observability.VolumeHealth
	var alerts observability.AlertHealth
	var reads sync.WaitGroup
	reads.Go(func() {
		source, reason := s.healthSource(ctx, cluster.ID, db.SourceMetrics)
		if source == nil {
			volumes = observability.UnknownVolumes(reason)
			return
		}
		volumes = observability.ReadVolumeHealth(ctx, observability.TargetOf(*source), tunnel, scope)
	})
	reads.Go(func() {
		source, reason := s.healthSource(ctx, cluster.ID, db.SourceAlerts)
		if source == nil {
			alerts = observability.UnknownAlerts(reason)
			return
		}
		alerts = observability.ReadAlertHealth(ctx, observability.TargetOf(*source), tunnel, scope)
	})
	reads.Wait()

	c.JSON(http.StatusOK, gin.H{"scoped": !scope.Unscoped(), "volumes": volumes, "alerts": alerts})
}

// healthSource is querySource for a page that has to say why there is no answer
// rather than refuse to give one.
func (s *server) healthSource(ctx context.Context, clusterID uint, kind string) (*db.ObservabilitySource, string) {
	source, err := s.store.ObservabilitySource(ctx, clusterID, kind)
	switch {
	case errors.Is(err, db.ErrNotFound):
		return nil, "No " + kind + " datasource is registered for this cluster."
	case err != nil:
		return nil, "The " + kind + " datasource could not be loaded."
	case !source.Enabled:
		return nil, "This cluster's " + kind + " datasource is turned off."
	}
	return source, ""
}
