package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/observability"
)

/*
 * Helm drift across the fleet.
 *
 * Checking a release means reading every object it installed, so a page that
 * checked thirty clusters on open would be thousands of reads each time somebody
 * looked. Instead one replica checks each cluster every few hours and keeps the
 * outcome, and the page reads that.
 *
 *   - It is off until an administrator sets how often (helm_drift_check_hours).
 *     Every read costs the cluster's API server and a row in the audit trail.
 *   - One cluster at a time, a few reads at a time, each cluster bounded.
 *   - It reads as KubeMG's own service identity, which sees everything. So its
 *     answer is shown to the audience a map of a whole cluster is safe with,
 *     vulnVisible's, and to nobody else. Anyone may still check a release
 *     themselves, as themselves.
 *   - A cluster that could not be read keeps its last answer, shown as the last
 *     known one: nothing on it is in sync until it has been read again.
 */

const (
	// helmDriftReaderUser is a name of its own, so the trail can tell these
	// reads from the other watchers'.
	helmDriftReaderUser = "kubemg:helm-drift-reader"

	minHelmDriftCheckHours = 1
	maxHelmDriftCheckHours = 168

	// helmDriftTickInterval is how often due clusters are looked for.
	helmDriftTickInterval = 5 * time.Minute
	// helmDriftRetry is how soon a cluster that could not be read is tried again.
	helmDriftRetry = 15 * time.Minute
	// helmDriftClusterTimeout bounds one cluster, and the lease outlasts it: the
	// lease is renewed before each cluster.
	helmDriftClusterTimeout = 10 * time.Minute
	helmDriftLeaseTTL       = helmDriftClusterTimeout + 2*helmDriftTickInterval

	// maxClusterDriftObjects bounds one cluster's check. A release past it is
	// unknown.
	maxClusterDriftObjects = 5000
)

var errHelmDriftOffline = errors.New("the agent is not connected")

// helmDriftServiceReader reads as kubemg:helm-drift-reader.
type helmDriftServiceReader struct {
	s       *server
	ctx     context.Context
	cluster *db.Cluster
}

func (r helmDriftServiceReader) get(path string) (int, []byte, error) {
	user := &db.User{Username: helmDriftReaderUser}
	grant := db.UserClusterAccess{ClusterID: r.cluster.ID, K8sRole: db.K8sRoleClusterAdmin}
	resp, err := r.s.proxy.Call(r.ctx, user, r.cluster, grant, http.MethodGet, path, nil, nil)
	if err != nil {
		return 0, nil, err
	}
	return resp.Status, resp.Body, nil
}

/* ----------------------------------------------------------- one cluster --- */

// eachHelmRevision walks release records a page at a time. Each carries a whole
// chart, so they are handed on and dropped rather than gathered. Comparing takes
// time between two pages, and a list the cluster has let go of in the meantime
// is started again: a visitor may see a record twice.
func eachHelmRevision(read trafficReader, path string, visit func(namespace, name string, stored *helmStoredRevision)) error {
	size, cont, restarts := helmPageSize, "", 0
	for {
		status, body, err := read.get(pagedPath(path, size, cont))
		switch {
		case err != nil && bastion.IsResponseTooLarge(err) && size > 1:
			size /= 2
			continue
		case err != nil:
			return errors.New(callFailureMessage(err))
		case status == http.StatusGone && cont != "" && restarts < 3:
			cont = ""
			restarts++
			continue
		case status != http.StatusOK:
			return fmt.Errorf("the release records could not be read: %s", kubeErrorMessage(body, status))
		}
		var page listPage[map[string]any]
		if json.Unmarshal(body, &page) != nil {
			return errors.New("the cluster returned an unreadable list of release records")
		}
		for _, secret := range page.Items {
			metadata, _ := secret["metadata"].(map[string]any)
			labels, _ := metadata["labels"].(map[string]any)
			name, _ := labels["name"].(string)
			var stored *helmStoredRevision
			if revisions := helmStoredRevisionsOf([]map[string]any{secret}); len(revisions) == 1 {
				stored = &revisions[0]
			}
			visit(secretNamespace(secret), name, stored)
		}
		if cont = page.Metadata.Continue; cont == "" {
			return nil
		}
	}
}

// helmStatusPath lists every release record in the cluster with one of these
// statuses. Superseded ones are most of a history, and are not asked for.
func helmStatusPath(statuses string) string {
	query := url.Values{"labelSelector": {helmOwnerSelector + ",status in (" + statuses + ")"}}
	return "/api/v1/secrets?" + query.Encode()
}

