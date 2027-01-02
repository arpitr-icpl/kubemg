package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/objdiff"
)

/*
 * Applications, as an administrator keeps them: what each is made of, and who
 * may see it. What somebody then sees of one is my_applications.go and the
 * proxy, which decide it by the same code.
 */

// The trail's verbs for a change to an application. The column holds 20
// characters.
const (
	verbApplicationCreate  = "application-create"
	verbApplicationUpdate  = "application-update"
	verbApplicationDelete  = "application-delete"
	verbApplicationTargets = "application-targets"
	verbApplicationGrant   = "application-grant"
	verbApplicationRevoke  = "application-revoke"
)

// applicationStore is what these routes keep in the database.
type applicationStore interface {
	bastion.ApplicationStore
	Applications(ctx context.Context) ([]db.Application, error)
	ApplicationByID(ctx context.Context, id uint) (*db.Application, error)
	CreateApplication(ctx context.Context, app *db.Application) error
	UpdateApplication(ctx context.Context, id uint, name, description string) error
	DeleteApplication(ctx context.Context, id uint) error
	ReplaceApplicationTargets(ctx context.Context, id uint, targets []db.ApplicationTarget) ([]db.ApplicationAccess, error)
	ApplicationAccessList(ctx context.Context, applicationID uint) ([]db.ApplicationAccess, error)
	SetApplicationAccess(ctx context.Context, access *db.ApplicationAccess) (*db.ApplicationAccess, error)
	DeleteApplicationAccess(ctx context.Context, applicationID, id uint) (*db.ApplicationAccess, error)
}

// maxApplicationTargets bounds one application, so that one request cannot make
// every later decision about it slow.
const maxApplicationTargets = 500

type applicationRef struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type applicationTargetResponse struct {
	ID          uint   `json:"id"`
	ClusterID   uint   `json:"cluster_id"`
	ClusterName string `json:"cluster_name"`
	Environment string `json:"environment"`
	Namespace   string `json:"namespace"`
	Kind        string `json:"kind"`
	Value       string `json:"value"`
}

type applicationResponse struct {
	ID          uint                        `json:"id"`
	Name        string                      `json:"name"`
	Description string                      `json:"description"`
	Targets     []applicationTargetResponse `json:"targets"`
	AccessCount int64                       `json:"access_count"`
	CreatedAt   time.Time                   `json:"created_at"`
}

type accessUser struct {
	ID       uint   `json:"id"`
	Username string `json:"username"`
}

type applicationAccessResponse struct {
	ID          uint            `json:"id"`
	ClusterID   uint            `json:"cluster_id"`
	ClusterName string          `json:"cluster_name"`
	User        *accessUser     `json:"user"`
	Group       *applicationRef `json:"group"`
	Level       string          `json:"level"`
	ExpiresAt   *time.Time      `json:"expires_at"`
	CreatedAt   time.Time       `json:"created_at"`
}

func toApplicationResponse(app db.Application, clusters map[uint]db.Cluster) applicationResponse {
	out := applicationResponse{ID: app.ID, Name: app.Name, Description: app.Description,
		Targets: []applicationTargetResponse{}, AccessCount: app.AccessCount, CreatedAt: app.CreatedAt}
	for _, target := range app.Targets {
		cluster := clusters[target.ClusterID]
		out.Targets = append(out.Targets, applicationTargetResponse{
			ID: target.ID, ClusterID: target.ClusterID, ClusterName: cluster.Name, Environment: cluster.Environment,
			Namespace: target.Namespace, Kind: target.Kind, Value: target.Value,
		})
	}
	return out
}

// applicationFailed answers a store error of these routes.
func (s *server) applicationFailed(c *gin.Context, err error, doing string) {
	if errors.Is(err, db.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "application not found"})
		return
	}
	s.log().Error("application store", slog.String("doing", doing), slog.String("error", err.Error()))
	c.JSON(http.StatusInternalServerError, gin.H{"error": "could not " + doing})
}

func (s *server) clustersByID(ctx context.Context) (map[uint]db.Cluster, error) {
	clusters, err := s.store.Clusters(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[uint]db.Cluster, len(clusters))
	for _, cluster := range clusters {
		out[cluster.ID] = cluster
	}
	return out, nil
}

