package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"helm.sh/helm/v3/pkg/chartutil"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/helm"
)

/*
 * Writing a rendered chart into a cluster.
 *
 * Everything in this file is the answer to one question: what does KubeMG do
 * that `helm install` would have done, and what does it deliberately not do.
 *
 * **The objects go down the same tunnel as everything else, one at a time.**
 * There is no batch route and no privileged path. Each object is a `get` and
 * then a `create` or an `update`, impersonated as the caller, decided by the
 * target cluster's own RBAC, and each earns its own audit record — so an
 * install of a forty-object chart is forty rows naming forty objects, which is
 * what makes "who installed cert-manager here" a question the audit trail
 * answers. It also means a `view` grant cannot install anything, without a line
 * of code here saying so.
 *
 * **The manifest editor's deny list does not apply.** `notCreatable` refuses
 * four RBAC kinds and Node from a hand-typed manifest, on the argument that
 * KubeMG should not be how a cluster's RBAC gets authored. A chart is the
 * opposite case: cert-manager, ingress-nginx and every operator worth installing
 * ship a ServiceAccount, a ClusterRole and a binding, and refusing those would
 * leave the install button able to install nothing anyone wants. What decides
 * here is what decides for `kubectl apply`: the cluster's RBAC, answering an
 * impersonated request.
 *
 * **A namespace-scoped grant cannot install a chart that reaches outside it.**
 * This is checked *before* the first write rather than discovered on object
 * nineteen — a refused install must leave nothing behind, and a scoped
 * developer installing a chart with a ClusterRole in it has to be told that up
 * front. Cluster-scoped objects are refused outright for a scoped grant, the
 * same rule `requireClusterScope` applies to a list.
 *
 * **A failure stops the run.** Helm's `--atomic` rolls back; there is no
 * rollback here, because rolling back a partial install means deleting objects
 * this run created and that is a destructive act taken on a caller's behalf
 * without their asking. So the run stops at the first refusal, the release is
 * recorded as `failed`, and the report says exactly which objects were written
 * and which were not — which is the state `helm install` without `--atomic`
 * leaves too, and is the one an operator can act on.
 */

// applyAction is what happened to one object.
const (
	actionCreated    = "created"
	actionConfigured = "configured"
	actionUnchanged  = "unchanged"
	actionDeleted    = "deleted"
	actionFailed     = "failed"
	actionSkipped    = "skipped"
)

// objectReport is one line of the report an install answers with. It names the
// object in the cluster's own vocabulary and, when something refused it, in the
// cluster's own words.
type objectReport struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	Source    string `json:"source,omitempty"`
	Action    string `json:"action"`
	Hook      bool   `json:"hook,omitempty"`
	Message   string `json:"message,omitempty"`
	// refused is set when the object was refused, by the cluster or by KubeMG,
	// rather than failing some other way.
	refused bool
}

// callRefused reports whether a call was refused rather than failed.
func callRefused(resp *bastion.Response, err error) bool {
	var call *bastion.CallError
	if errors.As(err, &call) {
		return call.Status == http.StatusForbidden
	}
	return err == nil && resp.Status == http.StatusForbidden
}

// apiResource is what discovery says about one kind: the plural the API server
// serves it under, and whether it lives in a namespace.
type apiResource struct {
	Plural     string
	Namespaced bool
}

/* ------------------------------------------------------------- discovery --- */

// clusterDiscovery is one read of what the target cluster serves, used twice.
//
// It is one pass rather than two because the answer to both questions is in the
// same document. Rendering needs `.Capabilities.APIVersions`, which charts use
// to decide whether to emit an Ingress or an OpenShift Route and which is a set
// of `group/version` and `group/version/Kind` strings. Writing needs the plural
// resource name for each kind, because an object carries its Kind and an API
// path carries the plural, and nothing but the API server knows the mapping —
// `Ingress` is `ingresses` and `Endpoints` is `endpoints`, and no pluralisation
// rule gets both right.
//
// It costs one call per served group-version, which on an ordinary cluster is
// around thirty small reads. They are impersonated and audited like everything
// else, which is the right trade: discovery is what the `helm` CLI does on every
// invocation too, and the alternative — guessing plurals — is wrong on exactly
// the kinds an operator cannot debug.
type clusterDiscovery struct {
	capabilities *chartutil.Capabilities
	// resources is groupVersion -> Kind -> resource.
	resources map[string]map[string]apiResource
}

// resolve finds how one kind is addressed.
func (d *clusterDiscovery) resolve(apiVersion, kind string) (apiResource, error) {
	kinds, ok := d.resources[apiVersion]
	if !ok {
		return apiResource{}, fmt.Errorf("this cluster does not serve %s", apiVersion)
	}
	resource, ok := kinds[kind]
	if !ok {
		return apiResource{}, fmt.Errorf("this cluster does not serve %s in %s - "+
			"if the chart installs a CRD and an instance of it, the definition has to be "+
			"established before the instance can be written", kind, apiVersion)
	}
	return resource, nil
}

