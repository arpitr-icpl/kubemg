package bastion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

/*
 * Which application owns an object.
 *
 * The controller owner is followed upward, checking the uid at each step, and
 * the object at the top says which Helm release made it. A label counts only
 * where an administrator made it a target, and only on the object at the top: a
 * pod's own labels say nothing when something controls the pod. Whatever cannot
 * be followed to the end is not owned, and what is not owned is refused.
 *
 * The owners are read under kubemg's own identity, because the caller may not
 * be able to read them, and only their metadata is asked for.
 */

// maxOwnerSteps bounds the walk. Deployment to pod is two steps, an operator
// adds one or two.
const maxOwnerSteps = 8

const (
	helmNameAnnotation      = "meta.helm.sh/release-name"
	helmNamespaceAnnotation = "meta.helm.sh/release-namespace"
)

// applicationReader is the identity owners are read under. It belongs to no
// person, so its rows in the trail are kubemg's own.
var applicationReader = &db.User{Username: GroupPrefix + "application-reader"}

// objectMeta is what the walk needs of an object.
type objectMeta struct {
	Kind, Group, Namespace, Name, UID string
	Release, ReleaseNamespace         string
	Helm                              helmClaim
	Owner                             ownerRef
	// Labels are kept for an object nothing controls, and left out for any other.
	Labels map[string]string
}

// helmClaim is what an object's Helm annotations amount to.
type helmClaim int

const (
	// helmNone is no annotation at all: nobody's release made it.
	helmNone helmClaim = iota
	// helmHere is a release installed in the object's own namespace.
	helmHere
	// helmElsewhere is a release installed in another namespace, whose target
	// reaches nothing here.
	helmElsewhere
	// helmUnclear is one annotation without the other, or one that cannot be a
	// release or a namespace. Whose it is cannot be said, so it is nobody's.
	helmUnclear
)

func helmClaimOf(meta metav1.ObjectMeta) helmClaim {
	release, named := meta.Annotations[helmNameAnnotation]
	namespace, placed := meta.Annotations[helmNamespaceAnnotation]
	stated := db.ApplicationTarget{ClusterID: 1, Namespace: namespace, Kind: db.TargetHelmRelease, Value: release}
	switch {
	case !named && !placed:
		return helmNone
	case stated.Check() != nil:
		return helmUnclear
	case namespace == meta.Namespace:
		return helmHere
	}
	return helmElsewhere
}

// ownerRef names a controller owner. The zero value is no owner.
type ownerRef struct {
	Kind, Group, Version, Name, UID string
}

func metaOf(kind, group string, meta metav1.ObjectMeta) objectMeta {
	out := objectMeta{
		Kind: kind, Group: group, Namespace: meta.Namespace, Name: meta.Name, UID: string(meta.UID),
		Release:          meta.Annotations[helmNameAnnotation],
		ReleaseNamespace: meta.Annotations[helmNamespaceAnnotation],
		Helm:             helmClaimOf(meta),
	}
	if owner := metav1.GetControllerOfNoCopy(&meta); owner != nil {
		group, version := splitAPIVersion(owner.APIVersion)
		out.Owner = ownerRef{Kind: owner.Kind, Group: group, Version: version, Name: owner.Name, UID: string(owner.UID)}
	} else {
		out.Labels = meta.Labels
	}
	return out
}

func splitAPIVersion(apiVersion string) (group, version string) {
	if before, after, ok := strings.Cut(apiVersion, "/"); ok {
		return before, after
	}
	return "", apiVersion
}

// listedKind is a kind whose objects are read a namespace at a time, so that a
// long list of pods costs one read of their owners rather than one each.
type listedKind struct{ group, version, resource string }

var listedKinds = map[string]listedKind{
	"Pod":         {"", "v1", "pods"},
	"ReplicaSet":  {"apps", "v1", "replicasets"},
	"Deployment":  {"apps", "v1", "deployments"},
	"StatefulSet": {"apps", "v1", "statefulsets"},
	"DaemonSet":   {"apps", "v1", "daemonsets"},
	"Job":         {"batch", "v1", "jobs"},
	"CronJob":     {"batch", "v1", "cronjobs"},
}