// answerApplication sends one application as it now stands and returns it.
func (s *server) answerApplication(c *gin.Context, status int, id uint) (applicationResponse, bool) {
	ctx := c.Request.Context()
	app, err := s.store.ApplicationByID(ctx, id)
	if err != nil {
		s.applicationFailed(c, err, "load the application")
		return applicationResponse{}, false
	}
	clusters, err := s.clustersByID(ctx)
	if err != nil {
		s.applicationFailed(c, err, "load clusters")
		return applicationResponse{}, false
	}
	out := toApplicationResponse(*app, clusters)
	c.JSON(status, out)
	return out, true
}

// loadApplication is the application a route names, as it stands before a change.
func (s *server) loadApplication(c *gin.Context) (*db.Application, bool) {
	id, ok := parseIDParam(c, "id", "application")
	if !ok {
		return nil, false
	}
	app, err := s.store.ApplicationByID(c.Request.Context(), id)
	if err != nil {
		s.applicationFailed(c, err, "load the application")
		return nil, false
	}
	return app, true
}

// recordApplication puts a change in the trail with what it changed. A nil
// before is something new, a nil after something gone.
func (s *server) recordApplication(c *gin.Context, verb string, app string, cluster *db.Cluster, before, after any) {
	if s.auditor == nil {
		return
	}
	actor, ok := s.currentUser(c)
	if !ok {
		return
	}
	event := bastion.Event{
		At: time.Now().UTC(), UserID: actor.ID, Username: actor.Username,
		Verb: verb, Method: c.Request.Method, Path: c.Request.URL.Path,
		Resource: "applications", Name: app, Status: http.StatusOK,
	}
	if cluster != nil {
		event.ClusterID, event.Cluster = cluster.ID, cluster.Name
	}
	if diff, err := json.Marshal(objdiff.Diff(plainMap(before), plainMap(after))); err == nil {
		event.Diff = diff
	}
	s.auditor.Record(c.Request.Context(), event)
}

// plainMap is a value as its JSON decodes, which is what objdiff compares.
func plainMap(value any) map[string]any {
	out := map[string]any{}
	if value != nil {
		if raw, err := json.Marshal(value); err == nil {
			_ = json.Unmarshal(raw, &out)
		}
	}
	return out
}

// applicationState is what the trail compares: names for people, keyed so that
// one target added reads as one line.
func applicationState(app *db.Application) gin.H {
	targets := gin.H{}
	for _, target := range app.Targets {
		targets[fmt.Sprintf("cluster %d %s %s %s", target.ClusterID, target.Namespace, target.Kind, target.Value)] = true
	}
	return gin.H{"name": app.Name, "description": app.Description, "targets": targets}
}