// crdDefinition is the part of a CustomResourceDefinition that says how its
// kind is addressed.
type crdDefinition struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Group string `json:"group"`
		Scope string `json:"scope"`
		Names struct {
			Kind   string `json:"kind"`
			Plural string `json:"plural"`
		} `json:"names"`
		Versions []struct {
			Name   string `json:"name"`
			Served bool   `json:"served"`
		} `json:"versions"`
	} `json:"spec"`
}

const crdAPIVersion = "apiextensions.k8s.io/v1"

/*
 * declareChartCRDs teaches discovery the kinds a chart defines in the same run.
 *
 * A chart that ships a CRD and an instance of it is the ordinary case — Trivy
 * Operator's compliance specs, cert-manager's issuers in an umbrella chart —
 * and Helm handles it by installing `crds/` first and re-reading discovery.
 * Here the plural and scope are read from the definition itself, which is
 * asking the authority rather than pluralising: the API server will serve the
 * kind under exactly the `names.plural` the CRD declares. A kind the cluster
 * already serves keeps the cluster's answer.
 *
 * What comes back is, per declared kind, the CRD that has to be established
 * before an instance can be written — apply waits for it.
 */
func (d *clusterDiscovery) declareChartCRDs(objects []helm.Object) map[string]string {
	declared := map[string]string{}
	for _, object := range objects {
		if object.Kind != "CustomResourceDefinition" || object.APIVersion != crdAPIVersion {
			continue
		}
		var crd crdDefinition
		if err := json.Unmarshal(object.Document, &crd); err != nil {
			continue
		}
		spec := crd.Spec
		if spec.Group == "" || spec.Names.Kind == "" || spec.Names.Plural == "" || crd.Metadata.Name == "" {
			continue
		}
		for _, version := range spec.Versions {
			if !version.Served || version.Name == "" {
				continue
			}
			groupVersion := spec.Group + "/" + version.Name
			if _, served := d.resources[groupVersion][spec.Names.Kind]; served {
				continue
			}
			if d.resources == nil {
				d.resources = map[string]map[string]apiResource{}
			}
			if d.resources[groupVersion] == nil {
				d.resources[groupVersion] = map[string]apiResource{}
			}
			d.resources[groupVersion][spec.Names.Kind] = apiResource{
				Plural: spec.Names.Plural, Namespaced: spec.Scope != "Cluster",
			}
			declared[groupVersion+"|"+spec.Names.Kind] = crd.Metadata.Name
		}
	}
	return declared
}

// crdEstablishTimeout bounds how long a run waits for a definition it just
// wrote before writing an instance of it. A variable so a test can shorten it.
var crdEstablishTimeout = 30 * time.Second

func crdPath(name string) string {
	return "/apis/" + crdAPIVersion + "/customresourcedefinitions/" + url.PathEscape(name)
}

// waitForCRD polls a definition until the API server reports it Established —
// Helm's own wait after `crds/`. Without it the first instance races the
// definition and gets a 404 the operator cannot read.
func (s *server) waitForCRD(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, name string,
) error {
	path := crdPath(name)
	deadline := time.Now().Add(crdEstablishTimeout)
	for {
		resp, err := s.proxy.Call(c.Request.Context(), user, cluster, grant, http.MethodGet, path, nil, nil)
		if err != nil {
			return errors.New(callFailureMessage(err))
		}
		if resp.Status >= 200 && resp.Status < 300 {
			var crd struct {
				Status struct {
					Conditions []struct {
						Type   string `json:"type"`
						Status string `json:"status"`
					} `json:"conditions"`
				} `json:"status"`
			}
			if json.Unmarshal(resp.Body, &crd) == nil {
				for _, condition := range crd.Status.Conditions {
					if condition.Type == "Established" && condition.Status == "True" {
						return nil
					}
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the definition %s was written but the cluster had not established it after %s",
				name, crdEstablishTimeout)
		}
		select {
		case <-c.Request.Context().Done():
			return c.Request.Context().Err()
		case <-time.After(time.Second):
		}
	}
}

// discoverCluster reads what the cluster serves.
func (s *server) discoverCluster(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess,
) (*clusterDiscovery, bool) {
	version, ok := s.clusterKubeVersion(c, user, cluster, grant)
	if !ok {
		return nil, false
	}

	groupVersions, ok := s.clusterGroupVersions(c, user, cluster, grant)
	if !ok {
		return nil, false
	}

	discovery := &clusterDiscovery{resources: make(map[string]map[string]apiResource, len(groupVersions))}
	versions := make([]string, 0, len(groupVersions)*8)

	for _, groupVersion := range groupVersions {
		kinds, ok := s.clusterResources(c, user, cluster, grant, groupVersion)
		if !ok {
			// A group-version the caller may not read, or one whose aggregated
			// API server is down, is not a failed install: the chart probably
			// does not use it, and if it does the write will say so by name.
			// A whole discovery that fails is a different matter and is caught
			// by the two reads above.
			continue
		}
		discovery.resources[groupVersion] = kinds
		versions = append(versions, groupVersion)
		for kind := range kinds {
			versions = append(versions, groupVersion+"/"+kind)
		}
	}

	discovery.capabilities = &chartutil.Capabilities{
		KubeVersion: *version,
		APIVersions: chartutil.VersionSet(versions),
		HelmVersion: chartutil.DefaultCapabilities.HelmVersion,
	}
	return discovery, true
}

// clusterKubeVersion reads `/version`, which is what `.Capabilities.KubeVersion`
// reports and what a chart's `kubeVersion` constraint is checked against.
func (s *server) clusterKubeVersion(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess,
) (*chartutil.KubeVersion, bool) {
	resp, ok := s.callResourceWith(c, user, cluster, grant,
		http.MethodGet, "/version", nil, "the cluster's version could not be read")
	if !ok {
		return nil, false
	}
	if resp.Status < 200 || resp.Status >= 300 {
		c.JSON(resp.Status, gin.H{"error": kubeErrorMessage(resp.Body, resp.Status)})
		return nil, false
	}

	var reported struct {
		Major      string `json:"major"`
		Minor      string `json:"minor"`
		GitVersion string `json:"gitVersion"`
	}
	if err := json.Unmarshal(resp.Body, &reported); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "the cluster's version could not be read"})
		return nil, false
	}

	version, err := helm.KubeVersionOf(reported.Major, reported.Minor, reported.GitVersion)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return nil, false
	}
	return version, true
}

