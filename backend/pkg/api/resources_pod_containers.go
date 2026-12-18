package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/objdiff"
)

/*
 * Adding a container to a running pod, and taking one away again.
 *
 * This is Kubernetes 1.38's `dynamic` subresource (KEP-5972, alpha). It is what
 * an ephemeral debug container is not: a container with resources of its own
 * that can be removed when it has done its work, without the pod restarting.
 *
 * It is the same read-modify-write as resizePod, and it is offered on the same
 * terms — where discovery serves it. The cluster keeps it off unless somebody
 * turned the feature on, and Kubernetes deliberately leaves it out of the edit
 * role, so it is a cluster-admin's here too.
 */

// containerNamePattern is the DNS label Kubernetes holds a container name to.
var containerNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// maxContainerCommand bounds a command's arguments, so a pasted script is a
// refusal here rather than a pod nobody can read.
const maxContainerCommand = 64

// addContainerRequest describes one container. It mounts nothing and asks for
// no privilege: a container that needs either belongs in the pod's template.
type addContainerRequest struct {
	podResizeRequest
	Image   string   `json:"image"`
	Command []string `json:"command"`
}

type podContainerResult struct {
	Pod       string `json:"pod"`
	Namespace string `json:"namespace"`
	Container string `json:"container"`
	Message   string `json:"message"`
}

// manifest renders the container to add, or says what is wrong with it.
func (r addContainerRequest) manifest() (map[string]any, string) {
	name, image := strings.TrimSpace(r.Container), strings.TrimSpace(r.Image)
	if !containerNamePattern.MatchString(name) {
		return nil, "a container name is lowercase letters, digits and dashes, at most 63 characters"
	}
	if image == "" || strings.ContainsAny(image, " \t\r\n") {
		return nil, "an image is required, such as busybox:1.36"
	}
	if len(r.Command) > maxContainerCommand {
		return nil, "a command may have at most 64 arguments"
	}
	container := map[string]any{
		"name":  name,
		"image": image,
		// The default the console's own forms write. The pod's security context
		// applies on top of it.
		"securityContext": map[string]any{"allowPrivilegeEscalation": false},
	}
	if len(r.Command) > 0 {
		command := make([]any, len(r.Command))
		for i, argument := range r.Command {
			command[i] = argument
		}
		container["command"] = command
	}
	if r.CPURequest+r.CPULimit+r.MemoryRequest+r.MemoryLimit != "" {
		quantities, reason := r.quantities()
		if reason != "" {
			return nil, reason
		}
		setContainerResources(container, quantities)
	}
	return container, ""
}

// addPodContainer adds one container to a running pod.
func (s *server) addPodContainer(c *gin.Context) {
	user, cluster, grant, ok := s.resourceCluster(c)
	if !ok {
		return
	}
	var req addContainerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the request could not be read"})
		return
	}
	podName := strings.TrimSpace(req.Pod)
	if podName == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "a pod name is required"})
		return
	}
	container, reason := req.manifest()
	if reason != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": reason})
		return
	}
	namespace, ok := s.scopedNamespace(c, grant, req.Namespace)
	if !ok {
		return
	}

	name, _ := container["name"].(string)
	if !s.changePodContainers(c, user, cluster, grant, namespace, podName, name, func(containers []any) ([]any, int, string) {
		if indexOfContainer(containers, name) >= 0 {
			return nil, http.StatusConflict, podName + " already has a container named " + name
		}
		return append(containers, container), 0, ""
	}) {
		return
	}
	c.JSON(http.StatusCreated, podContainerResult{
		Pod: podName, Namespace: namespace, Container: name,
		Message: name + " was added to " + podName,
	})
}