// checkClusterHelmDrift compares one cluster with every release on it. An error
// means the cluster could not be read, and nothing of the check may be kept.
func checkClusterHelmDrift(read trafficReader) ([]db.HelmDriftRelease, error) {
	type releaseKey struct{ namespace, name string }
	check := newHelmDriftCheck(read, nil)
	rows := map[releaseKey]db.HelmDriftRelease{}
	objects := 0
	compare := func(key releaseKey, revisions []helmStoredRevision) {
		if objects >= maxClusterDriftObjects {
			row := helmDriftRow(key.namespace, key.name, helmDriftReport{
				Release: helmView(revisions[0].release), Status: driftUnknown,
			})
			row.Reason = fmt.Sprintf("Not checked: a background check stops after %d objects on one cluster.",
				maxClusterDriftObjects)
			rows[key] = row
			return
		}
		report := check.release(key.namespace, revisions)
		objects += report.Counts.Objects
		rows[key] = helmDriftRow(key.namespace, key.name, report)
	}

	// Runs that did not succeed come first: a release with one newer than its
	// last good revision has to say so. Only what names them is kept.
	unfinished := map[releaseKey][]helmStoredRevision{}
	err := eachHelmRevision(read, helmStatusPath("failed,pending-install,pending-upgrade,pending-rollback"),
		func(namespace, name string, stored *helmStoredRevision) {
			key := releaseKey{namespace, name}
			if stored == nil {
				unfinished[key] = append(unfinished[key], helmStoredRevision{release: map[string]any{}})
				return
			}
			chart, _ := stored.release["chart"].(map[string]any)
			stored.release["chart"] = map[string]any{"metadata": chart["metadata"]}
			delete(stored.release, "manifest")
			stored.secret = nil
			unfinished[key] = append(unfinished[key], *stored)
		})
	if err != nil {
		return nil, err
	}

	err = eachHelmRevision(read, helmStatusPath("deployed"),
		func(namespace, name string, stored *helmStoredRevision) {
			key := releaseKey{namespace, name}
			if stored == nil {
				rows[key] = unreadableHelmRelease(namespace, name)
				return
			}
			// Two revisions can both be marked deployed; the higher is current.
			if row, seen := rows[key]; seen && row.ComparedRevision >= stored.revision {
				return
			}
			revisions := []helmStoredRevision{*stored}
			for _, other := range unfinished[key] {
				if other.revision > stored.revision {
					revisions = append(revisions, other)
				}
			}
			slices.SortStableFunc(revisions, func(a, b helmStoredRevision) int { return b.revision - a.revision })
			compare(key, revisions)
		})
	if err != nil {
		return nil, err
	}

	// A release with none deployed may still have a last good revision, marked
	// superseded, so its whole history is read.
	for key := range unfinished {
		if _, seen := rows[key]; seen {
			continue
		}
		history, err := helmHistory(read, key.namespace, key.name)
		if err != nil {
			return nil, err
		}
		if len(history) == 0 {
			rows[key] = unreadableHelmRelease(key.namespace, key.name)
			continue
		}
		compare(key, history)
	}

	out := make([]db.HelmDriftRelease, 0, len(rows))
	for _, row := range rows {
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b db.HelmDriftRelease) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return out, nil
}

// helmHistory is every readable revision of one release, newest first.
func helmHistory(read trafficReader, namespace, name string) ([]helmStoredRevision, error) {
	var history []helmStoredRevision
	err := eachHelmRevision(read, helmSecretsPath(namespace, name),
		func(_, _ string, stored *helmStoredRevision) {
			if stored != nil {
				history = append(history, *stored)
			}
		})
	slices.SortStableFunc(history, func(a, b helmStoredRevision) int { return b.revision - a.revision })
	return history, err
}

func unreadableHelmRelease(namespace, name string) db.HelmDriftRelease {
	return db.HelmDriftRelease{
		Namespace: namespace, Name: name, Status: driftUnknown, Drifted: []string{},
		Reason: "Its release record could not be read.",
	}
}

// helmDriftRow is what is kept of a report: counts and the names of objects,
// never a field or a value.
func helmDriftRow(namespace, name string, report helmDriftReport) db.HelmDriftRelease {
	row := db.HelmDriftRelease{
		Namespace: namespace, Name: name,
		ChartName: report.Release.ChartName, ChartVersion: report.Release.ChartVersion,
		Revision: report.Release.Revision, ComparedRevision: report.ComparedRevision,
		Status: report.Status, Objects: report.Counts.Objects, Unknown: report.Counts.Unknown,
		ChangedFields: report.Counts.Changed, MissingFields: report.Counts.Missing,
		ExtraFields: report.Counts.Added, Drifted: []string{},
	}
	for _, object := range report.Objects {
		switch object.Status {
		case driftDrifted:
			row.Drifted = append(row.Drifted, object.refFrom(namespace))
		case driftUnknown:
			row.Unread = append(row.Unread, object.refFrom(namespace))
			if row.Reason == "" {
				row.Reason = object.ref() + ": " + object.Reason
			}
		}
	}
	if row.Reason == "" && report.Status == driftUnknown && len(report.Notices) > 0 {
		row.Reason = report.Notices[0]
	}
	return row
}