// clusterGroupVersions lists every group-version the cluster serves: the core
// one, which `/apis` does not include, and the rest.
func (s *server) clusterGroupVersions(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess,
) ([]string, bool) {
	resp, ok := s.callResourceWith(c, user, cluster, grant,
		http.MethodGet, "/apis", nil, "the cluster's API list could not be read")
	if !ok {
		return nil, false
	}
	if resp.Status < 200 || resp.Status >= 300 {
		c.JSON(resp.Status, gin.H{"error": kubeErrorMessage(resp.Body, resp.Status)})
		return nil, false
	}

	var groups struct {
		Groups []struct {
			Versions []struct {
				GroupVersion string `json:"groupVersion"`
			} `json:"versions"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(resp.Body, &groups); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "the cluster's API list could not be read"})
		return nil, false
	}

	// The core group is served at /api/v1 and is absent from /apis. A chart that
	// renders a ConfigMap — which is to say every chart — needs it.
	versions := []string{"v1"}
	for _, group := range groups.Groups {
		for _, version := range group.Versions {
			if version.GroupVersion != "" && !slices.Contains(versions, version.GroupVersion) {
				versions = append(versions, version.GroupVersion)
			}
		}
	}
	return versions, true
}

// clusterResources reads one group-version's resource list.
func (s *server) clusterResources(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, groupVersion string,
) (map[string]apiResource, bool) {
	resp, err := s.proxy.Call(c.Request.Context(), user, cluster, grant,
		http.MethodGet, discoveryPath(groupVersion), nil, nil)
	if err != nil || resp.Status < 200 || resp.Status >= 300 {
		return nil, false
	}

	var list struct {
		Resources []struct {
			Name       string `json:"name"`
			Kind       string `json:"kind"`
			Namespaced bool   `json:"namespaced"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(resp.Body, &list); err != nil {
		return nil, false
	}

	kinds := make(map[string]apiResource, len(list.Resources))
	for _, resource := range list.Resources {
		// Subresources arrive in the same list as `deployments/scale`. They are
		// not addressable as objects and would shadow the kind they belong to.
		if strings.Contains(resource.Name, "/") || resource.Kind == "" {
			continue
		}
		if _, taken := kinds[resource.Kind]; taken {
			continue
		}
		kinds[resource.Kind] = apiResource{Plural: resource.Name, Namespaced: resource.Namespaced}
	}
	return kinds, true
}

// discoveryPath is where a group-version publishes what it serves.
func discoveryPath(groupVersion string) string {
	if !strings.Contains(groupVersion, "/") {
		return "/api/" + groupVersion
	}
	return "/apis/" + groupVersion
}

/* ------------------------------------------------------------ addressing --- */

// objectPath renders where one object lives, and objectCollection where its kind
// is created. They are built from validated components rather than assembled
// from anything a caller typed: the group-version and kind came from the
// cluster's own discovery, the plural from the same document, and the name and
// namespace are path-escaped.
func objectCollection(apiVersion string, resource apiResource, namespace string) string {
	root := "/apis/" + apiVersion
	if !strings.Contains(apiVersion, "/") {
		root = "/api/" + apiVersion
	}
	if resource.Namespaced {
		return fmt.Sprintf("%s/namespaces/%s/%s", root, url.PathEscape(namespace), resource.Plural)
	}
	return root + "/" + resource.Plural
}

func objectPath(apiVersion string, resource apiResource, namespace, name string) string {
	return objectCollection(apiVersion, resource, namespace) + "/" + url.PathEscape(name)
}

/* ----------------------------------------------------------------- plan --- */

// applyPlan is a rendered release checked against the caller's grant, before
// anything has been written.
type applyPlan struct {
	discovery *clusterDiscovery
	// objects is what will be written, in order: CRDs, pre-install hooks, the
	// release proper, post-install hooks.
	objects []helm.Object
	// removals is what the previous revision wrote and this one does not. Empty
	// for an install.
	removals []helm.Object
	// release and namespace are what the ownership metadata names. They are on
	// the plan rather than threaded through every call because every object in
	// one run belongs to the same release, by definition.
	release   string
	namespace string
	// declared maps a kind the chart defines in this run (groupVersion|Kind) to
	// the CRD that defines it, so apply can wait for the definition first.
	declared map[string]string
	// unproven is set when KubeMG sees no role that writes anywhere this run
	// does, and leaves the answer to the cluster. See mayWriteRelease.
	unproven bool
}

// planApply resolves every object against discovery and the grant, and refuses
// the whole run rather than writing a prefix of it.
//
// The refusals are the ones a grant earns, and they are deliberately
// pre-flight. A chart is not a manifest an operator wrote — they may have no
// idea it contains a ClusterRole until it is refused — so being told before the
// first write, with the object named, is the difference between a message they
// can act on and a half-installed release.
//
// superseded is the Secret of the revision this run replaces, "" for an install.
func (s *server) planApply(c *gin.Context, user *db.User, cluster *db.Cluster, discovery *clusterDiscovery,
	grant db.UserClusterAccess, rendered *helm.Rendered, previous []helm.Object,
	release, namespace, superseded string,
) (*applyPlan, bool) {
	plan := &applyPlan{discovery: discovery, release: release, namespace: namespace}
	plan.objects = append(plan.objects, rendered.CRDs...)
	plan.objects = append(plan.objects, rendered.PreInstall...)
	plan.objects = append(plan.objects, rendered.Objects...)
	plan.objects = append(plan.objects, rendered.PostInstall...)

	// A CRD's own instances are the ordinary case: the chart installs the
	// definition in this same run, so the kind is not served yet. The
	// definition says how it will be addressed; see declareChartCRDs.
	plan.declared = discovery.declareChartCRDs(plan.objects)

	allowed := grant.NamespaceList()
	for _, object := range plan.objects {
		resource, err := discovery.resolve(object.APIVersion, object.Kind)
		if err != nil {
			// A kind neither the cluster nor the chart defines is refused rather
			// than guessed at, because writing to a path this invented would be
			// a 404 the operator cannot read.
			c.JSON(http.StatusConflict, gin.H{
				"error": fmt.Sprintf("%s (%s) cannot be written: %s", object.Ref(), object.Source, err),
			})
			return nil, false
		}
		if len(allowed) > 0 && !resource.Namespaced {
			c.JSON(http.StatusForbidden, gin.H{
				"error": fmt.Sprintf("this chart installs %s, which is cluster-scoped, and your "+
					"access to this cluster is limited to %s", object.Ref(), strings.Join(allowed, ", ")),
			})
			return nil, false
		}
		if len(allowed) > 0 && !slices.Contains(allowed, object.Namespace) {
			c.JSON(http.StatusForbidden, gin.H{
				"error": fmt.Sprintf("this chart installs %s into namespace %s, which is outside "+
					"your granted scope", object.Ref(), object.Namespace),
			})
			return nil, false
		}
	}

	plan.removals = removalsOf(previous, plan.objects)

	unproven, ok := mayWriteRelease(c, cluster, grant, discovery, namespace, plan.objects, plan.removals)
	if !ok {
		return nil, false
	}
	plan.unproven = unproven
	if !s.mayApply(c, user, cluster, grant, plan, originalOf(previous), superseded) {
		return nil, false
	}
	return plan, true
}

/*
 * mayApply asks the proxy, before the first write, for its own refusal of every
 * call the run will make. mayWriteRelease looks at roles; this is the rest of
 * what KubeMG refuses and so knows beforehand - the agent's namespace and the
 * guardrails above all, which a cluster-wide edit meets too.
 *
 * Whether an object is created, updated or left alone is not known until it is
 * read. So one is read here only when KubeMG would refuse to write it, and a
 * guarded object that the run does not change does not stop the run.
 */
func (s *server) mayApply(c *gin.Context, user *db.User, cluster *db.Cluster, grant db.UserClusterAccess,
	plan *applyPlan, original map[string][]byte, superseded string,
) bool {
	if !s.mayCall(c, user, cluster, grant, recordCalls(plan.namespace, superseded)) {
		return false
	}
	calls := []plannedCall{}
	for _, object := range plan.objects {
		resource, err := plan.discovery.resolve(object.APIVersion, object.Kind)
		if err != nil {
			continue // planApply has refused it.
		}
		if crd, ok := plan.declared[object.APIVersion+"|"+object.Kind]; ok {
			calls = append(calls, plannedCall{"CustomResourceDefinition/" + crd, http.MethodGet, crdPath(crd)})
		}
		namespace := object.Namespace
		if !resource.Namespaced {
			namespace = ""
		}
		at := objectPath(object.APIVersion, resource, namespace, object.Name)
		read := plannedCall{object.Ref(), http.MethodGet, at}
		create := plannedCall{object.Ref(), http.MethodPost, objectCollection(object.APIVersion, resource, namespace)}
		update := plannedCall{object.Ref(), http.MethodPut, at}
		refused := func(call plannedCall) bool {
			return s.proxy.Refusal(user, cluster, grant, call.method, call.path) != nil
		}
		calls = append(calls, read)
		if refused(read) || (!refused(create) && !refused(update)) {
			continue
		}
		write, _, err := s.objectWrite(c, user, cluster, grant, resource, object,
			original[object.APIVersion+"|"+object.Ref()], plan.release, plan.namespace)
		switch {
		case err != nil:
			// It cannot be told which it would be, so both have to be allowed.
			calls = append(calls, create, update)
		case write.method != "":
			calls = append(calls, plannedCall{object.Ref(), write.method, write.path})
		}
	}
	return s.mayCall(c, user, cluster, grant, append(calls, removalCalls(plan.discovery, plan.removals)...))
}

// plannedCall is one call a run is going to make, and the object it is about.
type plannedCall struct{ what, method, path string }

// mayCall answers the request with KubeMG's own refusal of the first call that
// has one, and reports whether none has.
func (s *server) mayCall(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, calls []plannedCall,
) bool {
	for _, call := range calls {
		if refused := s.proxy.Refusal(user, cluster, grant, call.method, call.path); refused != nil {
			told := *refused
			told.Message = "nothing was changed: " + call.what + " would be refused - " + refused.Message
			writeCallError(c, &told, "")
			return false
		}
	}
	return true
}

// recordCalls are the writes that keep a release's history: the new revision,
// and the mark on the one it replaces.
func recordCalls(namespace, superseded string) []plannedCall {
	calls := []plannedCall{{"the release's own record", http.MethodPost, releaseSecretsPath(namespace)}}
	if superseded != "" {
		calls = append(calls, plannedCall{"Secret/" + superseded, http.MethodPut, releaseSecretPath(namespace, superseded)})
	}
	return calls
}

// releaseSecretsPath is where a revision is stored, releaseSecretPath one that is.
func releaseSecretsPath(namespace string) string {
	return "/api/v1/namespaces/" + url.PathEscape(namespace) + "/secrets"
}

func releaseSecretPath(namespace, name string) string {
	return releaseSecretsPath(namespace) + "/" + url.PathEscape(name)
}

// removalCalls are the deletes of a set of objects. One whose kind the cluster
// no longer serves is not deleted; see removeObject.
func removalCalls(discovery *clusterDiscovery, objects []helm.Object) []plannedCall {
	calls := []plannedCall{}
	for _, object := range objects {
		if resource, err := discovery.resolve(object.APIVersion, object.Kind); err == nil {
			calls = append(calls, plannedCall{object.Ref(), http.MethodDelete, removalPath(resource, object)})
		}
	}
	return calls
}

// removalPath is the delete of one object.
func removalPath(resource apiResource, object helm.Object) string {
	return objectPath(object.APIVersion, resource, object.Namespace, object.Name) + "?propagationPolicy=Background"
}

// mayWriteRelease refuses, before the first write, a run the caller's access can
// only do part of. It looks at the release's own record in its namespace, every
// object, and everything to be removed, and asks for the access at each place:
// edit where the release lives says nothing about a namespace its chart reaches
// into.
//
// Access that can write at none of them is not refused here. Somebody may be
// bound to more inside the cluster, which KubeMG cannot see, so the run goes
// ahead as unproven: the cluster decides at the first write, and a refusal there
// ends the run with nothing changed. See applyPlan.unproven.
func mayWriteRelease(c *gin.Context, cluster *db.Cluster, grant db.UserClusterAccess,
	discovery *clusterDiscovery, release string, sets ...[]helm.Object,
) (unproven, ok bool) {
	type write struct{ what, namespace string }
	planned := []write{{"the release's own record", release}}
	for _, object := range slices.Concat(sets...) {
		namespace := object.Namespace
		if resource, err := discovery.resolve(object.APIVersion, object.Kind); err == nil && !resource.Namespaced {
			namespace = ""
		}
		planned = append(planned, write{object.Ref(), namespace})
	}
	refused := slices.IndexFunc(planned, func(w write) bool { return !canWriteIn(grant, cluster, w.namespace) })
	if refused < 0 {
		return false, true
	}
	if !slices.ContainsFunc(planned, func(w write) bool { return canWriteIn(grant, cluster, w.namespace) }) {
		return true, true
	}

	where, role := "on the cluster itself", "you have no access"
	if namespace := planned[refused].namespace; namespace != "" {
		where = "in namespace " + namespace
	}
	if here, held := grant.At(planned[refused].namespace); held {
		role = "your access is " + cmp.Or(here.K8sRole, db.K8sRoleView) + ", which cannot write"
	}
	c.JSON(http.StatusForbidden, gin.H{"error": fmt.Sprintf(
		"nothing was changed: this would write %s, and %s %s", planned[refused].what, where, role)})
	return false, false
}

// canWriteIn reports whether a grant may be able to write in a namespace, or on
// the cluster itself when none is named: by its role there, or by a team group
// the cluster is really told about there. A team can be bound to more than the
// role shows, so the cluster is left to decide for it.
func canWriteIn(grant db.UserClusterAccess, cluster *db.Cluster, namespace string) bool {
	if canEdit(grant, namespace) {
		return true
	}
	here, _ := grant.At(namespace)
	teams, _ := bastion.TeamGroups(here, cluster)
	return len(teams) > 0
}

// refusedAtOnce answers an unproven run that the cluster refused before it had
// changed anything, and reports whether it did. No revision is recorded: a
// failed one would describe a release that was never begun. created is what an
// install did to its namespace, nil when it was not asked to create one.
func (r applyResult) refusedAtOnce(c *gin.Context, plan *applyPlan, created *objectReport) bool {
	if !plan.unproven || r.Failed == nil || !r.Failed.refused || changedAnything(r.Reports) {
		return false
	}
	writeRefusedAtOnce(c, *r.Failed, created)
	return true
}

func writeRefusedAtOnce(c *gin.Context, report objectReport, created *objectReport) {
	changed := "nothing was changed"
	if left := namespaceRemains(created); left != "" {
		changed = left + ", and nothing else was changed"
	}
	c.JSON(http.StatusForbidden, gin.H{
		"error": changed + ": " + report.Kind + "/" + report.Name + " was refused - " + report.Message,
	})
}

// namespaceRemains says that a run which did not finish left the namespace it
// created behind, or "" when it created none.
func namespaceRemains(created *objectReport) string {
	if created == nil || created.Action != actionCreated {
		return ""
	}
	return "namespace " + created.Name + " was created and remains"
}

func changedAnything(reports []objectReport) bool {
	return slices.ContainsFunc(reports, func(report objectReport) bool {
		return report.Action == actionCreated || report.Action == actionConfigured || report.Action == actionDeleted
	})
}

// removalsOf is what the previous revision wrote and this one does not.
//
// This is the one thing a release's recorded manifest exists for that a re-render
// cannot supply. A template deleted from a chart, or switched off by a value,
// leaves an object running that nothing owns any more — and only the *previous*
// render knows it was ever Helm's to remove. Removals are deliberately reversed
// so dependants go before what they depend on.
func removalsOf(previous, wanted []helm.Object) []helm.Object {
	if len(previous) == 0 {
		return nil
	}
	keep := make(map[string]struct{}, len(wanted))
	for _, object := range wanted {
		keep[object.APIVersion+"|"+object.Ref()] = struct{}{}
	}

	removals := make([]helm.Object, 0, 4)
	for _, object := range previous {
		if _, ok := keep[object.APIVersion+"|"+object.Ref()]; !ok {
			removals = append(removals, object)
		}
	}
	slices.Reverse(removals)
	return removals
}

/* ---------------------------------------------------------------- apply --- */

// applyResult is what a run did.
type applyResult struct {
	Reports []objectReport
	// Failed is the object the run stopped at, if it stopped.
	Failed *objectReport
}

// ok reports whether every object was written.
func (r applyResult) ok() bool { return r.Failed == nil }

// apply writes a plan, in order, stopping at the first refusal.
//
// `original` maps an object to what the previous revision rendered for it, which
// is the third document of the three-way merge. An object with no entry — a new
// one, or one adopted from outside Helm — merges two-way, which removes nothing
// it did not put there.
func (s *server) apply(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, plan *applyPlan, original map[string][]byte,
) applyResult {
	result := applyResult{Reports: make([]objectReport, 0, len(plan.objects)+len(plan.removals))}

	established := map[string]bool{}
	for _, object := range plan.objects {
		var report objectReport
		crd, defined := plan.declared[object.APIVersion+"|"+object.Kind]
		if defined && !established[crd] {
			if err := s.waitForCRD(c, user, cluster, grant, crd); err != nil {
				report = objectReport{
					Kind: object.Kind, Name: object.Name, Namespace: object.Namespace,
					Source: object.Source, Hook: object.Hook, Action: actionFailed, Message: err.Error(),
				}
			} else {
				established[crd] = true
			}
		}
		if report.Action == "" {
			report = s.applyObject(c, user, cluster, grant, plan.discovery, object,
				original[object.APIVersion+"|"+object.Ref()], plan.release, plan.namespace)
		}
		result.Reports = append(result.Reports, report)

		if report.Action == actionFailed {
			failed := report
			result.Failed = &failed
			// Everything after the failure is reported as untouched, so the
			// report is a complete account of the chart rather than a list that
			// stops. An operator reading it can see what did not get written.
			for _, remaining := range plan.objects[len(result.Reports):] {
				result.Reports = append(result.Reports, objectReport{
					Kind: remaining.Kind, Name: remaining.Name, Namespace: remaining.Namespace,
					Source: remaining.Source, Hook: remaining.Hook, Action: actionSkipped,
					Message: "not written - the run stopped at " + report.Kind + "/" + report.Name,
				})
			}
			return result
		}
	}

	// Removals last, and never fatal. An object that will not delete leaves a
	// release that is otherwise correct, and failing the upgrade over it would
	// be worse than reporting it.
	for _, object := range plan.removals {
		result.Reports = append(result.Reports,
			s.removeObject(c, user, cluster, grant, plan.discovery, object))
	}
	return result
}

// applyObject writes one object: create if it is not there, three-way merge if
// it is.
func (s *server) applyObject(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, discovery *clusterDiscovery, object helm.Object,
	original []byte, release, releaseNamespace string,
) objectReport {
	report := objectReport{
		Kind: object.Kind, Name: object.Name, Namespace: object.Namespace,
		Source: object.Source, Hook: object.Hook,
	}

	resource, err := discovery.resolve(object.APIVersion, object.Kind)
	if err != nil {
		report.Action, report.Message = actionFailed, err.Error()
		return report
	}
	if !resource.Namespaced {
		report.Namespace = ""
	}
	write, status, err := s.objectWrite(c, user, cluster, grant, resource, object, original, release, releaseNamespace)
	if err != nil {
		report.refused = status == http.StatusForbidden
		report.Action, report.Message = actionFailed, err.Error()
		return report
	}
	switch write.method {
	case "":
		// Nothing to send. Worth its own word rather than reporting a write:
		// `configured` on forty unchanged objects tells an operator their
		// upgrade did something when it did not.
		report.Action = actionUnchanged
		return report
	case http.MethodPost:
		return s.createObject(c, user, cluster, grant, write, report)
	}

	resp, err := s.proxy.Call(c.Request.Context(), user, cluster, grant, write.method, write.path, write.body, nil)
	report.refused = callRefused(resp, err)
	if err != nil {
		report.Action, report.Message = actionFailed, callFailureMessage(err)
		return report
	}
	if resp.Status < 200 || resp.Status >= 300 {
		report.Action, report.Message = actionFailed, kubeErrorMessage(resp.Body, resp.Status)
		return report
	}
	report.Action = actionConfigured
	return report
}

// pendingWrite is the call that brings one object to what was rendered. An empty
// method means the object is already that.
type pendingWrite struct {
	method, path string
	body         []byte
}

// objectWrite reads one object and decides the write it needs: a create if it is
// not there, a three-way merge if it is. The status is the read's.
func (s *server) objectWrite(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, resource apiResource, object helm.Object,
	original []byte, release, releaseNamespace string,
) (pendingWrite, int, error) {
	namespace := object.Namespace
	if !resource.Namespaced {
		// The render gives every object the release's namespace, because it does
		// not know which kinds are cluster-scoped — only discovery does. Sending
		// one on a cluster-scoped object is not harmless: the API server checks
		// it against the path and refuses the pair. So it is stripped from the
		// document as well as from the report.
		namespace = ""
		object.Document = withoutNamespace(object.Document)
	}

	// Helm's ownership metadata, stamped on the way to the API server and not
	// into the recorded manifest — `setMetadataVisitor`'s placement, and for its
	// reasons. See helm.WithOwnership.
	if !object.Hook && !object.CRD {
		object.Document = helm.WithOwnership(object.Document, release, releaseNamespace)
	}

	live, status, err := s.readRenderedObject(c, user, cluster, grant, object.APIVersion, resource, namespace, object.Name)
	if err != nil {
		return pendingWrite{}, status, err
	}
	if status == http.StatusNotFound {
		return pendingWrite{http.MethodPost, objectCollection(object.APIVersion, resource, namespace), object.Document}, status, nil
	}

	merged, err := helm.ThreeWayMerge(original, object.Document, live)
	if err != nil {
		return pendingWrite{}, status, err
	}
	if json.Valid(merged) && string(merged) == string(live) {
		return pendingWrite{}, status, nil
	}
	return pendingWrite{http.MethodPut, objectPath(object.APIVersion, resource, namespace, object.Name), merged}, status, nil
}

// createObject POSTs an object that is not there yet.
func (s *server) createObject(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, write pendingWrite, report objectReport,
) objectReport {
	resp, err := s.proxy.Call(c.Request.Context(), user, cluster, grant, write.method, write.path, write.body, nil)
	report.refused = callRefused(resp, err)
	if err != nil {
		report.Action, report.Message = actionFailed, callFailureMessage(err)
		return report
	}
	if resp.Status == http.StatusConflict {
		// Created between the read and the write. Rare, and reported as its own
		// thing rather than as a generic failure, because the fix is to run the
		// same operation again.
		report.Action = actionFailed
		report.Message = "something else created this object while the release was being written"
		return report
	}
	if resp.Status < 200 || resp.Status >= 300 {
		report.Action, report.Message = actionFailed, kubeErrorMessage(resp.Body, resp.Status)
		return report
	}
	report.Action = actionCreated
	return report
}

// removeObject deletes an object the previous revision owned and this one does
// not. `Background` propagation, and the same word the delete route uses: a
// DELETE marks an object, it does not remove it.
func (s *server) removeObject(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, discovery *clusterDiscovery, object helm.Object,
) objectReport {
	report := objectReport{
		Kind: object.Kind, Name: object.Name, Namespace: object.Namespace, Source: object.Source,
	}

	resource, err := discovery.resolve(object.APIVersion, object.Kind)
	if err != nil {
		report.Action, report.Message = actionSkipped, err.Error()
		return report
	}
	if !resource.Namespaced {
		report.Namespace = ""
	}

	resp, err := s.proxy.Call(c.Request.Context(), user, cluster, grant,
		http.MethodDelete, removalPath(resource, object), nil, nil)
	report.refused = callRefused(resp, err)
	switch {
	case err != nil:
		report.Action, report.Message = actionSkipped, callFailureMessage(err)
	case resp.Status == http.StatusNotFound:
		// Already gone. The desired state, reached by somebody else.
		report.Action = actionDeleted
	case resp.Status < 200 || resp.Status >= 300:
		report.Action, report.Message = actionSkipped, kubeErrorMessage(resp.Body, resp.Status)
	default:
		report.Action = actionDeleted
	}
	return report
}

// readRenderedObject fetches an object's current state, distinguishing "not there" from
// "could not be read". The difference decides between a create and a merge, and
// treating an unreadable object as absent would turn a permissions problem into
// an attempted create that fails for a second, more confusing reason.
func (s *server) readRenderedObject(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, apiVersion string, resource apiResource,
	namespace, name string,
) ([]byte, int, error) {
	path := objectPath(apiVersion, resource, namespace, name)
	resp, err := s.proxy.Call(c.Request.Context(), user, cluster, grant, http.MethodGet, path, nil, nil)
	if err != nil {
		status := 0
		if callRefused(nil, err) {
			status = http.StatusForbidden
		}
		return nil, status, fmt.Errorf("%s", callFailureMessage(err))
	}
	switch {
	case resp.Status == http.StatusNotFound:
		return nil, http.StatusNotFound, nil
	case resp.Status < 200 || resp.Status >= 300:
		return nil, resp.Status, fmt.Errorf("%s", kubeErrorMessage(resp.Body, resp.Status))
	}
	return resp.Body, resp.Status, nil
}

// originalOf indexes a previous revision's objects by the key `apply` looks them
// up under.
func originalOf(previous []helm.Object) map[string][]byte {
	index := make(map[string][]byte, len(previous))
	for _, object := range previous {
		index[object.APIVersion+"|"+object.Ref()] = object.Document
	}
	return index
}

// callFailureMessage turns a tunnel failure into the sentence a report line
// carries. A guardrail refusal names the policy that fired, for the reason the
// object route surfaces it: a bare "refused" leaves an operator unable to tell
// the cluster's RBAC from KubeMG's own rules, and only one of those is theirs
// to change.
func callFailureMessage(err error) string {
	var callErr *bastion.CallError
	if errors.As(err, &callErr) {
		if callErr.Policy != "" {
			return callErr.Message + " (blocked by the " + callErr.Policy + " policy)"
		}
		return callErr.Message
	}
	return "the cluster could not be reached"
}

// withoutNamespace removes `metadata.namespace` from a rendered object. A
// document that cannot be re-encoded is returned unchanged rather than dropped:
// the write then fails with the cluster's own message, which is a better
// outcome than an object silently missing from a release.
func withoutNamespace(document []byte) []byte {
	var parsed map[string]any
	if err := json.Unmarshal(document, &parsed); err != nil {
		return document
	}
	metadata, ok := parsed["metadata"].(map[string]any)
	if !ok {
		return document
	}
	if _, present := metadata["namespace"]; !present {
		return document
	}
	delete(metadata, "namespace")

	stripped, err := json.Marshal(parsed)
	if err != nil {
		return document
	}
	return stripped
}
