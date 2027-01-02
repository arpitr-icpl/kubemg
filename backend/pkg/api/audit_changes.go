package api

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

/*
 * Changes made inside KubeMG, in the trail.
 *
 * Registering or removing a cluster and handing out access to one never reach a
 * cluster, so neither the proxy nor the cluster's own audit log sees them. The
 * handler that makes the change records it, whether it landed or not. A request
 * turned away before the handler knows what it is about — a caller who is not
 * an administrator, a body that does not parse — is recorded by auditRefusals,
 * under the same verb.
 *
 * What a row says is chosen field by field and never copied from the request: a
 * registration carries a ServiceAccount token and a CA, its API URL can hold a
 * password, and a description is free text.
 */

// None of these can be switched off by the audit selection - see auditpolicy.
const (
	verbClusterCreate    = "cluster-create"
	verbClusterUpdate    = "cluster-update"
	verbClusterDelete    = "cluster-delete"
	verbPermissionAssign = "permission-assign"
	verbPermissionRevoke = "permission-revoke"
)

// changeVerbs names the act each audited configuration route performs.
var changeVerbs = map[string]string{
	"POST /api/v1/clusters":           verbClusterCreate,
	"PATCH /api/v1/clusters/:id":      verbClusterUpdate,
	"DELETE /api/v1/clusters/:id":     verbClusterDelete,
	"POST /api/v1/permissions/assign": verbPermissionAssign,
	"POST /api/v1/permissions/revoke": verbPermissionRevoke,
}

// changeVerb is the act the matched route performs and the kind of record it
// changes, or two empty strings on a route that is not one of these.
func changeVerb(c *gin.Context) (verb, resource string) {
	verb = changeVerbs[c.Request.Method+" "+c.FullPath()]
	switch verb {
	case "":
		return "", ""
	case verbPermissionAssign, verbPermissionRevoke:
		return verb, "permissions"
	default:
		return verb, "clusters"
	}
}

// configChange is what one change was about.
type configChange struct {
	// name is the cluster, or the user or group whose access changed.
	name string
	// cluster is the registration concerned. Nil when there is none to name: a
	// registration that was refused, or an id that resolves to nothing.
	cluster *db.Cluster
	// details ride on the path's query, as read-only mode's do.
	details url.Values
}

// recordChange writes one change, or one attempt at it, to the audit trail.
func (s *server) recordChange(c *gin.Context, change configChange, status int, reason string) {
	if s.auditor == nil {
		return
	}
	verb, resource := changeVerb(c)
	event := bastion.Event{
		At:       time.Now().UTC(),
		Verb:     verb,
		Method:   c.Request.Method,
		Path:     changePath(c),
		Resource: resource,
		Name:     auditName(change.name),
		Status:   status,
		Error:    reason,
	}
	if len(change.details) > 0 {
		event.Path += "?" + change.details.Encode()
	}
	if change.cluster != nil {
		event.ClusterID, event.Cluster = change.cluster.ID, change.cluster.Name
	}
	if status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		event.RefusedBy = bastion.RefusedByKubeMG
	}
	if actor, ok := s.currentUser(c); ok {
		event.UserID, event.Username = actor.ID, actor.Username
	}
	s.auditor.Record(c.Request.Context(), event)
}

// failChange records a change that did not happen and answers with why.
func (s *server) failChange(c *gin.Context, change configChange, status int, reason string) {
	s.recordChange(c, change, status, reason)
	c.JSON(status, gin.H{"error": reason})
}

// changePath is the request's path as it was escaped on the wire, so that an id
// that is not one reads in the trail exactly as it was sent.
func changePath(c *gin.Context) string { return c.Request.URL.EscapedPath() }

// auditName is a name as the trail stores it: readable text, cut to fit. A
// refused registration's name has been through no check.
func auditName(name string) string {
	name = strings.ReplaceAll(name, "\x00", "")
	return strings.ToValidUTF8(truncate(name, 250), "")
}

// labelChanges lists what an edit changes. The description is free text, so
// only the fact that it changed is recorded.
func labelChanges(before *db.Cluster, after db.ClusterLabels) url.Values {
	details := url.Values{}
	if before.Environment != after.Environment {
		details.Set("environment", after.Environment)
		details.Set("previous_environment", before.Environment)
	}
	if before.ShortName != after.ShortName {
		details.Set("short_name", after.ShortName)
		details.Set("previous_short_name", before.ShortName)
	}
	if before.Description != after.Description {
		details.Set("description", "changed")
	}
	return details
}

// permissionChange describes a grant by the ids the request named. The cluster
// id is a detail until the cluster is found, and then a column of its own.
func permissionChange(subjectType string, subjectID, clusterID uint) configChange {
	return configChange{
		name: subjectType + " #" + strconv.FormatUint(uint64(subjectID), 10),
		details: url.Values{
			"subject_type": {subjectType},
			"subject_id":   {strconv.FormatUint(uint64(subjectID), 10)},
			"cluster_id":   {strconv.FormatUint(uint64(clusterID), 10)},
		},
	}
}

// nameSubject swaps the subject's id for the name it goes by.
func (ch *configChange) nameSubject(subjectType, name string) {
	ch.name = subjectType + " " + name
}

// addGrant notes one grant's role, where it came from and its namespaces. No
// namespace means the whole cluster, which is written as "*" - a name no
// namespace can have - so that it cannot be read as "not recorded".
func (ch *configChange) addGrant(role, source, namespaces string) {
	if namespaces == "" {
		namespaces = "*"
	}
	ch.details.Add("role", role)
	ch.details.Add("namespaces", namespaces)
	if source != "" {
		ch.details.Add("source", source)
	}
}