func (s *server) listApplications(c *gin.Context) {
	ctx := c.Request.Context()
	apps, err := s.store.Applications(ctx)
	if err != nil {
		s.applicationFailed(c, err, "list applications")
		return
	}
	clusters, err := s.clustersByID(ctx)
	if err != nil {
		s.applicationFailed(c, err, "load clusters")
		return
	}
	items := []applicationResponse{}
	for _, app := range apps {
		items = append(items, toApplicationResponse(app, clusters))
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

type applicationRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

// clean checks a name and a description, over what an application has already.
func (r applicationRequest) clean(name, description string) (string, string, error) {
	if r.Name != nil {
		name = strings.TrimSpace(*r.Name)
	}
	if r.Description != nil {
		description = strings.TrimSpace(*r.Description)
	}
	switch {
	case name == "":
		return "", "", errors.New("an application needs a name")
	case len(name) > 120:
		return "", "", errors.New("the name is longer than 120 characters")
	case strings.ContainsFunc(name, unicode.IsControl) || strings.Contains(name, ","):
		return "", "", errors.New("the name cannot hold a comma or a control character")
	case len(description) > 2000:
		return "", "", errors.New("the description is longer than 2000 characters")
	}
	return name, description, nil
}

const applicationNameTaken = "another application already has that name"

func (s *server) createApplication(c *gin.Context) {
	var req applicationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the body must be JSON with a name and a description"})
		return
	}
	name, description, err := req.clean("", "")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	app := &db.Application{Name: name, Description: description}
	err = s.store.CreateApplication(c.Request.Context(), app)
	if errors.Is(err, db.ErrConflict) {
		c.JSON(http.StatusConflict, gin.H{"error": applicationNameTaken})
		return
	}
	if err != nil {
		s.applicationFailed(c, err, "create the application")
		return
	}
	s.recordApplication(c, verbApplicationCreate, app.Name, nil, nil, applicationState(app))
	c.JSON(http.StatusCreated, toApplicationResponse(*app, nil))
}

func (s *server) updateApplication(c *gin.Context) {
	app, ok := s.loadApplication(c)
	if !ok {
		return
	}
	var req applicationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the body must be JSON with a name or a description"})
		return
	}
	name, description, err := req.clean(app.Name, app.Description)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	err = s.store.UpdateApplication(c.Request.Context(), app.ID, name, description)
	if errors.Is(err, db.ErrConflict) {
		c.JSON(http.StatusConflict, gin.H{"error": applicationNameTaken})
		return
	}
	if err != nil {
		s.applicationFailed(c, err, "update the application")
		return
	}
	next := *app
	next.Name, next.Description = name, description
	s.recordApplication(c, verbApplicationUpdate, name, nil, applicationState(app), applicationState(&next))
	s.answerApplication(c, http.StatusOK, app.ID)
}

func (s *server) deleteApplication(c *gin.Context) {
	app, ok := s.loadApplication(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	rows, err := s.store.ApplicationAccessList(ctx, app.ID)
	if err != nil {
		s.applicationFailed(c, err, "load who has access")
		return
	}
	state := applicationState(app)
	held := gin.H{}
	for _, row := range rows {
		held[accessKey(row)] = accessState(&row)
	}
	state["access"] = held
	if err := s.store.DeleteApplication(ctx, app.ID); err != nil {
		s.applicationFailed(c, err, "delete the application")
		return
	}
	s.recordApplication(c, verbApplicationDelete, app.Name, nil, state, nil)
	c.Status(http.StatusNoContent)
}

type applicationTargetsRequest struct {
	Targets *[]struct {
		ClusterID uint   `json:"cluster_id"`
		Namespace string `json:"namespace"`
		Kind      string `json:"kind"`
		Value     string `json:"value"`
	} `json:"targets"`
}

func (s *server) putApplicationTargets(c *gin.Context) {
	app, ok := s.loadApplication(c)
	if !ok {
		return
	}
	var req applicationTargetsRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.Targets == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the body must be JSON with the whole list of targets"})
		return
	}
	if len(*req.Targets) > maxApplicationTargets {
		c.JSON(http.StatusBadRequest, gin.H{"error": "an application holds at most " +
			strconv.Itoa(maxApplicationTargets) + " targets"})
		return
	}
	ctx := c.Request.Context()
	clusters, err := s.clustersByID(ctx)
	if err != nil {
		s.applicationFailed(c, err, "load clusters")
		return
	}
	targets := []db.ApplicationTarget{}
	for _, asked := range *req.Targets {
		target := db.ApplicationTarget{ClusterID: asked.ClusterID, Namespace: strings.TrimSpace(asked.Namespace),
			Kind: asked.Kind, Value: strings.TrimSpace(asked.Value)}
		if err := target.Check(); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		cluster, known := clusters[target.ClusterID]
		if !known {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("there is no cluster %d", target.ClusterID)})
			return
		}
		if !cluster.UsesAgent() {
			c.JSON(http.StatusBadRequest, gin.H{"error": cluster.Name +
				" is registered for direct API access, so kubemg cannot limit anyone to an application on it"})
			return
		}
		if !slices.ContainsFunc(targets, target.Same) {
			targets = append(targets, target)
		}
	}
	for _, target := range targets {
		if target.Kind != db.TargetObject {
			continue
		}
		cluster := clusters[target.ClusterID]
		status, reason := s.objectTargetRefusal(ctx, &cluster, target)
		// One that is there already stays when its object cannot be read: an agent
		// that is away must not keep anybody from changing the others.
		if reason == "" || (status != http.StatusConflict && slices.ContainsFunc(app.Targets, target.Same)) {
			continue
		}
		c.JSON(status, gin.H{"error": reason})
		return
	}
	ended, err := s.store.ReplaceApplicationTargets(ctx, app.ID, targets)
	var owned *db.TargetOwnedError
	if errors.As(err, &owned) {
		c.JSON(http.StatusConflict, gin.H{"error": owned.Error(),
			"application": applicationRef{owned.Application.ID, owned.Application.Name}})
		return
	}
	if errors.Is(err, db.ErrConflict) {
		c.JSON(http.StatusConflict, gin.H{"error": "one of these was just added to another application; try again"})
		return
	}
	if err != nil {
		s.applicationFailed(c, err, "save the targets")
		return
	}
	next := *app
	next.Targets = targets
	s.recordApplication(c, verbApplicationTargets, app.Name, nil, applicationState(app), applicationState(&next))
	s.recordAccessEnded(c, app.Name, ended, clusters)
	s.answerApplication(c, http.StatusOK, app.ID)
}

