package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/errgroup"

	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/helm"
	"github.com/kubemg/kubemg/backend/pkg/helmdrift"
)

/*
 * Helm drift: where the cluster differs from what a release installed.
 *
 * Nothing watches a plain Helm release. Argo CD and Flux compare and write the
 * answer down; Helm only records what it rendered, and the next upgrade puts
 * that back without saying what it replaced. This reads the recorded manifest
 * and each object in it, and compares the two (pkg/helmdrift).
 *
 * Three rules hold everywhere below:
 *
 *   - It only reads: the release's Secrets, the discovery document of each API
 *     version the manifest uses, and one GET per object.
 *   - What could not be read is unknown, with the reason. Only an object that
 *     was read and compared is ever called in sync.
 *   - The manifest and the live objects stay here. Both hold credentials, so
 *     what leaves is a path and, where it is safe, two short values.
 */

// What a check concluded, for one object and for a release.
const (
	driftInSync  = "in_sync"
	driftExtra   = "extra"
	driftDrifted = "drifted"
	driftUnknown = "unknown"
)

const (
	// maxDriftObjects bounds one release. An object past it is unknown.
	maxDriftObjects = 500
	// helmDriftReads is how many objects of one release are read at once. The
	// agent serves sixteen calls at a time for everybody on the cluster.
	helmDriftReads = 4
)

