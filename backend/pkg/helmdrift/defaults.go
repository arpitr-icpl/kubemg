package helmdrift

/*
 * The defaults of the built-in kinds.
 *
 * Ownership tells a default from an edit, with one gap: a tool that creates an
 * object owns the defaults in it too. Deleting a Deployment and applying it
 * again would otherwise show a dozen additions nobody made. A field that holds
 * its default is also what leaving it out means, so nothing is lost by not
 * reporting it.
 */

// defaults are keyed by field name. A name whose default depends on where it
// stands is in isDefault.
var defaults = map[string]any{
	// Pods.
	"dnsPolicy":                     "ClusterFirst",
	"enableServiceLinks":            true,
	"imagePullPolicy":               "IfNotPresent",
	"restartPolicy":                 "Always",
	"schedulerName":                 "default-scheduler",
	"terminationGracePeriodSeconds": int64(30),
	"terminationMessagePath":        "/dev/termination-log",
	"terminationMessagePolicy":      "File",
	"failureThreshold":              int64(3),
	"periodSeconds":                 int64(10),
	"successThreshold":              int64(1),
	"scheme":                        "HTTP",
	"defaultMode":                   int64(0o644),
	"expirationSeconds":             int64(3600),
	// Workloads.
	"backoffLimit":               int64(6),
	"completionMode":             "NonIndexed",
	"completions":                int64(1),
	"concurrencyPolicy":          "Allow",
	"failedJobsHistoryLimit":     int64(1),
	"manualSelector":             false,
	"minReplicas":                int64(1),
	"preemptionPolicy":           "PreemptLowerPriority",
	"parallelism":                int64(1),
	"partition":                  int64(0),
	"podManagementPolicy":        "OrderedReady",
	"podReplacementPolicy":       "TerminatingOrFailed",
	"progressDeadlineSeconds":    int64(600),
	"replicas":                   int64(1),
	"revisionHistoryLimit":       int64(10),
	"successfulJobsHistoryLimit": int64(3),
	"suspend":                    false,
	"whenDeleted":                "Retain",
	"whenScaled":                 "Retain",
	// Networking, storage, access and admission.
	"apiGroup":                      "rbac.authorization.k8s.io",
	"allocateLoadBalancerNodePorts": true,
	"persistentVolumeReclaimPolicy": "Retain",
	"externalTrafficPolicy":         "Cluster",
	"failurePolicy":                 "Fail",
	"internalTrafficPolicy":         "Cluster",
	"matchPolicy":                   "Equivalent",
	"protocol":                      "TCP",
	"reclaimPolicy":                 "Delete",
	"reinvocationPolicy":            "Never",
	"sessionAffinity":               "None",
	"volumeBindingMode":             "Immediate",
	"volumeMode":                    "Filesystem",
}

func (c *comparison) isDefault(at path, live any) bool {
	if c.typed == nil {
		return false // a custom resource's defaults are in its own schema
	}
	key := at.last().key
	if value, known := defaults[key]; known {
		return sameScalar(value, live)
	}
	parent := ""
	if len(at) > 1 {
		parent = at[len(at)-2].key
	}
	switch key {
	case "policyTypes":
		types, _ := live.([]any)
		return len(types) == 1 && types[0] == "Ingress"
	case "path":
		return parent == "httpGet" && live == "/"
	case "scope":
		if parent == "parameters" {
			return live == "Cluster"
		}
		return live == "*"
	case "type":
		switch parent {
		case "hostPath":
			return live == ""
		case "strategy", "updateStrategy":
			return live == "RollingUpdate"
		case "spec":
			return c.gvk.Kind == "Service" && live == "ClusterIP"
		}
		return len(at) == 1 && c.gvk.Kind == "Secret" && live == "Opaque"
	case "maxSurge", "maxUnavailable":
		if parent != "rollingUpdate" {
			return false
		}
		if c.gvk.Kind == "Deployment" {
			return live == "25%"
		}
		return sameScalar(live, int64(map[string]int{"maxUnavailable": 1}[key]))
	case "timeoutSeconds":
		if at[0].key == "webhooks" {
			return sameScalar(live, int64(10))
		}
		return sameScalar(live, int64(1))
	case "port":
		return at[0].key == "webhooks" && sameScalar(live, int64(443))
	case "apiVersion":
		if parent == "fieldRef" {
			return live == "v1"
		}
	}
	// A claim template is stored as a whole claim.
	return len(at) > 1 && at[1].key == "volumeClaimTemplates" &&
		(key == "apiVersion" || key == "kind" || key == "phase")
}