// objectTargetTimeout bounds the reading of one object somebody wants to add.
const objectTargetTimeout = 10 * time.Second

// objectTargetRefusal says why an object cannot be a target, or nothing. Whether it
// can is the proxy's own rule, asked of the target alone; what follows only finds
// the words for it.
func (s *server) objectTargetRefusal(ctx context.Context, cluster *db.Cluster, target db.ApplicationTarget) (int, string) {
	ctx, cancel := context.WithTimeout(ctx, objectTargetTimeout)
	defer cancel()
	top, failed := s.proxy.TargetTop(ctx, cluster, target)
	if failed != nil {
		if failed.Status == http.StatusBadRequest {
			return failed.Status, failed.Message + " on " + cluster.Name
		}
		return http.StatusBadGateway, "kubemg could not check " + target.Value + " on " + cluster.Name +
			", so it was not added: " + failed.Message
	}
	if top.Owned(target.ClusterID, []db.ApplicationTarget{target}) {
		return 0, ""
	}
	release, owner := target, target
	release.Kind, release.Value = db.TargetHelmRelease, top.Release
	owner.Value = db.ObjectTarget(top.Kind, top.Group, top.Name)
	switch {
	case top.Owned(target.ClusterID, []db.ApplicationTarget{release}):
		return http.StatusConflict, target.Value + " belongs to the Helm release " + top.Release + "; add that release instead"
	case owner.Value != target.Value && top.Owned(target.ClusterID, []db.ApplicationTarget{owner}):
		return http.StatusConflict, target.Value + " belongs to " + owner.Value + "; add that instead"
	case owner.Value != target.Value:
		return http.StatusConflict, target.Value + " belongs to " + owner.Value + ", which cannot be part of an application"
	}
	return http.StatusConflict, target.Value + " has Helm annotations that do not say which release it belongs to, so it cannot be added"
}

// recordAccessEnded puts each access that went with an application's last target
// on a cluster in the trail, as if it had been removed by itself.
func (s *server) recordAccessEnded(c *gin.Context, app string, ended []db.ApplicationAccess, clusters map[uint]db.Cluster) {
	if len(ended) == 0 {
		return
	}
	// As in revokeApplicationAccess, a name that is not found is not a reason to
	// leave the record out.
	names, err := s.accessHolders(c.Request.Context())
	for _, row := range ended {
		who := accessKey(row)
		if err == nil {
			who = names.who(row)
		}
		cluster, known := clusters[row.ClusterID]
		if !known {
			cluster.ID = row.ClusterID
		}
		s.recordApplication(c, verbApplicationRevoke, app, &cluster, gin.H{who: accessState(&row)}, nil)
	}
}

// accessKey and accessState are one access as the trail names it.
func accessKey(row db.ApplicationAccess) string {
	who := ""
	if row.UserID != nil {
		who = fmt.Sprintf("user %d", *row.UserID)
	} else if row.GroupID != nil {
		who = fmt.Sprintf("group %d", *row.GroupID)
	}
	return fmt.Sprintf("%s on cluster %d", who, row.ClusterID)
}