type helmDriftObject struct {
	APIVersion string `json:"api_version"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	// Status is one of the drift* values. An object the release declares and
	// the cluster does not have is drifted, and Absent.
	Status string `json:"status"`
	Absent bool   `json:"absent,omitempty"`
	// Reason is why the object is unknown, or why its absence is expected.
	Reason string            `json:"reason,omitempty"`
	Fields []helmdrift.Field `json:"fields,omitempty"`
	// Truncated means there are more differences than Fields lists.
	Truncated bool `json:"truncated,omitempty"`
	// Change is the last write to it that went through KubeMG since Helm
	// recorded the revision, as far as the caller may read the audit trail.
	Change *gitopsChange `json:"change,omitempty"`

	plural string // as the cluster serves it, for the audit trail
}

// ref names an object the way a message does.
func (o helmDriftObject) ref() string { return o.Kind + "/" + o.Name }

// refFrom is ref, with the namespace when it is not the release's own.
func (o helmDriftObject) refFrom(namespace string) string {
	if o.Namespace == "" || o.Namespace == namespace {
		return o.ref()
	}
	return o.Namespace + "/" + o.ref()
}

type helmDriftCounts struct {
	Objects  int `json:"objects"`
	InSync   int `json:"in_sync"`
	Extra    int `json:"extra"`
	Drifted  int `json:"drifted"`
	Unknown  int `json:"unknown"`
	Changed  int `json:"changed_fields"`
	Missing  int `json:"missing_fields"`
	Added    int `json:"extra_fields"`
	Expected int `json:"expected_fields"`
}

// helmDriftReport is one release's answer.
type helmDriftReport struct {
	Release helmReleaseView `json:"release"`
	// ComparedRevision is the revision the cluster was compared with: the last
	// one that succeeded. Zero when there is none.
	ComparedRevision int               `json:"compared_revision"`
	Status           string            `json:"status"`
	Counts           helmDriftCounts   `json:"counts"`
	Objects          []helmDriftObject `json:"objects"`
	// Notices are what the reader has to know about the check itself.
	Notices   []string  `json:"notices"`
	CheckedAt time.Time `json:"checked_at"`

	written time.Time // when Helm finished writing the compared revision
}

// helmDriftCheck compares releases of one cluster through one reader.
// Discovery is shared between them.
type helmDriftCheck struct {
	read trafficReader
	// namespaces is the grant's scope; empty is the whole cluster.
	namespaces []string
	now        func() time.Time
	served     map[string]servedVersion
}

type servedVersion struct {
	kinds  map[string]apiResource
	reason string // why kinds is empty
}

func newHelmDriftCheck(read trafficReader, namespaces []string) *helmDriftCheck {
	return &helmDriftCheck{
		read: read, namespaces: namespaces, served: map[string]servedVersion{},
		now: func() time.Time { return time.Now().UTC() },
	}
}

// release checks one release. revisions is its history, newest first and never
// empty.
func (d *helmDriftCheck) release(namespace string, revisions []helmStoredRevision) helmDriftReport {
	newest := revisions[0]
	report := helmDriftReport{
		Release: helmView(newest.release), Status: driftUnknown,
		Objects: []helmDriftObject{}, Notices: []string{}, CheckedAt: d.now(),
	}
	if report.Release.Namespace == "" {
		report.Release.Namespace = namespace
	}

	compared, ok := lastGoodRevision(revisions)
	if !ok {
		report.Notices = append(report.Notices, fmt.Sprintf(
			"Revision %d is %s and no earlier revision succeeded, so there is nothing to compare the cluster with.",
			newest.revision, orWord(report.Release.Status, "in an unknown state")))
		return report
	}
	report.ComparedRevision = compared.revision
	if compared.revision != newest.revision {
		report.Notices = append(report.Notices, fmt.Sprintf(
			"Revision %d is %s. The cluster is compared with revision %d, the last one that succeeded, "+
				"so what the later run already wrote is listed too.",
			newest.revision, orWord(report.Release.Status, "in an unknown state"), compared.revision))
	}

	opts := helmDriftOptions(compared)
	opts.Current = compared.revision == newest.revision && helmRenderable(compared.release)
	report.written = opts.Written

	manifest, recorded := compared.release["manifest"].(string)
	if !recorded {
		report.Notices = append(report.Notices, "This release does not carry what it installed, so there is nothing to compare the cluster with.")
		return report
	}
	objects, unreadable := helm.RecordedObjects(manifest, report.Release.Namespace)
	if hooks, _ := compared.release["hooks"].([]any); len(hooks) > 0 {
		report.Notices = append(report.Notices,
			"Hooks are not compared: Helm runs them during an upgrade and does not keep them in step.")
	}
	d.discover(objects)
	report.Objects = d.objects(objects, opts)
	for _, source := range unreadable {
		report.Objects = append(report.Objects, helmDriftObject{
			Kind: "Template", Name: source, Status: driftUnknown,
			Reason: "What this template recorded could not be read.",
		})
	}
	report.conclude()
	report.warnOfConflicts()
	return report
}

// warnOfConflicts says when the next upgrade stops on differences that are not
// drift. They are not counted, and a reader who only looks at the count would
// learn of them from the failed upgrade.
func (r *helmDriftReport) warnOfConflicts() {
	var on []string
	for _, object := range r.Objects {
		if slices.ContainsFunc(object.Fields, func(field helmdrift.Field) bool {
			return field.Expected != "" && field.Upgrade == helmdrift.Conflicts
		}) {
			on = append(on, object.ref())
		}
	}
	if len(on) == 0 {
		return
	}
	names := strings.Join(on[:min(len(on), 5)], ", ")
	if len(on) > 5 {
		names += fmt.Sprintf(" and %d more", len(on)-5)
	}
	r.Notices = append(r.Notices, "This release uses server-side apply, and another tool owns an expected difference in "+
		names+". The next helm upgrade stops there with a conflict, unless it is forced.")
}

func orWord(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

/*
 * lastGoodRevision is the revision the cluster is supposed to be at: the newest
 * one marked deployed.
 *
 * When KubeMG's own upgrade fails it marks the revision before it superseded, so
 * with none deployed the newest superseded one is taken - unless that one had
 * itself failed, which only its description still says. An uninstalled release
 * has no such revision.
 */
func lastGoodRevision(revisions []helmStoredRevision) (helmStoredRevision, bool) {
	if helmView(revisions[0].release).Status == "uninstalled" {
		return helmStoredRevision{}, false
	}
	for _, wanted := range []string{"deployed", "superseded"} {
		for _, stored := range revisions {
			view := helmView(stored.release)
			if view.Status == wanted && !strings.Contains(view.Description, " failed") {
				return stored, true
			}
		}
	}
	return helmStoredRevision{}, false
}

// helmDriftOptions reads what the comparison needs to know off a revision: which
// tool wrote it, when it finished, and how it was applied.
func helmDriftOptions(stored helmStoredRevision) helmdrift.Options {
	// Helm 4 records this; the typed release drops it.
	method, _ := stored.release["apply_method"].(string)
	opts := helmdrift.Options{ServerSide: method == "ssa"}

	metadata, _ := stored.secret["metadata"].(map[string]any)
	entries, _ := metadata["managedFields"].([]any)
	for _, item := range entries {
		entry, _ := item.(map[string]any)
		name, _ := entry["manager"].(string)
		stamp, _ := entry["time"].(string)
		at, err := time.Parse(time.RFC3339, stamp)
		if err != nil || !helmdrift.WritesReleases(name) || at.Before(opts.Written) {
			continue
		}
		opts.Written, opts.Gateway = at, name == helmdrift.GatewayManager
	}
	return opts
}

// discover reads what the cluster serves for the API versions in use, and only
// those.
func (d *helmDriftCheck) discover(objects []helm.Object) {
	for _, object := range objects {
		if _, known := d.served[object.APIVersion]; !known {
			d.served[object.APIVersion] = d.discoverVersion(object.APIVersion)
		}
	}
}

func (d *helmDriftCheck) discoverVersion(groupVersion string) servedVersion {
	status, body, err := d.read.get(discoveryPath(groupVersion))
	switch {
	case err != nil:
		return servedVersion{reason: callFailureMessage(err)}
	case status == http.StatusNotFound:
		return servedVersion{reason: "This cluster does not serve " + groupVersion + "."}
	case status != http.StatusOK:
		return servedVersion{reason: kubeErrorMessage(body, status)}
	}
	kinds, err := servedKinds(body)
	if err != nil {
		return servedVersion{reason: "What the cluster serves for " + groupVersion + " could not be read."}
	}
	return servedVersion{kinds: kinds}
}

// objects reads and compares each declared object, a few at a time.
func (d *helmDriftCheck) objects(declared []helm.Object, opts helmdrift.Options) []helmDriftObject {
	out := make([]helmDriftObject, len(declared))
	var reads errgroup.Group
	reads.SetLimit(helmDriftReads)
	for i, object := range declared {
		out[i] = helmDriftObject{
			APIVersion: object.APIVersion, Kind: object.Kind, Namespace: object.Namespace, Name: object.Name,
			Status: driftUnknown,
		}
		if i >= maxDriftObjects {
			out[i].Reason = fmt.Sprintf("Only the first %d objects of a release are checked.", maxDriftObjects)
			continue
		}
		reads.Go(func() error {
			d.object(&out[i], object, opts)
			return nil
		})
	}
	_ = reads.Wait()
	return out
}

func (d *helmDriftCheck) object(out *helmDriftObject, declared helm.Object, opts helmdrift.Options) {
	version := d.served[declared.APIVersion]
	if version.kinds == nil {
		out.Reason = version.reason
		return
	}
	resource, ok := version.kinds[declared.Kind]
	if !ok {
		out.Reason = "This cluster does not serve " + declared.Kind + " in " + declared.APIVersion + "."
		return
	}
	out.plural = resource.Plural
	if !resource.Namespaced {
		out.Namespace = ""
	}
	if len(d.namespaces) > 0 && !slices.Contains(d.namespaces, out.Namespace) {
		out.Reason = "It is outside the namespaces you have been granted."
		return
	}

	status, body, err := d.read.get(objectPath(declared.APIVersion, resource, declared.Namespace, declared.Name))
	switch {
	case err != nil:
		out.Reason = callFailureMessage(err)
		return
	case status == http.StatusNotFound && saysNotFound(body):
		if reason := helmdrift.ExpectedAbsence(declared.Document); reason != "" {
			out.Status, out.Absent, out.Reason = driftInSync, true, reason
			return
		}
		out.Status, out.Absent = driftDrifted, true
		return
	case status != http.StatusOK:
		out.Reason = kubeErrorMessage(body, status)
		return
	}

	result, err := helmdrift.Compare(declared.Document, body, opts)
	if err != nil {
		out.Reason = "It could not be compared: " + err.Error() + "."
		return
	}
	out.Fields, out.Truncated = result.Fields, result.Truncated
	out.Status = driftInSync
	for _, field := range result.Fields {
		switch {
		case field.Expected != "":
		case field.Change != helmdrift.Extra:
			out.Status = driftDrifted
			return
		default:
			out.Status = driftExtra
		}
	}
	if out.Truncated && out.Status == driftInSync {
		out.Status, out.Reason = driftUnknown, "It has more differences than are compared."
	}
}

// saysNotFound reports whether a 404 is the API server's word that the object is
// not there, rather than something on the way saying it has no such page.
func saysNotFound(body []byte) bool {
	var answer struct {
		Kind   string `json:"kind"`
		Reason string `json:"reason"`
	}
	return json.Unmarshal(body, &answer) == nil && answer.Kind == "Status" && answer.Reason == "NotFound"
}

// conclude counts the objects and settles the release's own status. Unknown
// outranks everything but proven drift, so a release with one unreadable object
// is never in sync.
func (r *helmDriftReport) conclude() {
	counts := helmDriftCounts{Objects: len(r.Objects)}
	for _, object := range r.Objects {
		switch object.Status {
		case driftInSync:
			counts.InSync++
		case driftExtra:
			counts.Extra++
		case driftDrifted:
			counts.Drifted++
		default:
			counts.Unknown++
		}
		for _, field := range object.Fields {
			switch {
			case field.Expected != "":
				counts.Expected++
			case field.Change == helmdrift.Changed:
				counts.Changed++
			case field.Change == helmdrift.Missing:
				counts.Missing++
			default:
				counts.Added++
			}
		}
	}
	r.Counts = counts
	switch {
	case counts.Drifted > 0:
		r.Status = driftDrifted
	case counts.Unknown > 0:
		r.Status = driftUnknown
	case counts.Extra > 0:
		r.Status = driftExtra
	default:
		r.Status = driftInSync
	}
}

// showHelmReleaseDrift answers GET .../helm/releases/:name/drift. Every read is
// the caller's own, so an object their role cannot read is unknown to them.
func (s *server) showHelmReleaseDrift(c *gin.Context) {
	user, cluster, grant, ok := s.resourceCluster(c)
	if !ok {
		return
	}
	namespace, name, ok := s.helmReleaseTarget(c, grant)
	if !ok {
		return
	}
	revisions, ok := s.helmRevisions(c, user, cluster, grant, namespace, name)
	if !ok {
		return
	}
	report := s.helmDriftFor(c, user, cluster, grant).release(namespace, revisions)
	ctx := c.Request.Context()
	attributeHelmDrift(ctx, s.store, user, cluster.ID, &report, s.keepsEveryWrite(ctx))
	c.JSON(http.StatusOK, report)
}

func (s *server) helmDriftFor(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess,
) *helmDriftCheck {
	return newHelmDriftCheck(tunnelReader{s: s, c: c, user: user, cluster: cluster, grant: grant},
		grant.NamespaceList())
}
