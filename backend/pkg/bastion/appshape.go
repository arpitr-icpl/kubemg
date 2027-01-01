package bastion

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

/*
 * What somebody with application access is shown of an object.
 *
 * An answer is built from the fields named here and nothing else. It is never
 * the cluster's object with parts taken out, so a field Kubernetes adds later
 * stays hidden until somebody writes its name below.
 *
 * Left out on purpose, and to stay out: environment values, commands, arguments,
 * probes and lifecycle hooks (they carry headers and commands), annotations
 * (kubectl keeps the whole applied manifest in one), and every message written
 * for people: beside a container's state, on a condition, and of an event. Those
 * quote the command that would not start and the answer a probe got.
 */

// shape names the fields of an object that are copied. A nil value is a scalar
// or a list of scalars: an object found there is dropped, so a field that
// becomes one later does not bring its contents along. A list of objects is
// built element by element with the shape of one.
type shape map[string]shape

// anyKey copies every key whose value is a scalar: labels, a selector, resource
// amounts, a node selector.
const anyKey = "*"

var stringMap = shape{anyKey: nil}

// build copies out of a decoded value what the shape names, and reports whether
// there was anything to copy.
func build(value any, want shape) (any, bool) {
	if want == nil {
		switch typed := value.(type) {
		case nil, map[string]any:
			return nil, false
		case []any:
			for _, element := range typed {
				switch element.(type) {
				case map[string]any, []any:
					return nil, false
				}
			}
		}
		return value, true
	}
	switch typed := value.(type) {
	case map[string]any:
		out := map[string]any{}
		if _, every := want[anyKey]; every {
			for key, inner := range typed {
				if built, ok := build(inner, nil); ok {
					out[key] = built
				}
			}
			return out, true
		}
		for key, inner := range want {
			if found, present := typed[key]; present {
				if built, ok := build(found, inner); ok {
					out[key] = built
				}
			}
		}
		return out, true
	case []any:
		out := make([]any, 0, len(typed))
		for _, element := range typed {
			if _, isObject := element.(map[string]any); !isObject {
				continue
			}
			built, _ := build(element, want)
			out = append(out, built)
		}
		return out, true
	}
	return nil, false
}

// merged joins shapes, later ones winning.
func merged(shapes ...shape) shape {
	out := shape{}
	for _, one := range shapes {
		for key, inner := range one {
			out[key] = inner
		}
	}
	return out
}

func scalars(names ...string) shape {
	out := shape{}
	for _, name := range names {
		out[name] = nil
	}
	return out
}