// ownerWalk answers for the objects of one namespace, during one request. It is
// not safe for two goroutines.
type ownerWalk struct {
	p         *Proxy
	cluster   *db.Cluster
	namespace string
	// failed is set when a list of a workload kind could not be read, or a read
	// never got an answer. Nothing can be said then about the objects it was
	// for, so a list answer is refused rather than sent short. An owner the
	// cluster did answer about, whatever it said, fails nobody else's objects.
	failed *CallError

	lists map[string]map[string]objectMeta
	reads map[ownerRef]ownerAnswer
}

type ownerAnswer struct {
	meta  objectMeta
	found bool
}

func (p *Proxy) newOwnerWalk(cluster *db.Cluster, namespace string) *ownerWalk {
	return &ownerWalk{p: p, cluster: cluster, namespace: namespace,
		lists: map[string]map[string]objectMeta{}, reads: map[ownerRef]ownerAnswer{}}
}

func (w *ownerWalk) scope() string { return strconv.FormatUint(uint64(w.cluster.ID), 10) }

// top follows an object to the one that controls it and everything between.
// False is every way that can fail, and the object is then nobody's.
func (w *ownerWalk) top(ctx context.Context, object objectMeta) (objectMeta, bool) {
	seen := map[string]bool{}
	for steps := 0; ; steps++ {
		if object.UID == "" || seen[object.UID] {
			return objectMeta{}, false
		}
		seen[object.UID] = true
		if object.Owner == (ownerRef{}) {
			return object, true
		}
		if steps == maxOwnerSteps {
			return objectMeta{}, false
		}
		next, ok := w.owner(ctx, object.Owner, false)
		if !ok {
			return objectMeta{}, false
		}
		object = next
	}
}

// owner finds the object a reference names, and only that object: the name used
// again by a later object is a different uid. mayBeGone is for a reference that
// outlives its object, as an event's does: a complete list without it is then
// answer enough, and no read is spent on it.
func (w *ownerWalk) owner(ctx context.Context, ref ownerRef, mayBeGone bool) (objectMeta, bool) {
	if ref.UID == "" {
		return objectMeta{}, false
	}
	if answer, ok := w.reads[ref]; ok {
		return answer.meta, answer.found
	}
	answer := w.find(ctx, ref, mayBeGone)
	if meta := answer.meta; answer.found && (meta.UID != ref.UID || meta.Kind != ref.Kind || meta.Group != ref.Group ||
		meta.Name != ref.Name || (meta.Namespace != "" && meta.Namespace != w.namespace)) {
		answer = ownerAnswer{}
	}
	w.reads[ref] = answer
	return answer.meta, answer.found
}

func (w *ownerWalk) find(ctx context.Context, ref ownerRef, mayBeGone bool) ownerAnswer {
	key := w.scope() + "/" + ref.UID
	if meta, ok := w.p.owners.Get(key); ok {
		return ownerAnswer{meta, true}
	}
	if kind, listed := listedKinds[ref.Kind]; listed && kind.group == ref.Group {
		objects, ok := w.list(ctx, ref.Kind)
		if !ok {
			return ownerAnswer{}
		}
		if meta, found := objects[ref.UID]; found {
			return ownerAnswer{meta, true}
		}
		if mayBeGone {
			return ownerAnswer{}
		}
	}
	path, ok := w.path(ctx, ref)
	if !ok {
		return ownerAnswer{}
	}
	// What the cluster said is not there is remembered as long as what is. The
	// address is part of the key: a reference with a false name must not hide the
	// object that uid really has. Remembered or not, the answer is "nobody's".
	gone := key + " " + path
	if _, known := w.p.absent.Get(gone); known {
		return ownerAnswer{}
	}
	resp, err := w.p.readMetadata(ctx, w.cluster, path, false)
	if err != nil {
		w.failed = err
		return ownerAnswer{}
	}
	if resp.Status == http.StatusNotFound {
		w.p.absent.Put(w.scope(), gone, true)
	}
	if resp.Status != http.StatusOK {
		return ownerAnswer{}
	}
	var object metav1.PartialObjectMetadata
	if json.Unmarshal(resp.Body, &object) != nil || object.UID == "" {
		return ownerAnswer{}
	}
	if string(object.UID) != ref.UID {
		// The name is another object's now, so the one meant is gone.
		w.p.absent.Put(w.scope(), gone, true)
	}
	meta := metaOf(ref.Kind, ref.Group, object.ObjectMeta)
	// Filed under the uid the cluster gave, never the one the reference claims.
	w.p.owners.Put(w.scope(), w.scope()+"/"+meta.UID, meta)
	return ownerAnswer{meta, true}
}

