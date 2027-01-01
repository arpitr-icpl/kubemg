package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/objdiff"
)

/*
 * Giving a running container more CPU or memory without restarting it.
 *
 * Kubernetes takes this on the pod's own `resize` subresource, and it is the
 * same read-modify-write as every other action here: the pod is read, one
 * container's requests and limits are changed, and the object goes back with the
 * resourceVersion it came with. The subresource drops every other change by
 * itself, so there is no way for this write to disturb the rest of the pod.
 *
 * The write being accepted is not the resize having happened. The kubelet
 * applies it, or reports on the pod why it cannot — see podResizeOf, which is
 * what the pod's own row carries back.
 */

// podOperations is what this cluster's API server can do to a running pod beyond
// what every version can.
type podOperations struct {
	// Resize is whether a container's CPU and memory can be changed in place.
	Resize bool `json:"resize"`
	// Containers is whether one can be added to or removed from a running pod,
	// and whether this caller may: Kubernetes 1.38's alpha, off by default and
	// left out of the edit role, so it is offered to a cluster-admin alone.
	Containers bool `json:"containers"`
}

// coreResourceList is the slice of `/api/v1` discovery read here.
type coreResourceList struct {
	Resources []struct {
		Name  string   `json:"name"`
		Verbs []string `json:"verbs"`
	} `json:"resources"`
}

// operations reads the answer off discovery rather than off the cluster's
// version: a version says what could be served, and a feature gate decides
// whether it is.
func (l coreResourceList) operations() podOperations {
	var out podOperations
	for _, entry := range l.Resources {
		if !slices.Contains(entry.Verbs, "update") {
			continue
		}
		switch entry.Name {
		case "pods/resize":
			out.Resize = true
		case "pods/dynamic":
			out.Containers = true
		}
	}
	return out
}

// showPodOperations reports which of these this cluster serves, so the console
// offers only what will work. `?namespace=` answers for the role held in that
// namespace; without it, for a role held in every namespace the caller has.
func (s *server) showPodOperations(c *gin.Context) {
	user, cluster, grant, ok := s.resourceCluster(c)
	if !ok {
		return
	}
	role := grant.K8sRole
	if named := strings.TrimSpace(c.Query("namespace")); named != "" {
		namespace, ok := s.scopedNamespace(c, grant, named)
		if !ok {
			return
		}
		here, _ := grant.At(namespace)
		role = here.K8sRole
	}
	var list coreResourceList
	if !s.fetch(c, user, cluster, grant, "/api/v1", &list) {
		return
	}
	operations := list.operations()
	operations.Containers = operations.Containers && role == db.K8sRoleClusterAdmin
	c.JSON(http.StatusOK, operations)
}

// podResizeRequest names one container and the quantities to give it, written
// the way a manifest writes them. One left out is left as it is: Kubernetes does
// not let a request or a limit be taken off a running container.
type podResizeRequest struct {
	Pod           string `json:"pod"`
	Namespace     string `json:"namespace"`
	Container     string `json:"container"`
	CPURequest    string `json:"cpu_request"`
	CPULimit      string `json:"cpu_limit"`
	MemoryRequest string `json:"memory_request"`
	MemoryLimit   string `json:"memory_limit"`
}

type podResizeResult struct {
	Pod       string `json:"pod"`
	Namespace string `json:"namespace"`
	Container string `json:"container"`
	// Changed is false when the container already held every value asked for, in
	// which case nothing was written.
	Changed bool   `json:"changed"`
	Message string `json:"message"`
}

// resizePod changes one container's CPU and memory on a running pod.
func (s *server) resizePod(c *gin.Context) {
	user, cluster, grant, ok := s.resourceCluster(c)
	if !ok {
		return
	}

	var req podResizeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the request could not be read"})
		return
	}
	req.Pod = strings.TrimSpace(req.Pod)
	if req.Pod == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "a pod name is required"})
		return
	}
	req.Container = strings.TrimSpace(req.Container)
	if req.Container == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "a container is required"})
		return
	}
	wanted, reason := req.quantities()
	if reason != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": reason})
		return
	}

	namespace, ok := s.scopedNamespace(c, grant, req.Namespace)
	if !ok {
		return
	}
	req.Namespace = namespace
	path := podObjectPath(req.Namespace, req.Pod)

	resp, callOK := s.callResource(c, user, cluster, grant, path)
	if !callOK {
		return
	}
	var pod map[string]any
	if !s.decodeResource(c, resp, &pod) {
		return
	}
	spec, _ := pod["spec"].(map[string]any)
	container := containerNamed(spec, req.Container)
	if container == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": req.Pod + " has no container named " + req.Container})
		return
	}

	before := containerResources(container)
	if !setContainerResources(container, wanted) {
		c.JSON(http.StatusOK, podResizeResult{
			Pod: req.Pod, Namespace: req.Namespace, Container: req.Container,
			Message: req.Container + " already has those resources",
		})
		return
	}
	stripManagedFields(pod)

	body, err := json.Marshal(pod)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "the resize request could not be encoded"})
		return
	}

	// The same opt-in the manifest editor's write follows. The diff is the
	// container's resources and nothing else, because nothing else is written.
	var auditDiff []byte
	if s.settings(c.Request.Context()).RecordManifestDiffs {
		if encoded, err := json.Marshal(objdiff.Diff(
			map[string]any{req.Container: map[string]any{"resources": before}},
			map[string]any{req.Container: map[string]any{"resources": container["resources"]}},
		)); err == nil {
			auditDiff = encoded
		}
	}

	resp, callOK = s.callResourceWith(c, user, cluster, grant,
		http.MethodPut, path+"/resize", body, "could not write to the cluster", auditDiff)
	if !callOK {
		return
	}
	if resp.Status < 200 || resp.Status >= 300 {
		c.JSON(resp.Status, gin.H{"error": kubeErrorMessage(resp.Body, resp.Status)})
		return
	}

	c.JSON(http.StatusOK, podResizeResult{
		Pod: req.Pod, Namespace: req.Namespace, Container: req.Container, Changed: true,
		Message: "The node was asked to resize " + req.Container + " on " + req.Pod,
	})
}