var (
	reducedMeta = scalars("name", "namespace", "uid", "resourceVersion", "creationTimestamp",
		"deletionTimestamp", "deletionGracePeriodSeconds")
	viewerMeta = merged(reducedMeta, scalars("generateName", "generation"), shape{
		"labels":          stringMap,
		"ownerReferences": scalars("apiVersion", "kind", "name", "uid", "controller", "blockOwnerDeletion"),
	})

	conditions = scalars("type", "status", "reason", "lastTransitionTime", "lastUpdateTime",
		"lastProbeTime", "observedGeneration")

	containerState = shape{
		"waiting":    scalars("reason"),
		"running":    scalars("startedAt"),
		"terminated": scalars("exitCode", "signal", "reason", "startedAt", "finishedAt"),
	}
	reducedContainerStatus = merged(scalars("name", "ready", "started", "restartCount"),
		shape{"state": containerState, "lastState": containerState})
	viewerContainerStatus = merged(reducedContainerStatus, scalars("image", "imageID", "containerID"))

	resources = shape{"requests": stringMap, "limits": stringMap}
	container = merged(scalars("name", "image", "imagePullPolicy", "restartPolicy"), shape{
		"ports":        scalars("name", "containerPort", "hostPort", "protocol"),
		"resources":    resources,
		"volumeMounts": scalars("name", "mountPath", "readOnly"),
	})
	podSpec = merged(scalars("nodeName", "restartPolicy", "serviceAccountName", "priorityClassName",
		"schedulerName", "dnsPolicy", "hostNetwork", "terminationGracePeriodSeconds"), shape{
		"containers":          container,
		"initContainers":      container,
		"ephemeralContainers": container,
		"nodeSelector":        stringMap,
		"tolerations":         scalars("key", "operator", "value", "effect", "tolerationSeconds"),
		"readinessGates":      scalars("conditionType"),
		"volumes":             {"name": nil, "persistentVolumeClaim": scalars("claimName")},
	})

	reducedPod = shape{
		"metadata": reducedMeta,
		"spec": {"containers": scalars("name"), "initContainers": scalars("name"),
			"ephemeralContainers": scalars("name")},
		"status": {
			"phase": nil, "reason": nil, "startTime": nil,
			"conditions":                 conditions,
			"containerStatuses":          reducedContainerStatus,
			"initContainerStatuses":      reducedContainerStatus,
			"ephemeralContainerStatuses": reducedContainerStatus,
		},
	}
	viewerPod = shape{
		"metadata": viewerMeta,
		"spec":     podSpec,
		"status": {
			"phase": nil, "reason": nil, "startTime": nil, "qosClass": nil, "nominatedNodeName": nil,
			"podIP": nil, "hostIP": nil,
			"podIPs": scalars("ip"), "hostIPs": scalars("ip"),
			"conditions":                 conditions,
			"containerStatuses":          viewerContainerStatus,
			"initContainerStatuses":      viewerContainerStatus,
			"ephemeralContainerStatuses": viewerContainerStatus,
		},
	}

	selector = shape{"matchLabels": stringMap, "matchExpressions": scalars("key", "operator", "values")}
	template = shape{"metadata": {"labels": stringMap}, "spec": podSpec}
	strategy = shape{"type": nil, "rollingUpdate": scalars("maxSurge", "maxUnavailable", "partition")}

	workload = shape{
		"metadata": viewerMeta,
		"spec": merged(scalars("replicas", "minReadySeconds", "revisionHistoryLimit", "paused",
			"progressDeadlineSeconds", "serviceName", "podManagementPolicy"), shape{
			"selector": selector, "template": template, "strategy": strategy, "updateStrategy": strategy,
			"volumeClaimTemplates": {"metadata": scalars("name"), "spec": {
				"accessModes": nil, "storageClassName": nil, "resources": resources,
			}},
		}),
		"status": merged(scalars("observedGeneration", "replicas", "readyReplicas", "updatedReplicas",
			"availableReplicas", "unavailableReplicas", "fullyLabeledReplicas", "currentReplicas",
			"terminatingReplicas", "currentRevision", "updateRevision", "collisionCount",
			"currentNumberScheduled", "desiredNumberScheduled", "numberMisscheduled", "numberReady",
			"updatedNumberScheduled", "numberAvailable", "numberUnavailable"), shape{"conditions": conditions}),
	}
	jobSpec = merged(scalars("parallelism", "completions", "completionMode", "backoffLimit",
		"activeDeadlineSeconds", "ttlSecondsAfterFinished", "suspend"),
		shape{"selector": selector, "template": template})
	job = shape{
		"metadata": viewerMeta,
		"spec":     jobSpec,
		"status": merged(scalars("active", "ready", "succeeded", "failed", "terminating", "startTime",
			"completionTime", "completedIndexes", "failedIndexes"), shape{"conditions": conditions}),
	}
	cronJob = shape{
		"metadata": viewerMeta,
		"spec": merged(scalars("schedule", "timeZone", "concurrencyPolicy", "startingDeadlineSeconds",
			"suspend", "successfulJobsHistoryLimit", "failedJobsHistoryLimit"),
			shape{"jobTemplate": {"metadata": {"labels": stringMap}, "spec": jobSpec}}),
		"status": {"lastScheduleTime": nil, "lastSuccessfulTime": nil,
			"active": scalars("apiVersion", "kind", "name", "namespace", "uid")},
	}

	loadBalancer = shape{"ingress": scalars("ip", "hostname", "ipMode")}
	service      = shape{
		"metadata": viewerMeta,
		"spec": merged(scalars("type", "clusterIP", "clusterIPs", "externalIPs", "externalName",
			"sessionAffinity", "ipFamilies", "ipFamilyPolicy", "loadBalancerClass", "externalTrafficPolicy",
			"internalTrafficPolicy", "publishNotReadyAddresses"), shape{
			"selector": stringMap,
			"ports":    scalars("name", "port", "targetPort", "protocol", "nodePort", "appProtocol"),
		}),
		"status": {"loadBalancer": loadBalancer},
	}
	ingressBackend = shape{
		"service":  {"name": nil, "port": scalars("name", "number")},
		"resource": scalars("apiGroup", "kind", "name"),
	}
	ingress = shape{
		"metadata": viewerMeta,
		"spec": {
			"ingressClassName": nil,
			"defaultBackend":   ingressBackend,
			"tls":              scalars("hosts", "secretName"),
			"rules": {"host": nil, "http": {"paths": {
				"path": nil, "pathType": nil, "backend": ingressBackend,
			}}},
		},
		"status": {"loadBalancer": loadBalancer},
	}

	metricValue  = scalars("type", "value", "averageValue", "averageUtilization")
	metricSource = shape{"name": nil, "container": nil, "metric": scalars("name"),
		"describedObject": scalars("apiVersion", "kind", "name"), "target": metricValue, "current": metricValue}
	metricSpec = shape{"type": nil, "resource": metricSource, "containerResource": metricSource,
		"pods": metricSource, "object": metricSource, "external": metricSource}
	autoscaler = shape{
		"metadata": viewerMeta,
		"spec": merged(scalars("minReplicas", "maxReplicas", "targetCPUUtilizationPercentage"), shape{
			"scaleTargetRef": scalars("apiVersion", "kind", "name"), "metrics": metricSpec,
		}),
		"status": merged(scalars("observedGeneration", "lastScaleTime", "currentReplicas", "desiredReplicas",
			"currentCPUUtilizationPercentage"), shape{"conditions": conditions, "currentMetrics": metricSpec}),
	}

	eventObject = scalars("apiVersion", "kind", "namespace", "name", "uid", "fieldPath")
	clusterNote = merged(scalars("reason", "type", "count", "action", "eventTime",
		"firstTimestamp", "lastTimestamp", "reportingComponent", "reportingInstance", "reportingController",
		"deprecatedCount", "deprecatedFirstTimestamp", "deprecatedLastTimestamp"), shape{
		"metadata":         reducedMeta,
		"involvedObject":   eventObject,
		"regarding":        eventObject,
		"source":           scalars("component", "host"),
		"deprecatedSource": scalars("component", "host"),
		"series":           scalars("count", "lastObservedTime"),
	})
)