// list reads a workload kind's metadata in the namespace, once.
func (w *ownerWalk) list(ctx context.Context, kind string) (map[string]objectMeta, bool) {
	if objects, ok := w.lists[kind]; ok {
		return objects, objects != nil
	}
	key := w.scope() + "/" + w.namespace + "/" + kind
	if objects, ok := w.p.ownerLists.Get(key); ok {
		w.lists[kind] = objects
		return objects, true
	}
	objects, err := w.p.listMetadata(ctx, w.cluster, w.namespace, kind)
	if err != nil {
		w.lists[kind], w.failed = nil, err
		return nil, false
	}
	w.lists[kind] = objects
	w.p.ownerLists.Put(w.scope(), key, objects)
	return objects, true
}

// ownerPageSizes are the page sizes a list is read with. The next is tried when
// an answer is too large to carry.
var ownerPageSizes = []int{500, 100, 10}

// maxOwnerPages bounds one namespace's list of one kind.
const maxOwnerPages = 100

func (p *Proxy) listMetadata(ctx context.Context, cluster *db.Cluster, namespace, kind string) (map[string]objectMeta, *CallError) {
	listed := listedKinds[kind]
	base := namespacedPath(listed.group, listed.version, namespace, listed.resource)
	objects, token, size := map[string]objectMeta{}, "", 0
	for page := 0; page < maxOwnerPages; {
		query := url.Values{"limit": {strconv.Itoa(ownerPageSizes[size])}}
		if token != "" {
			query.Set("continue", token)
		}
		resp, err := p.readMetadata(ctx, cluster, base+"?"+query.Encode(), true)
		if err != nil {
			if err.TooLarge && size+1 < len(ownerPageSizes) {
				size++
				continue
			}
			return nil, err
		}
		if resp.Status != http.StatusOK {
			return nil, &CallError{Status: http.StatusBadGateway,
				Message: "the cluster answered " + strconv.Itoa(resp.Status) + " for its list of " + listed.resource}
		}
		var list metav1.PartialObjectMetadataList
		if json.Unmarshal(resp.Body, &list) != nil {
			return nil, &CallError{Status: http.StatusBadGateway, Message: "the cluster's list of " + listed.resource + " could not be read"}
		}
		for _, item := range list.Items {
			meta := metaOf(kind, listed.group, item.ObjectMeta)
			objects[meta.UID] = meta
		}
		if token = list.Continue; token == "" {
			return objects, nil
		}
		page++
	}
	return nil, &CallError{Status: http.StatusBadGateway, Message: "the namespace has more " + listed.resource + " than kubemg reads"}
}

const (
	metadataAccept     = "application/json;as=PartialObjectMetadata;g=meta.k8s.io;v=v1"
	metadataListAccept = "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1"
)

// readMetadata reads under kubemg's own identity.
func (p *Proxy) readMetadata(ctx context.Context, cluster *db.Cluster, path string, list bool) (*Response, *CallError) {
	accept := metadataAccept
	if list {
		accept = metadataListAccept
	}
	return p.readAsReader(ctx, cluster, path, accept)
}