// resourceQuantity is one value of a container's resources.
type resourceQuantity struct {
	// field is "requests" or "limits"; name is "cpu" or "memory".
	field, name string
	value       resource.Quantity
	// raw is what is written: the caller's own spelling, so `0.5` stays `0.5`.
	raw string
}

// quantities reads the values asked for, or says which one is not a quantity.
// The relations between them — a request over its limit, a QoS class that would
// change — are the cluster's to refuse, in its own words.
func (r podResizeRequest) quantities() ([]resourceQuantity, string) {
	var out []resourceQuantity
	for _, entry := range []struct{ field, name, label, raw string }{
		{"requests", "cpu", "CPU request", r.CPURequest},
		{"limits", "cpu", "CPU limit", r.CPULimit},
		{"requests", "memory", "memory request", r.MemoryRequest},
		{"limits", "memory", "memory limit", r.MemoryLimit},
	} {
		raw := strings.TrimSpace(entry.raw)
		if raw == "" {
			continue
		}
		value, err := resource.ParseQuantity(raw)
		if err != nil || value.Sign() <= 0 {
			return nil, "the " + entry.label + " is not a quantity Kubernetes reads: write it as 250m, 1, 256Mi or 2Gi"
		}
		out = append(out, resourceQuantity{field: entry.field, name: entry.name, value: value, raw: raw})
	}
	if len(out) == 0 {
		return nil, "a CPU or memory value is required"
	}
	return out, ""
}

// containerNamed finds one of a pod's own containers.
func containerNamed(spec map[string]any, name string) map[string]any {
	containers, _ := spec["containers"].([]any)
	index := indexOfContainer(containers, name)
	if index < 0 {
		return nil
	}
	container, _ := containers[index].(map[string]any)
	return container
}

// containerResources copies the requests and limits a container declares, so
// they can still be read once the container has been changed.
func containerResources(container map[string]any) map[string]any {
	out := map[string]any{}
	resources, _ := container["resources"].(map[string]any)
	for field, value := range resources {
		entries, ok := value.(map[string]any)
		if !ok {
			out[field] = value
			continue
		}
		copied := make(map[string]any, len(entries))
		for name, quantity := range entries {
			copied[name] = quantity
		}
		out[field] = copied
	}
	return out
}

// setContainerResources writes the values asked for and reports whether any of
// them differs from what the container holds. `1` and `1000m` are the same
// answer, so quantities are compared rather than their spelling.
func setContainerResources(container map[string]any, wanted []resourceQuantity) bool {
	resources, _ := container["resources"].(map[string]any)
	if resources == nil {
		resources = map[string]any{}
		container["resources"] = resources
	}
	changed := false
	for _, want := range wanted {
		entries, _ := resources[want.field].(map[string]any)
		if entries == nil {
			entries = map[string]any{}
			resources[want.field] = entries
		}
		if held, ok := entries[want.name].(string); ok {
			if current, err := resource.ParseQuantity(held); err == nil && current.Cmp(want.value) == 0 {
				continue
			}
		}
		entries[want.name] = want.raw
		changed = true
	}
	return changed
}

/* ------------------------------------------------------------ what came of it --- */

// Resize states, as the pod's row reports them.
const (
	resizeInProgress = "in_progress"
	resizeDeferred   = "deferred"
	resizeInfeasible = "infeasible"
	resizeFailed     = "failed"
)

// podResizeView is a resize the node has not finished. It is absent once the
// containers run with what the spec asks for.
type podResizeView struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

// podCondition is one entry of a pod's status.conditions.
type podCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// podResizeOf reads a pending resize off the pod's conditions. Both conditions
// can stand at once — one resize being applied while a newer one waits — and the
// one that is stuck is the one worth reporting.
func podResizeOf(conditions []podCondition) *podResizeView {
	var applying *podResizeView
	for _, condition := range conditions {
		if condition.Status != "True" {
			continue
		}
		switch condition.Type {
		case "PodResizePending":
			state := resizeDeferred
			if condition.Reason == "Infeasible" {
				state = resizeInfeasible
			}
			return &podResizeView{State: state, Message: condition.Message}
		case "PodResizeInProgress":
			state := resizeInProgress
			if condition.Reason == "Error" {
				state = resizeFailed
			}
			applying = &podResizeView{State: state, Message: condition.Message}
		}
	}
	return applying
}