/* -------------------------------------------------------------- watcher --- */

// helmDriftWatch is the background check, with what it reaches as values so a
// test can drive it.
type helmDriftWatch struct {
	store Store
	// interval is how often a cluster is checked; zero is off.
	interval func(ctx context.Context) time.Duration
	// reader returns a reader for a cluster, or false when it has no tunnel now.
	reader func(ctx context.Context, cluster *db.Cluster) (trafficReader, bool)
	// lease takes or renews the right to do this work.
	lease func(ctx context.Context) bool
	// rules are the enabled helm_drift alarm rules, and observe offers an alarm.
	rules   func() []db.AlarmRule
	observe func(observability.Signal)
	// keepsEveryWrite is whether the audit trail holds every write.
	keepsEveryWrite func(ctx context.Context) bool
	log             *slog.Logger
	now             func() time.Time
}

func (s *server) helmDriftWatch() *helmDriftWatch {
	return &helmDriftWatch{
		store: s.store,
		interval: func(ctx context.Context) time.Duration {
			return time.Duration(s.settings(ctx).HelmDriftCheckHours) * time.Hour
		},
		reader: func(ctx context.Context, cluster *db.Cluster) (trafficReader, bool) {
			if s.tunnels == nil || !s.tunnels.Connected(cluster.ID) {
				return nil, false
			}
			return helmDriftServiceReader{s: s, ctx: ctx, cluster: cluster}, true
		},
		lease: func(ctx context.Context) bool {
			held, err := s.store.AcquireLease(ctx, db.LeaseHelmDrift, s.instanceID, helmDriftLeaseTTL)
			if err != nil && ctx.Err() == nil {
				s.log().Warn("helm drift check could not take its lease", slog.String("error", err.Error()))
			}
			return held && err == nil
		},
		rules: func() []db.AlarmRule {
			if s.alarms == nil {
				return nil
			}
			return s.alarms.Rules(db.TriggerHelmDrift)
		},
		observe:         s.alarms.Observe,
		keepsEveryWrite: s.keepsEveryWrite,
		log:             s.log(),
		now:             func() time.Time { return time.Now().UTC() },
	}
}

func (s *server) startHelmDriftWatcher(ctx context.Context) {
	ticker := time.NewTicker(helmDriftTickInterval)
	defer ticker.Stop()
	watch := s.helmDriftWatch()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			watch.tick(ctx)
		}
	}
}

// tick checks every cluster that is due, one after another.
func (w *helmDriftWatch) tick(ctx context.Context) {
	interval := w.interval(ctx)
	if interval == 0 || !w.lease(ctx) {
		return
	}
	clusters, err := w.store.Clusters(ctx)
	if err != nil {
		w.log.Warn("helm drift check could not list clusters", slog.String("error", err.Error()))
		return
	}
	checked, err := w.store.HelmDriftClusters(ctx)
	if err != nil {
		w.log.Warn("helm drift check could not read its last results", slog.String("error", err.Error()))
		return
	}
	last := map[uint]db.HelmDriftCluster{}
	for _, row := range checked {
		last[row.ClusterID] = row
	}
	for i := range clusters {
		cluster := &clusters[i]
		if connectionMode(*cluster) != db.ModeAgent || !w.due(last[cluster.ID], interval) {
			continue
		}
		// Renewed before each, so a long round is never done by two replicas.
		if ctx.Err() != nil || !w.lease(ctx) {
			return
		}
		if err := w.check(ctx, cluster); err != nil && ctx.Err() == nil {
			w.log.Warn("helm drift check failed",
				slog.String("cluster", cluster.Name), slog.String("error", err.Error()))
		}
	}
}

func (w *helmDriftWatch) due(row db.HelmDriftCluster, interval time.Duration) bool {
	if row.Message != "" {
		interval = min(interval, helmDriftRetry)
	}
	return !w.now().Before(row.AttemptedAt.Add(interval))
}