// appResource is one kind application access can read, and what of it.
type appResource struct {
	group, resource, kind string
	versions              []string
	// logs is what Logs only is shown; nil when the kind is not theirs to read.
	logs, viewer shape
	// logsColumns and viewerColumns are the columns kept of the cluster's table.
	logsColumns, viewerColumns []string
	// events are owned through the object they are about.
	events bool
}

var podColumns = []string{"Name", "Ready", "Status", "Restarts", "Age"}

var appResources = []appResource{
	{resource: "pods", kind: "Pod", versions: []string{"v1"}, logs: reducedPod, viewer: viewerPod,
		logsColumns:   podColumns,
		viewerColumns: append(slices.Clone(podColumns), "IP", "Node", "Nominated Node", "Readiness Gates")},
	{group: "apps", resource: "deployments", kind: "Deployment", versions: []string{"v1"}, viewer: workload,
		viewerColumns: []string{"Name", "Ready", "Up-to-date", "Available", "Age", "Containers", "Images", "Selector"}},
	{group: "apps", resource: "statefulsets", kind: "StatefulSet", versions: []string{"v1"}, viewer: workload,
		viewerColumns: []string{"Name", "Ready", "Age", "Containers", "Images"}},
	{group: "apps", resource: "daemonsets", kind: "DaemonSet", versions: []string{"v1"}, viewer: workload,
		viewerColumns: []string{"Name", "Desired", "Current", "Ready", "Up-to-date", "Available", "Node Selector",
			"Age", "Containers", "Images", "Selector"}},
	{group: "apps", resource: "replicasets", kind: "ReplicaSet", versions: []string{"v1"}, viewer: workload,
		viewerColumns: []string{"Name", "Desired", "Current", "Ready", "Age", "Containers", "Images", "Selector"}},
	{group: "batch", resource: "jobs", kind: "Job", versions: []string{"v1"}, viewer: job,
		viewerColumns: []string{"Name", "Status", "Completions", "Duration", "Age", "Containers", "Images", "Selector"}},
	{group: "batch", resource: "cronjobs", kind: "CronJob", versions: []string{"v1"}, viewer: cronJob,
		viewerColumns: []string{"Name", "Schedule", "Timezone", "Suspend", "Active", "Last Schedule", "Age",
			"Containers", "Images", "Selector"}},
	{resource: "services", kind: "Service", versions: []string{"v1"}, viewer: service,
		viewerColumns: []string{"Name", "Type", "Cluster-IP", "External-IP", "Port(s)", "Age", "Selector"}},
	{group: "networking.k8s.io", resource: "ingresses", kind: "Ingress", versions: []string{"v1"}, viewer: ingress,
		viewerColumns: []string{"Name", "Class", "Hosts", "Address", "Ports", "Age"}},
	{group: "autoscaling", resource: "horizontalpodautoscalers", kind: "HorizontalPodAutoscaler",
		versions: []string{"v1", "v2"}, viewer: autoscaler,
		viewerColumns: []string{"Name", "Reference", "Targets", "MinPods", "MaxPods", "Replicas", "Age"}},
	{resource: "events", kind: "Event", versions: []string{"v1"}, viewer: clusterNote, events: true,
		viewerColumns: eventColumns},
	{group: "events.k8s.io", resource: "events", kind: "Event", versions: []string{"v1"}, viewer: clusterNote,
		events: true, viewerColumns: eventColumns},
}