func accessState(row *db.ApplicationAccess) gin.H {
	if row == nil {
		return nil
	}
	state := gin.H{"level": row.Level, "expires_at": "never"}
	if row.ExpiresAt != nil {
		state["expires_at"] = row.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return state
}

// holders names the people and groups behind access rows.
type holders struct {
	users  map[uint]db.User
	groups map[uint]string
}

func (s *server) accessHolders(ctx context.Context) (holders, error) {
	out := holders{users: map[uint]db.User{}, groups: map[uint]string{}}
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return out, err
	}
	groups, err := s.store.ListGroups(ctx)
	if err != nil {
		return out, err
	}
	for _, user := range users {
		out.users[user.ID] = user
	}
	for _, group := range groups {
		out.groups[group.ID] = group.Name
	}
	return out, nil
}

func (h holders) response(row db.ApplicationAccess, cluster db.Cluster) applicationAccessResponse {
	out := applicationAccessResponse{ID: row.ID, ClusterID: row.ClusterID, ClusterName: cluster.Name,
		Level: row.Level, ExpiresAt: row.ExpiresAt, CreatedAt: row.CreatedAt}
	if row.UserID != nil {
		out.User = &accessUser{*row.UserID, h.users[*row.UserID].Username}
	}
	if row.GroupID != nil {
		out.Group = &applicationRef{*row.GroupID, h.groups[*row.GroupID]}
	}
	return out
}

// who is the holder's name, for the trail.
func (h holders) who(row db.ApplicationAccess) string {
	if row.UserID != nil {
		return "user " + h.users[*row.UserID].Username
	}
	if row.GroupID != nil {
		return "group " + h.groups[*row.GroupID]
	}
	return ""
}