// check reads one cluster and keeps the outcome. What a dropped tunnel or a
// passed deadline cut short is a failure, not a cluster full of unknowns.
func (w *helmDriftWatch) check(ctx context.Context, cluster *db.Cluster) error {
	bounded, cancel := context.WithTimeout(ctx, helmDriftClusterTimeout)
	defer cancel()

	releases, err := w.read(bounded, cluster)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return w.store.RecordHelmDriftFailure(ctx, cluster.ID, w.now(), err.Error())
	}
	// Without the last results there is no telling what is new, so nothing is
	// written over them.
	before, err := w.store.HelmDriftReleases(ctx, []uint{cluster.ID})
	if err != nil {
		return err
	}
	signals := w.settle(bounded, cluster, before, releases)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := w.store.ReplaceHelmDrift(ctx, cluster.ID, w.now(), releases); err != nil {
		return err
	}
	// After the write, so a write that fails does not alarm twice.
	for _, signal := range signals {
		w.observe(signal)
	}
	return nil
}

func (w *helmDriftWatch) read(ctx context.Context, cluster *db.Cluster) ([]db.HelmDriftRelease, error) {
	read, ok := w.reader(ctx, cluster)
	if !ok {
		return nil, errHelmDriftOffline
	}
	releases, err := checkClusterHelmDrift(read)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("the check took longer than %s", helmDriftClusterTimeout)
	}
	if _, ok := w.reader(ctx, cluster); !ok {
		return nil, errHelmDriftOffline
	}
	return releases, nil
}

/* ------------------------------------------------------------- the page --- */

type helmDriftClusterView struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
	// Current is whether what is listed is what the cluster looks like now, as
	// far as the last check can say. When false, Reason says why.
	Current   bool       `json:"current"`
	Reason    string     `json:"reason,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}

type helmDriftReleaseView struct {
	db.HelmDriftRelease
	// LastStatus is what the last finished check found, when it is no longer
	// current; Status is then unknown.
	LastStatus string `json:"last_status,omitempty"`
}

// listHelmDrift answers GET /helm/drift from what the background check kept. A
// cluster the caller may open but is not in the audience for is listed, with
// that as the reason, so that its absence never reads as no drift.
func (s *server) listHelmDrift(c *gin.Context) {
	user, ok := s.currentUser(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	hours := s.settings(ctx).HelmDriftCheckHours

	clusters, err := s.store.ClustersForUser(ctx, user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load the clusters"})
		return
	}
	grants, err := s.store.AccessForUser(ctx, user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load cluster access"})
		return
	}
	checks, err := s.store.HelmDriftClusters(ctx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load the drift results"})
		return
	}
	last := map[uint]db.HelmDriftCluster{}
	for _, row := range checks {
		last[row.ClusterID] = row
	}

	views := make([]helmDriftClusterView, 0, len(clusters))
	current := map[uint]bool{}
	var visible []uint
	for _, cluster := range clusters {
		view := helmDriftClusterView{ID: cluster.ID, Name: cluster.Name}
		if vulnVisible(user, grants[cluster.ID]) {
			visible = append(visible, cluster.ID)
			row := last[cluster.ID]
			view.CheckedAt = row.CheckedAt
			view.Reason = helmDriftStale(cluster, row, time.Duration(hours)*time.Hour, time.Now())
			view.Current = view.Reason == ""
			current[cluster.ID] = view.Current
		} else {
			view.Reason = "Only an administrator of the whole cluster sees this. Open a release to check it yourself."
		}
		views = append(views, view)
	}

	rows, err := s.store.HelmDriftReleases(ctx, visible)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load the drift results"})
		return
	}
	releases := make([]helmDriftReleaseView, 0, len(rows))
	for _, row := range rows {
		view := helmDriftReleaseView{HelmDriftRelease: row}
		if !current[row.ClusterID] {
			view.LastStatus, view.Status = row.Status, driftUnknown
		}
		releases = append(releases, view)
	}
	c.JSON(http.StatusOK, gin.H{"check_hours": hours, "clusters": views, "releases": releases})
}

// helmDriftStale says why a cluster's last result does not describe it now, or
// "" when it does.
func helmDriftStale(cluster db.Cluster, row db.HelmDriftCluster, interval time.Duration, now time.Time) string {
	switch {
	case connectionMode(cluster) != db.ModeAgent:
		return "The background check reads through the agent, and this cluster is connected directly."
	case interval == 0:
		return "The background check is off."
	case row.Message != "":
		return "The last check failed: " + row.Message + "."
	case row.CheckedAt == nil:
		return "Not checked yet."
	case now.Sub(*row.CheckedAt) > 2*interval+helmDriftClusterTimeout:
		return "The last check is too old to go by."
	}
	return ""
}