var eventColumns = []string{"Last Seen", "Type", "Reason", "Object", "Subobject", "Source",
	"First Seen", "Count", "Name"}

func findAppResource(group, version, resource string) (appResource, bool) {
	for _, one := range appResources {
		if one.group == group && one.resource == resource && slices.Contains(one.versions, version) {
			return one, true
		}
	}
	return appResource{}, false
}

func (r appResource) shapeFor(level string) shape {
	if level == db.ApplicationLevelViewer {
		return r.viewer
	}
	return r.logs
}

func (r appResource) apiVersion(version string) string {
	if r.group == "" {
		return version
	}
	return r.group + "/" + version
}

// object builds what a level is shown of one object.
func (r appResource) object(raw json.RawMessage, version, level string) (map[string]any, bool) {
	want := r.shapeFor(level)
	if want == nil {
		return nil, false
	}
	decoded := map[string]any{}
	if err := decodeNumbers(raw, &decoded); err != nil {
		return nil, false
	}
	built, _ := build(decoded, want)
	out := built.(map[string]any)
	out["apiVersion"], out["kind"] = r.apiVersion(version), r.kind
	return out, true
}

// decodeNumbers decodes JSON keeping each number as it was written, so a
// resource version or a byte count is not rounded on its way through.
func decodeNumbers(raw []byte, into any) error {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	return decoder.Decode(into)
}

// tableColumn is a column of the cluster's table, as it is passed on.
type tableColumn struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Format      string `json:"format"`
	Description string `json:"description"`
	Priority    int32  `json:"priority"`
}

// answerFormat is how the caller will take an answer.
type answerFormat struct {
	table        bool
	tableVersion string
}

// negotiate reads an Accept header for the two answers kubemg can build: JSON,
// and the table kubectl prints. The first the caller names wins. False means the
// caller takes neither, which is a 406.
func negotiate(header http.Header) (answerFormat, bool) {
	accept := strings.Join(header.Values("Accept"), ",")
	if strings.TrimSpace(accept) == "" {
		return answerFormat{}, true
	}
	for _, choice := range strings.Split(accept, ",") {
		parts := strings.Split(choice, ";")
		params := map[string]string{}
		for _, part := range parts[1:] {
			key, value, _ := strings.Cut(strings.TrimSpace(part), "=")
			params[strings.ToLower(key)] = value
		}
		media := strings.ToLower(strings.TrimSpace(parts[0]))
		switch {
		case media != "application/json" && media != "*/*" && media != "application/*":
			continue
		case params["as"] == "":
			return answerFormat{}, true
		case media == "application/json" && params["as"] == "Table" && params["g"] == "meta.k8s.io" &&
			(params["v"] == "v1" || params["v"] == "v1beta1"):
			return answerFormat{table: true, tableVersion: params["v"]}, true
		}
	}
	return answerFormat{}, false
}