func (s *server) listApplicationAccess(c *gin.Context) {
	app, ok := s.loadApplication(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	rows, err := s.store.ApplicationAccessList(ctx, app.ID)
	if err != nil {
		s.applicationFailed(c, err, "load who has access")
		return
	}
	clusters, err := s.clustersByID(ctx)
	if err != nil {
		s.applicationFailed(c, err, "load clusters")
		return
	}
	names, err := s.accessHolders(ctx)
	if err != nil {
		s.applicationFailed(c, err, "load people and groups")
		return
	}
	items := []applicationAccessResponse{}
	for _, row := range rows {
		items = append(items, names.response(row, clusters[row.ClusterID]))
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

type applicationAccessRequest struct {
	ClusterID uint       `json:"cluster_id"`
	UserID    *uint      `json:"user_id"`
	GroupID   *uint      `json:"group_id"`
	Level     string     `json:"level"`
	ExpiresAt *time.Time `json:"expires_at"`
}

func (s *server) grantApplicationAccess(c *gin.Context) {
	app, ok := s.loadApplication(c)
	if !ok {
		return
	}
	refuse := func(reason string) { c.JSON(http.StatusBadRequest, gin.H{"error": reason}) }
	var req applicationAccessRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		refuse("the body must be JSON with a cluster, a person or a group, a level and, if it ends, an RFC 3339 time")
		return
	}
	if (req.UserID == nil) == (req.GroupID == nil) {
		refuse("access is for one person or one group: send user_id or group_id, not both")
		return
	}
	if !db.ValidApplicationLevel(req.Level) {
		refuse("level must be " + db.ApplicationLevelLogs + " or " + db.ApplicationLevelViewer)
		return
	}
	if req.ExpiresAt != nil {
		if !req.ExpiresAt.After(time.Now()) {
			refuse("the access would already have ended; choose a later time")
			return
		}
		at := req.ExpiresAt.UTC()
		req.ExpiresAt = &at
	}
	ctx := c.Request.Context()
	names, err := s.accessHolders(ctx)
	if err != nil {
		s.applicationFailed(c, err, "load people and groups")
		return
	}
	if req.UserID != nil {
		user, known := names.users[*req.UserID]
		if !known {
			refuse("there is no such person")
			return
		}
		if user.IsMachine() {
			refuse("a machine account cannot be given access to an application; give it a grant on the cluster")
			return
		}
	} else if _, known := names.groups[*req.GroupID]; !known {
		refuse("there is no such group")
		return
	}
	clusters, err := s.clustersByID(ctx)
	if err != nil {
		s.applicationFailed(c, err, "load clusters")
		return
	}
	row := &db.ApplicationAccess{ApplicationID: app.ID, ClusterID: req.ClusterID, UserID: req.UserID,
		GroupID: req.GroupID, Level: req.Level, ExpiresAt: req.ExpiresAt}
	before, err := s.store.SetApplicationAccess(ctx, row)
	if errors.Is(err, db.ErrNoTargetOnCluster) {
		refuse(app.Name + " has nothing on that cluster; add a target there first")
		return
	}
	if err != nil {
		s.applicationFailed(c, err, "save the access")
		return
	}
	cluster := clusters[row.ClusterID]
	var was any
	status := http.StatusCreated
	if before != nil {
		was, status = gin.H{names.who(*before): accessState(before)}, http.StatusOK
	}
	s.recordApplication(c, verbApplicationGrant, app.Name, &cluster, was, gin.H{names.who(*row): accessState(row)})
	c.JSON(status, names.response(*row, cluster))
}

func (s *server) revokeApplicationAccess(c *gin.Context) {
	app, ok := s.loadApplication(c)
	if !ok {
		return
	}
	id, ok := parseIDParam(c, "grant", "access")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	row, err := s.store.DeleteApplicationAccess(ctx, app.ID, id)
	if errors.Is(err, db.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "that access does not exist"})
		return
	}
	if err != nil {
		s.applicationFailed(c, err, "remove the access")
		return
	}
	// The access is gone whatever the names say, so not finding them only makes
	// the record poorer.
	who := accessKey(*row)
	if names, err := s.accessHolders(ctx); err == nil {
		who = names.who(*row)
	}
	cluster := db.Cluster{ID: row.ClusterID}
	if found, err := s.store.ClusterByID(ctx, row.ClusterID); err == nil {
		cluster = *found
	}
	s.recordApplication(c, verbApplicationRevoke, app.Name, &cluster, gin.H{who: accessState(row)}, nil)
	c.Status(http.StatusNoContent)
}

type releaseCandidate struct {
	Name        string          `json:"name"`
	Namespace   string          `json:"namespace"`
	Application *applicationRef `json:"application"`
}