// removePodContainer takes one container off a running pod.
func (s *server) removePodContainer(c *gin.Context) {
	user, cluster, grant, ok := s.resourceCluster(c)
	if !ok {
		return
	}
	namespace, ok := s.resourceNamespace(c, grant)
	if !ok {
		return
	}
	podName, name := c.Param("pod"), c.Param("container")

	if !s.changePodContainers(c, user, cluster, grant, namespace, podName, name, func(containers []any) ([]any, int, string) {
		index := indexOfContainer(containers, name)
		if index < 0 {
			return nil, http.StatusNotFound, podName + " has no container named " + name
		}
		if len(containers) == 1 {
			return nil, http.StatusConflict, name + " is the only container " + podName + " has: delete the pod instead"
		}
		return append(append([]any{}, containers[:index]...), containers[index+1:]...), 0, ""
	}) {
		return
	}
	c.JSON(http.StatusOK, podContainerResult{
		Pod: podName, Namespace: namespace, Container: name,
		Message: name + " is being stopped and removed from " + podName,
	})
}

// podWriteAttempts is how often a pod is read again after a 409. The kubelet
// writes a pod's status whenever one of its containers changes state, which is
// what these actions make happen, so the second of two in a row often meets one.
const podWriteAttempts = 3

// changePodContainers reads the pod, has change return its new list of
// containers, and writes the pod back on its `dynamic` subresource. It answers
// the request itself on any refusal and reports whether the write landed.
//
// A conflict is tried again rather than handed back: change is applied to a
// fresh read each time and names one container, so nothing somebody else wrote
// is undone by repeating it.
func (s *server) changePodContainers(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.UserClusterAccess, namespace, podName, name string,
	change func(containers []any) (next []any, status int, reason string),
) bool {
	path := podObjectPath(namespace, podName)
	recordDiff := s.settings(c.Request.Context()).RecordManifestDiffs

	for attempt := 1; ; attempt++ {
		var pod map[string]any
		if !s.fetch(c, user, cluster, grant, path, &pod) {
			return false
		}
		spec, _ := pod["spec"].(map[string]any)
		if spec == nil {
			c.JSON(http.StatusConflict, gin.H{"error": "the cluster returned a pod with no spec"})
			return false
		}
		before, _ := spec["containers"].([]any)
		after, status, reason := change(before)
		if reason != "" {
			c.JSON(status, gin.H{"error": reason})
			return false
		}
		spec["containers"] = after
		// Only managedFields: unlike `resize`, this subresource keeps the metadata
		// it is sent, so an annotation left out here would be taken off the pod.
		if metadata, ok := pod["metadata"].(map[string]any); ok {
			delete(metadata, "managedFields")
		}

		body, err := json.Marshal(pod)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "the request could not be encoded"})
			return false
		}
		var auditDiff []byte
		if recordDiff {
			if encoded, err := json.Marshal(objdiff.Diff(containerSide(before, name), containerSide(after, name))); err == nil {
				auditDiff = encoded
			}
		}

		resp, ok := s.callResourceWith(c, user, cluster, grant,
			http.MethodPut, path+"/dynamic", body, "could not write to the cluster", auditDiff)
		if !ok {
			return false
		}
		if resp.Status == http.StatusConflict && attempt < podWriteAttempts {
			continue
		}
		if resp.Status < 200 || resp.Status >= 300 {
			c.JSON(resp.Status, gin.H{"error": kubeErrorMessage(resp.Body, resp.Status)})
			return false
		}
		return true
	}
}

// containerSide is one side of the audit diff: the container acted on, or
// nothing where that side does not have it.
func containerSide(containers []any, name string) map[string]any {
	if index := indexOfContainer(containers, name); index >= 0 {
		return map[string]any{name: containers[index]}
	}
	return map[string]any{}
}

// indexOfContainer finds a container in a pod's list by name, or -1.
func indexOfContainer(containers []any, name string) int {
	for i, entry := range containers {
		container, _ := entry.(map[string]any)
		if held, _ := container["name"].(string); held != "" && held == name {
			return i
		}
	}
	return -1
}