func (p *Proxy) readAsReader(ctx context.Context, cluster *db.Cluster, path, accept string) (*Response, *CallError) {
	grant := db.UserClusterAccess{ClusterID: cluster.ID, K8sRole: db.K8sRoleClusterAdmin}
	resp, err := p.call(ctx, applicationReader, cluster, grant, http.MethodGet, path, accept, nil, nil, nil)
	return resp, asCallError(err)
}

// CallMetadata is Call for a list of which only the metadata is wanted. The
// cluster leaves the contents out, so they are never here to leak.
func (p *Proxy) CallMetadata(ctx context.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, path string,
) (*Response, error) {
	return p.call(ctx, user, cluster, grant, http.MethodGet, path, metadataListAccept, nil, nil, nil)
}

func namespacedPath(group, version, namespace, resource string) string {
	root := "/apis/" + group + "/" + version
	if group == "" {
		root = "/api/" + version
	}
	return root + "/namespaces/" + url.PathEscape(namespace) + "/" + resource
}

// pathPart is what one part of an owner's address may look like. The reference
// was written by whoever made the object, and it becomes a path.
var pathPart = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.:]*[A-Za-z0-9])?$`)

// path is where a reference is read. A kind kubemg does not know is looked up in
// the cluster's own discovery, which is how an operator's resource is found.
func (w *ownerWalk) path(ctx context.Context, ref ownerRef) (string, bool) {
	if !pathPart.MatchString(ref.Name) || !pathPart.MatchString(ref.Version) ||
		(ref.Group != "" && !pathPart.MatchString(ref.Group)) {
		return "", false
	}
	if kind, ok := listedKinds[ref.Kind]; ok && kind.group == ref.Group && kind.version == ref.Version {
		return namespacedPath(kind.group, kind.version, w.namespace, kind.resource) + "/" + ref.Name, true
	}
	root := "/apis/" + ref.Group + "/" + ref.Version
	if ref.Group == "" {
		root = "/api/" + ref.Version
	}
	if _, known := w.p.absent.Get(w.scope() + root); known {
		return "", false
	}
	served, ok := w.p.discovered.Get(w.scope() + root)
	if !ok {
		resp, err := w.p.readAsReader(ctx, w.cluster, root, "application/json")
		if err != nil {
			w.failed = err
			return "", false
		}
		if resp.Status == http.StatusNotFound {
			w.p.absent.Put(w.scope(), w.scope()+root, true)
		}
		if resp.Status != http.StatusOK || json.Unmarshal(resp.Body, &served) != nil {
			return "", false
		}
		w.p.discovered.Put(w.scope(), w.scope()+root, served)
	}
	at := slices.IndexFunc(served.APIResources, func(one metav1.APIResource) bool {
		return one.Kind == ref.Kind && !strings.Contains(one.Name, "/")
	})
	if at < 0 || !pathPart.MatchString(served.APIResources[at].Name) {
		return "", false
	}
	resource := served.APIResources[at]
	if resource.Namespaced {
		return root + "/namespaces/" + url.PathEscape(w.namespace) + "/" + resource.Name + "/" + ref.Name, true
	}
	return root + "/" + resource.Name + "/" + ref.Name, true
}

// targetOwns reports whether a target is what a top object belongs to. The
// namespace is the target's as much as the name is. A release installed beside the
// object comes before a target naming the object, so the two can never be in
// different applications, even when the release took the object over later.
func targetOwns(target db.ApplicationTarget, clusterID uint, namespace string, top objectMeta) bool {
	if target.ClusterID != clusterID || target.Namespace != namespace {
		return false
	}
	switch target.Kind {
	case db.TargetHelmRelease:
		return top.Release != "" && top.Release == target.Value && top.ReleaseNamespace == target.Namespace
	case db.TargetObject:
		return top.Namespace == namespace && (top.Helm == helmNone || top.Helm == helmElsewhere) &&
			db.ObjectTarget(top.Kind, top.Group, top.Name) == target.Value
	case db.TargetLabel:
		// An object of no namespace is shared by all of them, and one whose
		// release cannot be said may be another application's.
		key, want, ok := strings.Cut(target.Value, "=")
		value, labelled := top.Labels[key]
		return ok && labelled && want != "" && value == want && top.Namespace == namespace && top.Helm != helmUnclear
	}
	return false
}

// claim is how an application comes to own an object.
type claim int

const (
	claimNone claim = iota
	// claimLabel counts only when no other application has a claim of any kind.
	claimLabel
	// claimNamed is a release or an object by its name. No two applications can
	// have one on the same object.
	claimNamed
)

func claimOf(targets []db.ApplicationTarget, clusterID uint, namespace string, top objectMeta) claim {
	best := claimNone
	for _, target := range targets {
		if !targetOwns(target, clusterID, namespace, top) {
			continue
		}
		if target.Kind != db.TargetLabel {
			return claimNamed
		}
		best = claimLabel
	}
	return best
}

// grantOwns reports whether access to an application reaches a top object. Two
// applications that match it by label both lose it: to choose one would show an
// object to people its other application never chose. What the others have must
// have been looked up, or a label reaches nothing.
func grantOwns(grant db.ApplicationGrant, clusterID uint, namespace string, top objectMeta) bool {
	switch claimOf(grant.Targets, clusterID, namespace, top) {
	case claimNamed:
		return true
	case claimLabel:
		return grant.Rivals != nil && claimOf(grant.Rivals, clusterID, namespace, top) == claimNone
	}
	return false
}

// owningGrant picks, among what a person holds, the access that reaches a top
// object: the strongest, when a release and an object target both do.
func owningGrant(grants []db.ApplicationGrant, clusterID uint, namespace string, top objectMeta) (db.ApplicationGrant, bool) {
	var best db.ApplicationGrant
	found := false
	for _, grant := range grants {
		if grant.ClusterID != clusterID || !grantOwns(grant, clusterID, namespace, top) {
			continue
		}
		if !found || (best.Level != db.ApplicationLevelViewer && grant.Level == db.ApplicationLevelViewer) {
			best, found = grant, true
		}
	}
	return best, found
}

// TopObject is an object nothing controls, as the candidates page names it.
type TopObject struct {
	Kind, Group, Name, Namespace string
	Release, ReleaseNamespace    string
	helm                         helmClaim
	labels                       map[string]string
}

func (m objectMeta) asTop() TopObject {
	return TopObject{Kind: m.Kind, Group: m.Group, Name: m.Name, Namespace: m.Namespace,
		Release: m.Release, ReleaseNamespace: m.ReleaseNamespace, helm: m.Helm, labels: m.Labels}
}

func (o TopObject) meta() objectMeta {
	return objectMeta{Kind: o.Kind, Group: o.Group, Namespace: o.Namespace, Name: o.Name,
		Release: o.Release, ReleaseNamespace: o.ReleaseNamespace, Helm: o.helm, Labels: o.labels}
}

// Owned reports whether any of these targets matches the object. It is the
// proxy's own decision, so what is offered and saved is what then gives access.
// Whether another application takes it away again is Application's to say.
func (o TopObject) Owned(clusterID uint, targets []db.ApplicationTarget) bool {
	return claimOf(targets, clusterID, o.Namespace, o.meta()) != claimNone
}

// Application is the one application an object belongs to, or nil: the one that
// names it, or else the only one whose label it carries. It is grantOwns, asked
// of every application at once.
func (o TopObject) Application(clusterID uint, apps []db.Application) *db.Application {
	var labelled []*db.Application
	for i := range apps {
		switch claimOf(apps[i].Targets, clusterID, o.Namespace, o.meta()) {
		case claimNamed:
			return &apps[i]
		case claimLabel:
			labelled = append(labelled, &apps[i])
		}
	}
	if len(labelled) != 1 {
		return nil
	}
	return labelled[0]
}

// TargetTop finds what stands at the top of the object a target names, which is
// where a Helm release says what is its own.
func (p *Proxy) TargetTop(ctx context.Context, cluster *db.Cluster, target db.ApplicationTarget) (TopObject, *CallError) {
	kindAndGroup, name, _ := strings.Cut(target.Value, "/")
	kind, group, _ := strings.Cut(kindAndGroup, ".")
	walk := p.newOwnerWalk(cluster, target.Namespace)
	versions, refused := p.servedVersions(ctx, cluster, kind, group)
	if refused != nil {
		return TopObject{}, refused
	}
	missing := &CallError{Status: http.StatusBadRequest, Message: "there is no " + target.Value + " in " + target.Namespace}
	for _, version := range versions {
		path, ok := walk.path(ctx, ownerRef{Kind: kind, Group: group, Version: version, Name: name})
		if !ok {
			if walk.failed != nil {
				return TopObject{}, walk.failed
			}
			continue
		}
		resp, refused := p.readMetadata(ctx, cluster, path, false)
		if refused != nil {
			return TopObject{}, refused
		}
		if resp.Status == http.StatusNotFound {
			return TopObject{}, missing
		}
		var object metav1.PartialObjectMetadata
		if resp.Status != http.StatusOK || json.Unmarshal(resp.Body, &object) != nil {
			return TopObject{}, &CallError{Status: http.StatusBadGateway,
				Message: "the cluster answered " + strconv.Itoa(resp.Status) + " for " + target.Value}
		}
		if object.Namespace != target.Namespace {
			return TopObject{}, missing
		}
		top, ok := walk.top(ctx, metaOf(kind, group, object.ObjectMeta))
		if !ok {
			message := "the owners of " + target.Value + " could not be followed"
			if walk.failed != nil {
				message += ": " + walk.failed.Message
			}
			return TopObject{}, &CallError{Status: http.StatusBadGateway, Message: message}
		}
		return top.asTop(), nil
	}
	return TopObject{}, missing
}

// servedVersions are the versions a kind may be read at, the cluster's preferred
// one first. A target names a group and no version.
func (p *Proxy) servedVersions(ctx context.Context, cluster *db.Cluster, kind, group string) ([]string, *CallError) {
	if known, ok := listedKinds[kind]; ok && known.group == group {
		return []string{known.version}, nil
	}
	if group == "" {
		return []string{"v1"}, nil
	}
	if !pathPart.MatchString(group) {
		return nil, nil
	}
	resp, refused := p.readAsReader(ctx, cluster, "/apis/"+group, "application/json")
	if refused != nil {
		return nil, refused
	}
	if resp.Status == http.StatusNotFound {
		return nil, nil
	}
	var served metav1.APIGroup
	if resp.Status != http.StatusOK || json.Unmarshal(resp.Body, &served) != nil {
		return nil, &CallError{Status: http.StatusBadGateway,
			Message: "the cluster answered " + strconv.Itoa(resp.Status) + " for the API group " + group}
	}
	versions := []string{served.PreferredVersion.Version}
	for _, one := range served.Versions {
		versions = append(versions, one.Version)
	}
	return slices.DeleteFunc(versions, func(version string) bool { return version == "" }), nil
}

// TopObjects lists what stands at the top of everything running in a namespace.
// The error says what could not be read; the objects are then those that could.
func (p *Proxy) TopObjects(ctx context.Context, cluster *db.Cluster, namespace string) ([]TopObject, *CallError) {
	walk := p.newOwnerWalk(cluster, namespace)
	found := map[string]TopObject{}
	for _, kind := range []string{"Deployment", "StatefulSet", "DaemonSet", "CronJob", "Job", "ReplicaSet", "Pod"} {
		objects, ok := walk.list(ctx, kind)
		if !ok {
			continue
		}
		for _, object := range objects {
			top, ok := walk.top(ctx, object)
			if !ok || top.Namespace == "" {
				// An owner that is gone, or one no namespace holds: a node's own
				// pods. Neither can be a target.
				continue
			}
			found[top.UID] = top.asTop()
		}
	}
	out := make([]TopObject, 0, len(found))
	for _, object := range found {
		out = append(out, object)
	}
	slices.SortFunc(out, func(a, b TopObject) int {
		return strings.Compare(a.Kind+"."+a.Group+"/"+a.Name, b.Kind+"."+b.Group+"/"+b.Name)
	})
	return out, walk.failed
}