type objectCandidate struct {
	Kind      string `json:"kind"`
	Group     string `json:"group"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

// maxReleasePages bounds the read of a namespace's release records. Helm keeps
// ten revisions of each release.
const maxReleasePages = 40

// applicationCandidates lists what in a namespace could be made part of an
// application: its Helm releases, and the objects at the top that no release and
// no application accounts for. Given a label, it also lists what carries it.
func (s *server) applicationCandidates(c *gin.Context) {
	user, ok := s.currentUser(c)
	if !ok {
		return
	}
	id, ok := parseIDParam(c, "id", "cluster")
	if !ok {
		return
	}
	namespace := strings.TrimSpace(c.Query("namespace"))
	if !db.IsNamespaceName(namespace) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name the namespace to look in"})
		return
	}
	label := db.ApplicationTarget{ClusterID: id, Namespace: namespace, Kind: db.TargetLabel, Value: strings.TrimSpace(c.Query("label"))}
	if label.Value != "" {
		if err := label.Check(); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}
	ctx := c.Request.Context()
	cluster, err := s.store.ClusterByID(ctx, id)
	if errors.Is(err, db.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "cluster not found"})
		return
	}
	if err != nil {
		s.applicationFailed(c, err, "load the cluster")
		return
	}
	if !cluster.UsesAgent() {
		c.JSON(http.StatusBadRequest, gin.H{"error": cluster.Name +
			" is registered for direct API access, so it can hold no applications"})
		return
	}
	apps, err := s.store.Applications(ctx)
	if err != nil {
		s.applicationFailed(c, err, "list applications")
		return
	}
	grant, _, ok := s.authorizeCluster(c, user, cluster)
	if !ok {
		return
	}

	reasons := []string{}
	names, err := s.releaseNames(ctx, user, cluster, grant, namespace)
	if err != nil {
		reasons = append(reasons, "The Helm releases could not all be read: "+err.Error())
	}
	releases := []releaseCandidate{}
	for _, name := range names {
		candidate := releaseCandidate{Name: name, Namespace: namespace}
		want := db.ApplicationTarget{ClusterID: id, Namespace: namespace, Kind: db.TargetHelmRelease, Value: name}
		for _, app := range apps {
			if slices.ContainsFunc(app.Targets, want.Same) {
				candidate.Application = &applicationRef{app.ID, app.Name}
			}
		}
		releases = append(releases, candidate)
	}

	tops, failed := s.proxy.TopObjects(ctx, cluster, namespace)
	if failed != nil {
		reasons = append(reasons, "The objects could not all be read: "+failed.Message)
	}
	objects := []objectCandidate{}
	for _, top := range tops {
		self := db.ApplicationTarget{ClusterID: id, Namespace: namespace, Kind: db.TargetObject,
			Value: db.ObjectTarget(top.Kind, top.Group, top.Name)}
		if self.Check() != nil || !top.Owned(id, []db.ApplicationTarget{self}) ||
			top.Application(id, apps) != nil {
			continue
		}
		objects = append(objects, objectCandidate{top.Kind, top.Group, top.Name, top.Namespace})
	}
	answer := gin.H{"releases": releases, "objects": objects,
		"incomplete": len(reasons) > 0, "reason": strings.Join(reasons, " ")}
	if label.Value != "" {
		answer["matches"] = labelMatches(tops, label, apps, c.Query("application"))
	}
	c.JSON(http.StatusOK, answer)
}

// labelMatch is an object that carries the label somebody is thinking of using.
type labelMatch struct {
	objectCandidate
	// Application is the other application that keeps the object from being
	// reached by this label.
	Application *applicationRef `json:"application"`
}

// labelMatches lists what a label target would match now, and which of it another
// application already has. self is the application being edited, if any.
func labelMatches(tops []bastion.TopObject, label db.ApplicationTarget, apps []db.Application, self string) []labelMatch {
	out := []labelMatch{}
	for _, top := range tops {
		if !top.Owned(label.ClusterID, []db.ApplicationTarget{label}) {
			continue
		}
		match := labelMatch{objectCandidate: objectCandidate{top.Kind, top.Group, top.Name, top.Namespace}}
		for _, app := range apps {
			if strconv.FormatUint(uint64(app.ID), 10) != self && top.Owned(label.ClusterID, app.Targets) {
				match.Application = &applicationRef{app.ID, app.Name}
				break
			}
		}
		out = append(out, match)
	}
	return out
}

// releaseNames reads the names of a namespace's Helm releases off the labels of
// their records. Only metadata is asked for, so the charts and values inside
// never leave the cluster.
func (s *server) releaseNames(ctx context.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, namespace string,
) ([]string, error) {
	names, token := []string{}, ""
	sorted := func() []string {
		slices.SortFunc(names, func(a, b string) int { return cmp.Compare(a, b) })
		return slices.Compact(names)
	}
	for range maxReleasePages {
		resp, err := s.proxy.CallMetadata(ctx, user, cluster, grant,
			pagedPath(helmSecretsPath(namespace, ""), listPageSize, token))
		if err != nil {
			return sorted(), err
		}
		if resp.Status != http.StatusOK {
			return sorted(), errors.New(kubeErrorMessage(resp.Body, resp.Status))
		}
		var list metav1.PartialObjectMetadataList
		if json.Unmarshal(resp.Body, &list) != nil {
			return sorted(), errors.New("the cluster's answer could not be read")
		}
		for _, record := range list.Items {
			if name := record.Labels["name"]; name != "" {
				names = append(names, name)
			}
		}
		if token = list.Continue; token == "" {
			return sorted(), nil
		}
	}
	return sorted(), errors.New("there are more release records than kubemg reads at once")
}
