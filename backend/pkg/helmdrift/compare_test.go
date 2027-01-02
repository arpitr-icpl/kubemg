package helmdrift

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/kubemg/kubemg/backend/pkg/helm"
)

var (
	installed = time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	later     = installed.Add(48 * time.Hour)
	settled   = Options{Current: true, Written: installed}
)

func asJSON(t *testing.T, document string) []byte {
	t.Helper()
	out, err := yaml.YAMLToJSONStrict([]byte(document))
	if err != nil {
		t.Fatalf("test document: %v", err)
	}
	return out
}

// owned is one managedFields entry.
func owned(name string, at time.Time, fields string) map[string]any {
	var tree map[string]any
	if err := json.Unmarshal([]byte(fields), &tree); err != nil {
		panic(err)
	}
	return map[string]any{
		"manager": name, "operation": "Update", "time": at.Format(time.RFC3339),
		"fieldsType": "FieldsV1", "fieldsV1": tree,
	}
}

func scaled(entry map[string]any) map[string]any {
	entry["subresource"] = "scale"
	return entry
}

// managed puts managedFields on a live object.
func managed(t *testing.T, live []byte, entries ...map[string]any) []byte {
	t.Helper()
	if len(entries) == 0 {
		return live
	}
	var object map[string]any
	if err := json.Unmarshal(live, &object); err != nil {
		t.Fatal(err)
	}
	meta, _ := object["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		object["metadata"] = meta
	}
	meta["managedFields"] = entries
	out, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// told is a result in the short form the tables below are written in: the
// change, the path and the upgrade, with "expected" when it is not counted.
func told(result Result) []string {
	out := make([]string, 0, len(result.Fields))
	for _, f := range result.Fields {
		line := f.Change + " " + f.Path + " " + f.Upgrade
		if f.Expected != "" {
			line += " expected"
		}
		out = append(out, line)
	}
	sort.Strings(out)
	return out
}

const deployment = `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, labels: {app: web}}
spec:
  replicas: 2
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
      - name: web
        image: web:1.0
        resources: {limits: {cpu: 1000m, memory: 1Gi}}
        ports: [{containerPort: 53, protocol: TCP}, {containerPort: 53, protocol: UDP}]
        env: [{name: MODE, value: a}]
`

// storedDeployment is the same object as an API server gives it back: defaults
// filled in, quantities in its own spelling.
const storedDeployment = `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
  uid: 11111111-2222-3333-4444-555555555555
  resourceVersion: "812"
  generation: 4
  creationTimestamp: "2026-05-01T10:00:00Z"
  labels: {app: web, app.kubernetes.io/managed-by: Helm}
  annotations:
    deployment.kubernetes.io/revision: "3"
    meta.helm.sh/release-name: web
    meta.helm.sh/release-namespace: shop
spec:
  progressDeadlineSeconds: 600
  replicas: 2
  revisionHistoryLimit: 10
  selector: {matchLabels: {app: web}}
  strategy: {type: RollingUpdate, rollingUpdate: {maxSurge: 25%, maxUnavailable: 25%}}
  template:
    metadata: {creationTimestamp: null, labels: {app: web}}
    spec:
      containers:
      - name: web
        image: web:1.0
        imagePullPolicy: IfNotPresent
        resources: {limits: {cpu: "1", memory: 1Gi}}
        ports: [{containerPort: 53, protocol: TCP}, {containerPort: 53, protocol: UDP}]
        env: [{name: MODE, value: a}]
        terminationMessagePath: /dev/termination-log
        terminationMessagePolicy: File
      dnsPolicy: ClusterFirst
      restartPolicy: Always
      schedulerName: default-scheduler
      securityContext: {}
      terminationGracePeriodSeconds: 30
status: {readyReplicas: 2}
`

func swap(document string, pairs ...string) string {
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(document, pairs[i]) {
			panic("nothing to replace: " + pairs[i])
		}
		document = strings.Replace(document, pairs[i], pairs[i+1], 1)
	}
	return document
}

const containerFields = `{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"web\"}":%s}}}}}`

func TestCompare(t *testing.T) {
	imageBy := func(name string, at time.Time) map[string]any {
		return owned(name, at, fmt.Sprintf(containerFields, `{"f:image":{}}`))
	}
	tests := []struct {
		name           string
		declared, live string
		managers       []map[string]any
		opts           *Options
		want           []string
	}{
		{
			name:     "defaults, quantities and the API server's own fields are not drift",
			declared: deployment, live: storedDeployment,
		},
		{
			name:     "a kubectl patch of the image",
			declared: deployment, live: swap(storedDeployment, "web:1.0", "web:2.0"),
			managers: []map[string]any{imageBy("kubectl-patch", later)},
			want:     []string{"changed spec.template.spec.containers[web].image overwrites"},
		},
		{
			name:     "a difference with no ownership record at all is drift",
			declared: deployment, live: swap(storedDeployment, "web:1.0", "web:2.0"),
			want: []string{"changed spec.template.spec.containers[web].image overwrites"},
		},
		{
			name:     "an operator's change is drift too",
			declared: deployment, live: swap(storedDeployment, "web:1.0", "web:2.0"),
			managers: []map[string]any{imageBy("image-operator", later)},
			want:     []string{"changed spec.template.spec.containers[web].image overwrites"},
		},
		{
			name:     "an edit in the KubeMG console after the release",
			declared: deployment, live: swap(storedDeployment, "web:1.0", "web:2.0"),
			managers: []map[string]any{imageBy("Go-http-client", later)},
			want:     []string{"changed spec.template.spec.containers[web].image overwrites"},
		},
		{
			name:     "an admission webhook rewrote the image as Helm wrote it",
			declared: deployment, live: swap(storedDeployment, "web:1.0", "mirror/web:1.0"),
			managers: []map[string]any{imageBy("helm", installed)},
			want:     []string{"changed spec.template.spec.containers[web].image overwrites expected"},
		},
		{
			name:     "the same, released from KubeMG",
			declared: deployment, live: swap(storedDeployment, "web:1.0", "mirror/web:1.0"),
			managers: []map[string]any{imageBy("Go-http-client", installed)},
			opts:     &Options{Current: true, Written: installed, Gateway: true},
			want:     []string{"changed spec.template.spec.containers[web].image overwrites expected"},
		},
		{
			name:     "a console edit made before the helm command line wrote the release",
			declared: deployment, live: swap(storedDeployment, "web:1.0", "web:2.0"),
			managers: []map[string]any{imageBy("Go-http-client", installed.Add(-time.Hour))},
			want:     []string{"changed spec.template.spec.containers[web].image overwrites"},
		},
		{
			name:     "Helm's own write excuses nothing when a later run failed part way",
			declared: deployment, live: swap(storedDeployment, "web:1.0", "web:2.0"),
			managers: []map[string]any{imageBy("helm", installed)},
			opts:     &Options{Current: false, Written: installed},
			want:     []string{"changed spec.template.spec.containers[web].image overwrites"},
		},
		{
			name:     "an autoscaler owns the replica count",
			declared: deployment, live: swap(storedDeployment, "replicas: 2", "replicas: 7"),
			managers: []map[string]any{scaled(owned("kube-controller-manager", later, `{"f:spec":{"f:replicas":{}}}`))},
			want:     []string{"changed spec.replicas overwrites expected"},
		},
		{
			name:     "kubectl scale is a person, not an autoscaler",
			declared: deployment, live: swap(storedDeployment, "replicas: 2", "replicas: 7"),
			managers: []map[string]any{scaled(owned("kubectl", later, `{"f:spec":{"f:replicas":{}}}`))},
			want:     []string{"changed spec.replicas overwrites"},
		},
		{
			name:     "a chart that leaves replicas out says nothing about them",
			declared: swap(deployment, "  replicas: 2\n", ""), live: swap(storedDeployment, "replicas: 2", "replicas: 7"),
			managers: []map[string]any{scaled(owned("kube-controller-manager", later, `{"f:spec":{"f:replicas":{}}}`))},
		},
		{
			name:     "an added env variable is left, a removed one is restored",
			declared: deployment, live: swap(storedDeployment, "{name: MODE, value: a}", "{name: DEBUG, value: b}"),
			want: []string{
				"extra spec.template.spec.containers[web].env[DEBUG] leaves",
				"missing spec.template.spec.containers[web].env[MODE] restores",
			},
		},
		{
			name:     "a sidecar injected while Helm wrote",
			declared: deployment, live: swap(storedDeployment, "      dnsPolicy", "      - {name: proxy, image: proxy:1}\n      dnsPolicy"),
			managers: []map[string]any{owned("helm", installed,
				`{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"proxy\"}":{".":{},"f:image":{}}}}}}}`)},
			want: []string{"extra spec.template.spec.containers[proxy] leaves expected"},
		},
		{
			// As an API server records it: what admission adds has no owner.
			name:     "a label a webhook added, with nobody recorded for it",
			declared: deployment, live: swap(storedDeployment, "metadata: {creationTimestamp: null, ",
				`metadata: {annotations: {injected: "yes"}, `),
			managers: []map[string]any{owned("helm", installed, fmt.Sprintf(containerFields, `{"f:image":{}}`))},
			want:     []string{"extra spec.template.metadata.annotations.injected leaves expected"},
		},
		{
			name:     "a sidecar somebody added",
			declared: deployment, live: swap(storedDeployment, "      dnsPolicy", "      - {name: shell, image: sh:1}\n      dnsPolicy"),
			managers: []map[string]any{owned("kubectl-edit", later,
				`{"f:spec":{"f:template":{"f:spec":{"f:containers":{"k:{\"name\":\"shell\"}":{".":{},"f:image":{}}}}}}}`)},
			want: []string{"extra spec.template.spec.containers[shell] leaves"},
		},
		{
			name:     "a field the chart never set, set by hand",
			declared: deployment, live: swap(storedDeployment, "imagePullPolicy: IfNotPresent", "imagePullPolicy: Always"),
			managers: []map[string]any{owned("kubectl-edit", later, fmt.Sprintf(containerFields, `{"f:imagePullPolicy":{}}`))},
			want:     []string{"extra spec.template.spec.containers[web].imagePullPolicy leaves"},
		},
		{
			name:     "a rollout restart",
			declared: deployment, live: swap(storedDeployment, "metadata: {creationTimestamp: null, ",
				`metadata: {annotations: {kubectl.kubernetes.io/restartedAt: "2026-05-03T10:00:00Z"}, `),
			want: []string{`extra spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"] leaves expected`},
		},
		{
			name:     "the order of two ports with one number does not matter",
			declared: deployment, live: swap(storedDeployment,
				"[{containerPort: 53, protocol: TCP}, {containerPort: 53, protocol: UDP}]",
				"[{containerPort: 53, protocol: UDP}, {containerPort: 53, protocol: TCP}]"),
		},
		{
			name:     "the selector cannot be changed back",
			declared: deployment, live: swap(storedDeployment, "selector: {matchLabels: {app: web}}", "selector: {matchLabels: {app: old}}"),
			want: []string{"changed spec.selector.matchLabels.app refused"},
		},
		{
			name:     "server-side apply stops at a field another tool owns",
			declared: deployment, live: swap(storedDeployment, "web:1.0", "web:2.0"),
			managers: []map[string]any{imageBy("kubectl-edit", later)},
			opts:     &Options{Current: true, Written: installed, ServerSide: true},
			want:     []string{"changed spec.template.spec.containers[web].image conflicts"},
		},
		{
			name:     "server-side apply stops at an autoscaler too, which is still not drift",
			declared: deployment, live: swap(storedDeployment, "replicas: 2", "replicas: 5"),
			opts:     &Options{Current: true, Written: installed, ServerSide: true},
			managers: []map[string]any{scaled(owned("kube-controller-manager", later, `{"f:spec":{"f:replicas":{}}}`))},
			want:     []string{"changed spec.replicas conflicts expected"},
		},
		{
			name:     "server-side apply does not conflict with Helm's own write, even a failed one",
			declared: deployment, live: swap(storedDeployment, "replicas: 2", "replicas: 5"),
			opts:     &Options{Written: installed, ServerSide: true},
			managers: []map[string]any{owned("helm", later, `{"f:spec":{"f:replicas":{}}}`)},
			want:     []string{"changed spec.replicas overwrites"},
		},
		{
			name: "server-side apply stops at an addition in a list owned as one value",
			declared: `
{apiVersion: networking.k8s.io/v1, kind: NetworkPolicy, metadata: {name: n},
 spec: {podSelector: {}, ingress: [{from: [{podSelector: {}}]}]}}`,
			live: `
{apiVersion: networking.k8s.io/v1, kind: NetworkPolicy, metadata: {name: n},
 spec: {podSelector: {}, ingress: [{from: [{podSelector: {}}], ports: [{port: 22}]}]}}`,
			opts:     &Options{Current: true, Written: installed, ServerSide: true},
			managers: []map[string]any{owned("kubectl-edit", later, `{"f:spec":{"f:ingress":{}}}`)},
			want:     []string{"extra spec.ingress[0].ports conflicts"},
		},
		{
			// Nobody else owns stringData, so there is nothing to conflict with.
			name:     "server-side apply puts stringData back",
			declared: "{apiVersion: v1, kind: Secret, metadata: {name: s}, stringData: {k: a}, data: {d: YQ==}}",
			live:     "{apiVersion: v1, kind: Secret, metadata: {name: s}, type: Opaque, data: {k: Yg==, d: Yg==}}",
			opts:     &Options{Current: true, Written: installed, ServerSide: true},
			managers: []map[string]any{owned("kubectl-patch", later, `{"f:data":{"f:k":{},"f:d":{}}}`)},
			want:     []string{"changed data.d conflicts", "changed data.k overwrites"},
		},
		{
			name: "a claim template is stored with more than the chart wrote, whoever wrote last",
			declared: `
{apiVersion: apps/v1, kind: StatefulSet, metadata: {name: s}, spec: {serviceName: s,
 volumeClaimTemplates: [{metadata: {name: data}, spec: {accessModes: [ReadWriteOnce]}}]}}`,
			live: `
{apiVersion: apps/v1, kind: StatefulSet, metadata: {name: s}, spec: {serviceName: s,
 volumeClaimTemplates: [{apiVersion: v1, kind: PersistentVolumeClaim, metadata: {name: data},
  spec: {accessModes: [ReadWriteOnce], volumeMode: Filesystem}, status: {phase: Pending}}]}}`,
			opts:     &Options{Written: installed},
			managers: []map[string]any{owned("Go-http-client", later, `{"f:spec":{"f:volumeClaimTemplates":{}}}`)},
			want:     []string{},
		},
		{
			name: "null, false, zero and empty in a manifest declare nothing",
			declared: `
apiVersion: v1
kind: Pod
metadata: {name: p, annotations: null}
spec: {hostNetwork: false, nodeName: "", nodeSelector: {}, tolerations: [], affinity: null, containers: [{name: a, image: a}]}`,
			live: `
apiVersion: v1
kind: Pod
metadata: {name: p}
spec: {containers: [{name: a, image: a}]}`,
		},
		{
			name:     "an explicit zero the cluster has changed is drift",
			declared: `{apiVersion: apps/v1, kind: Deployment, metadata: {name: p}, spec: {replicas: 0}}`,
			live:     `{apiVersion: apps/v1, kind: Deployment, metadata: {name: p}, spec: {replicas: 3}}`,
			want:     []string{"changed spec.replicas overwrites"},
		},
		{
			name:     "a false somebody turned on is drift",
			declared: `{apiVersion: v1, kind: Pod, metadata: {name: p}, spec: {hostNetwork: false, containers: []}}`,
			live:     `{apiVersion: v1, kind: Pod, metadata: {name: p}, spec: {hostNetwork: true, containers: []}}`,
			managers: []map[string]any{owned("kubectl-edit", later, `{"f:spec":{"f:hostNetwork":{}}}`)},
			want:     []string{"changed spec.hostNetwork overwrites"},
		},
		{
			name: "an empty value is a value, unless the cluster itself filled it in",
			declared: `
{apiVersion: v1, kind: Service, metadata: {name: s}, spec: {clusterIP: "", sessionAffinity: "", externalName: "",
 externalIPs: [], ports: [{port: 80, protocol: ""}]}}`,
			live: `
{apiVersion: v1, kind: Service, metadata: {name: s}, spec: {clusterIP: 10.0.0.1, sessionAffinity: None, externalName: x,
 externalIPs: [1.2.3.4], ports: [{port: 80, protocol: TCP}]}}`,
			managers: []map[string]any{
				owned("helm", installed, `{"f:spec":{"f:sessionAffinity":{},"f:ports":{}}}`),
				owned("kubectl-edit", later, `{"f:spec":{"f:externalName":{},"f:externalIPs":{}}}`),
			},
			want: []string{"changed spec.externalIPs overwrites", "changed spec.externalName overwrites"},
		},
		{
			name: "a webhook's certificate",
			declared: `
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: w}
webhooks: [{name: a.example.com, clientConfig: {caBundle: Cg==, service: {name: s, namespace: n}}}]`,
			live: `
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: w}
webhooks: [{name: a.example.com, clientConfig: {caBundle: QUJD, service: {name: s, namespace: n, port: 443}}}]`,
			managers: []map[string]any{owned("cainjector", later,
				`{"f:webhooks":{"k:{\"name\":\"a.example.com\"}":{"f:clientConfig":{"f:caBundle":{}}}}}`)},
			want: []string{"changed webhooks[a.example.com].clientConfig.caBundle overwrites expected"},
		},
		{
			name:     "what the API server completes in a list Helm wrote",
			declared: `{apiVersion: v1, kind: LimitRange, metadata: {name: l}, spec: {limits: [{type: Container, default: {cpu: 1}}]}}`,
			live: `{apiVersion: v1, kind: LimitRange, metadata: {name: l},
 spec: {limits: [{type: Container, default: {cpu: "1"}, defaultRequest: {cpu: "1"}}]}}`,
			managers: []map[string]any{owned("helm", installed, `{"f:spec":{"f:limits":{}}}`)},
		},
		{
			name:     "a Service made again by hand",
			declared: `{apiVersion: v1, kind: Service, metadata: {name: s}, spec: {ports: [{port: 80}, {port: 81}]}}`,
			live: `{apiVersion: v1, kind: Service, metadata: {name: s},
 spec: {type: ClusterIP, ports: [{port: 80, targetPort: 80, protocol: TCP}, {port: 81, targetPort: 9, protocol: TCP}]}}`,
			managers: []map[string]any{owned("kubectl-create", later, `{"f:spec":{"f:type":{},"f:ports":{
"k:{\"port\":80,\"protocol\":\"TCP\"}":{"f:port":{},"f:targetPort":{},"f:protocol":{}},
"k:{\"port\":81,\"protocol\":\"TCP\"}":{"f:port":{},"f:targetPort":{},"f:protocol":{}}}}}`)},
			want: []string{"extra spec.ports[81].targetPort leaves"},
		},
		{
			name: "an aggregated role's rules",
			declared: `
{apiVersion: rbac.authorization.k8s.io/v1, kind: ClusterRole, metadata: {name: r},
 aggregationRule: {clusterRoleSelectors: [{matchLabels: {x: "y"}}]}, rules: []}`,
			live: `
{apiVersion: rbac.authorization.k8s.io/v1, kind: ClusterRole, metadata: {name: r},
 aggregationRule: {clusterRoleSelectors: [{matchLabels: {x: "y"}}]}, rules: [{apiGroups: [""], resources: [pods], verbs: [get]}]}`,
			want: []string{"changed rules overwrites expected"},
		},
		{
			name: "a rule added to a role is removed by the next upgrade",
			declared: `
{apiVersion: rbac.authorization.k8s.io/v1, kind: Role, metadata: {name: r},
 rules: [{apiGroups: [""], resources: [pods], verbs: [get]}]}`,
			live: `
{apiVersion: rbac.authorization.k8s.io/v1, kind: Role, metadata: {name: r},
 rules: [{apiGroups: [""], resources: [pods], verbs: [get]}, {apiGroups: [""], resources: [secrets], verbs: [get]}]}`,
			want: []string{"changed rules overwrites"},
		},
		{
			name: "something added to an entry is not another order",
			declared: `
{apiVersion: networking.k8s.io/v1, kind: NetworkPolicy, metadata: {name: n},
 spec: {podSelector: {}, ingress: [{from: [{podSelector: {}}]}]}}`,
			live: `
{apiVersion: networking.k8s.io/v1, kind: NetworkPolicy, metadata: {name: n},
 spec: {podSelector: {}, ingress: [{from: [{podSelector: {}}], ports: [{port: 22}]}]}}`,
			managers: []map[string]any{owned("kubectl-edit", later, `{"f:spec":{"f:ingress":{}}}`)},
			want:     []string{"extra spec.ingress[0].ports removes"},
		},
		{
			name: "an autoscaler's metrics come back in another order",
			declared: `
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata: {name: h}
spec:
  maxReplicas: 5
  scaleTargetRef: {kind: Deployment, name: web}
  metrics:
  - {type: Resource, resource: {name: memory, target: {type: Utilization, averageUtilization: 80}}}
  - {type: Resource, resource: {name: cpu, target: {type: Utilization, averageUtilization: 70}}}`,
			live: `
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata: {name: h}
spec:
  maxReplicas: 5
  minReplicas: 1
  scaleTargetRef: {kind: Deployment, name: web}
  metrics:
  - {type: Resource, resource: {name: cpu, target: {type: Utilization, averageUtilization: 70}}}
  - {type: Resource, resource: {name: memory, target: {type: Utilization, averageUtilization: 80}}}`,
			want: []string{"changed spec.metrics overwrites expected"},
		},
		{
			name:     "the order of a command is its meaning",
			declared: `{apiVersion: v1, kind: Pod, metadata: {name: p}, spec: {containers: [{name: a, image: a, command: [a, b]}]}}`,
			live:     `{apiVersion: v1, kind: Pod, metadata: {name: p}, spec: {containers: [{name: a, image: a, command: [b, a]}]}}`,
			want: []string{
				"changed spec.containers[a].command[0] overwrites",
				"changed spec.containers[a].command[1] overwrites",
			},
		},
		{
			name:     "a custom resource depends on which tool upgrades",
			declared: `{apiVersion: example.com/v1, kind: Widget, metadata: {name: w}, spec: {size: 1, tags: [a]}}`,
			live:     `{apiVersion: example.com/v1, kind: Widget, metadata: {name: w}, spec: {size: 2, tags: [a], filled: x}}`,
			want:     []string{"changed spec.size depends"},
		},
		{
			name:     "a custom resource's amounts may be spelled differently",
			declared: `{apiVersion: example.com/v1, kind: Widget, metadata: {name: w}, spec: {resources: {limits: {cpu: 1000m}}, ratio: 1}}`,
			live:     `{apiVersion: example.com/v1, kind: Widget, metadata: {name: w}, spec: {resources: {limits: {cpu: 1}}, ratio: 1.0}}`,
		},
		{
			name:     "a built-in field this build does not know is still compared",
			declared: `{apiVersion: v1, kind: Pod, metadata: {name: p}, spec: {futureField: a, containers: [{name: a, image: a}]}}`,
			live:     `{apiVersion: v1, kind: Pod, metadata: {name: p}, spec: {futureField: b, containers: [{name: a, image: a}]}}`,
			want:     []string{"changed spec.futureField overwrites"},
		},
		{
			name:     "a grown claim cannot be shrunk",
			declared: `{apiVersion: v1, kind: PersistentVolumeClaim, metadata: {name: c}, spec: {resources: {requests: {storage: 1Gi}}}}`,
			live:     `{apiVersion: v1, kind: PersistentVolumeClaim, metadata: {name: c}, spec: {resources: {requests: {storage: 2Gi}}}}`,
			want:     []string{"changed spec.resources.requests.storage refused"},
		},
		{
			name:     "stringData is compared as the data it becomes",
			declared: `{apiVersion: v1, kind: Secret, metadata: {name: s}, stringData: {a: hello}}`,
			live:     `{apiVersion: v1, kind: Secret, metadata: {name: s}, type: Opaque, data: {a: aGVsbG8=}}`,
		},
		{
			name:     "a ConfigMap key changed, added and removed",
			declared: `{apiVersion: v1, kind: ConfigMap, metadata: {name: s}, data: {a: "1", b: "2"}}`,
			live:     `{apiVersion: v1, kind: ConfigMap, metadata: {name: s}, data: {a: "9", c: "3"}}`,
			want:     []string{"changed data.a overwrites", "extra data.c leaves", "missing data.b restores"},
		},
		{
			name:     "a spec nobody has touched since Helm created it",
			declared: `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: i}, spec: {ingressClassName: a}}`,
			live:     `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: i, generation: 1}, spec: {}}`,
			managers: []map[string]any{owned("helm", installed, `{"f:spec":{"f:rules":{}}}`)},
			want:     []string{"missing spec.ingressClassName restores expected"},
		},
		{
			name:     "an object deleted and made again by hand is not untouched",
			declared: `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: i}, spec: {ingressClassName: a}}`,
			live:     `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: i, generation: 1}, spec: {}}`,
			managers: []map[string]any{owned("kubectl-create", later, `{"f:spec":{"f:rules":{}}}`)},
			want:     []string{"missing spec.ingressClassName restores"},
		},
		{
			name:     "a label a controller keeps is shown and not counted",
			declared: `{apiVersion: v1, kind: Service, metadata: {name: s}, spec: {ports: [{port: 80}]}}`,
			live: `
{apiVersion: v1, kind: Service, metadata: {name: s, labels: {team: a, seen: b}},
 spec: {clusterIP: 10.0.0.9, clusterIPs: [10.0.0.9], type: ClusterIP, ports: [{port: 80, protocol: TCP, targetPort: 80, nodePort: 30000}]}}`,
			managers: []map[string]any{
				owned("labeller", later, `{"f:metadata":{"f:labels":{"f:seen":{}}}}`),
				owned("kubectl-label", later, `{"f:metadata":{"f:labels":{"f:team":{}}}}`),
			},
			want: []string{"extra metadata.labels.seen leaves expected", "extra metadata.labels.team leaves"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := settled
			if tt.opts != nil {
				opts = *tt.opts
			}
			live := managed(t, asJSON(t, tt.live), tt.managers...)
			result, err := Compare(asJSON(t, tt.declared), live, opts)
			if err != nil {
				t.Fatal(err)
			}
			want := tt.want
			if want == nil {
				want = []string{}
			}
			if got := told(result); !reflect.DeepEqual(got, want) {
				t.Errorf("\n got %q\nwant %q", got, want)
			}
		})
	}
}

// A tool that deletes an object and makes it again owns every default in it.
func TestCompareKnowsTheDefaultsOfAnObjectMadeAgain(t *testing.T) {
	declared := `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec: {template: {spec: {containers: [{name: web, image: a, livenessProbe: {httpGet: {port: 1}}}]}}}`
	live := `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  replicas: 1
  strategy: {type: RollingUpdate, rollingUpdate: {maxSurge: 25%, maxUnavailable: 25%}}
  template:
    spec:
      dnsPolicy: ClusterFirst
      terminationGracePeriodSeconds: 90
      containers:
      - {name: web, image: a, terminationMessagePolicy: File,
         livenessProbe: {timeoutSeconds: 1, periodSeconds: 5, httpGet: {port: 1, scheme: HTTP}}}`
	fields := `{"f:spec":{"f:replicas":{},"f:strategy":{"f:type":{},"f:rollingUpdate":{"f:maxSurge":{},"f:maxUnavailable":{}}},
"f:template":{"f:spec":{"f:dnsPolicy":{},"f:terminationGracePeriodSeconds":{},"f:containers":{"k:{\"name\":\"web\"}":{
"f:image":{},"f:terminationMessagePolicy":{},"f:livenessProbe":{"f:timeoutSeconds":{},"f:periodSeconds":{},
"f:httpGet":{"f:port":{},"f:scheme":{}}}}}}}}}`
	document := managed(t, asJSON(t, live), owned("kubectl-create", later, fields))
	result, err := Compare(asJSON(t, declared), document, settled)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"extra spec.template.spec.containers[web].livenessProbe.periodSeconds leaves",
		"extra spec.template.spec.terminationGracePeriodSeconds leaves",
	}
	if got := told(result); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}

// What is said about an upgrade has to be what the engine does: the merge
// KubeMG upgrades with is run on the same documents, and every field that was
// to be overwritten or restored has to be gone afterwards, and nothing else.
func TestCompareAgreesWithTheMerge(t *testing.T) {
	live := asJSON(t, swap(storedDeployment,
		"web:1.0", "web:2.0",
		"replicas: 2", "replicas: 7",
		"{name: MODE, value: a}", "{name: DEBUG, value: b}",
		"labels: {app: web, app", "labels: {app: other, mine: x, app"))
	declared := asJSON(t, deployment)
	before, err := Compare(declared, live, settled)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := helm.ThreeWayMerge(declared, declared, live)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Compare(declared, merged, settled)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, f := range before.Fields {
		if f.Upgrade == Leaves {
			left = append(left, f.Path)
		}
	}
	var still []string
	for _, f := range after.Fields {
		still = append(still, f.Path)
	}
	if len(before.Fields) != 6 || len(left) != 2 || !reflect.DeepEqual(left, still) {
		t.Errorf("before %q, after %q", told(before), told(after))
	}
}

func TestCompareNamesTheToolAndTheTime(t *testing.T) {
	live := managed(t, asJSON(t, swap(storedDeployment, "web:1.0", "web:2.0")),
		owned("helm", installed, `{"f:spec":{"f:replicas":{}}}`),
		owned("kubectl-set", later, fmt.Sprintf(containerFields, `{"f:image":{}}`)))
	result, err := Compare(asJSON(t, deployment), live, settled)
	if err != nil || len(result.Fields) != 1 {
		t.Fatalf("%v %+v", err, result)
	}
	f := result.Fields[0]
	if f.By != "kubectl-set" || f.At == nil || !f.At.Equal(later) || f.Declared != "web:1.0" || f.Live != "web:2.0" {
		t.Errorf("got %+v", f)
	}
}

// A value that may be a credential never leaves the comparison.
func TestCompareWithholdsValues(t *testing.T) {
	tests := map[string][2]string{
		"a secret": {
			`{apiVersion: v1, kind: Secret, metadata: {name: s}, data: {k: aHVudGVyMg==}}`,
			`{apiVersion: v1, kind: Secret, metadata: {name: s}, data: {k: c3dvcmRmaXNo, n: bmV3LWtleQ==}}`,
		},
		"a secret's annotation": {
			`{apiVersion: v1, kind: Secret, metadata: {name: s, annotations: {note: hunter2}}}`,
			`{apiVersion: v1, kind: Secret, metadata: {name: s, annotations: {note: swordfish}}}`,
		},
		"stringData": {
			`{apiVersion: v1, kind: Secret, metadata: {name: s}, stringData: {k: hunter2}}`,
			`{apiVersion: v1, kind: Secret, metadata: {name: s}, data: {k: c3dvcmRmaXNo}}`,
		},
		"a config map": {
			`{apiVersion: v1, kind: ConfigMap, metadata: {name: s}, data: {k: hunter2}}`,
			`{apiVersion: v1, kind: ConfigMap, metadata: {name: s}, data: {k: swordfish}}`,
		},
		"an env variable": {
			`{apiVersion: v1, kind: Pod, metadata: {name: p}, spec: {containers: [{name: a, env: [{name: K, value: hunter2}]}]}}`,
			`{apiVersion: v1, kind: Pod, metadata: {name: p}, spec: {containers: [{name: a, env: [{name: K, value: swordfish}]}]}}`,
		},
		"an argument": {
			`{apiVersion: v1, kind: Pod, metadata: {name: p}, spec: {containers: [{name: a, args: [hunter2]}]}}`,
			`{apiVersion: v1, kind: Pod, metadata: {name: p}, spec: {containers: [{name: a, args: [swordfish]}]}}`,
		},
		"a custom resource": {
			`{apiVersion: example.com/v1, kind: Db, metadata: {name: d}, spec: {x: {y: hunter2}}}`,
			`{apiVersion: example.com/v1, kind: Db, metadata: {name: d}, spec: {x: {y: swordfish}}}`,
		},
	}
	for name, documents := range tests {
		t.Run(name, func(t *testing.T) {
			result, err := Compare(asJSON(t, documents[0]), asJSON(t, documents[1]), settled)
			if err != nil || len(result.Fields) == 0 {
				t.Fatalf("%v %+v", err, result)
			}
			out, _ := json.Marshal(result)
			for _, secret := range []string{"hunter2", "swordfish", "aHVudGVyMg", "c3dvcmRmaXNo", "bmV3LWtleQ"} {
				if strings.Contains(string(out), secret) {
					t.Errorf("the value is shown: %s", out)
				}
			}
			if !result.Fields[0].Hidden {
				t.Errorf("not said to be withheld: %s", out)
			}
		})
	}
}

// What cannot be compared is an error, which callers show as unknown.
func TestCompareRefusesWhatItCannotRead(t *testing.T) {
	object := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a"}}`
	for name, documents := range map[string][2]string{
		"no live object":  {object, `null`},
		"broken answer":   {object, `{"apiVersion":`},
		"another kind":    {object, `{"apiVersion":"v1","kind":"Status"}`},
		"no kind at all":  {`{"apiVersion":"v1"}`, `{"apiVersion":"v1"}`},
		"broken manifest": {`[]`, object},
	} {
		if result, err := Compare([]byte(documents[0]), []byte(documents[1]), settled); err == nil {
			t.Errorf("%s: no error, got %+v", name, result)
		}
	}
}

func TestCompareSaysWhenThereIsMore(t *testing.T) {
	data := map[string]string{}
	for i := 0; i < maxFields+5; i++ {
		data[fmt.Sprintf("k%d", i)] = "v"
	}
	object := func(data map[string]string) []byte {
		out, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": data})
		return out
	}
	result, err := Compare(object(data), object(map[string]string{"k0": "v2"}), settled)
	if err != nil || len(result.Fields) != maxFields || !result.Truncated {
		t.Errorf("err %v, %d fields, truncated %v", err, len(result.Fields), result.Truncated)
	}
}

func TestExpectedAbsence(t *testing.T) {
	if ExpectedAbsence(asJSON(t, `{apiVersion: batch/v1, kind: Job, spec: {ttlSecondsAfterFinished: 60}}`)) == "" {
		t.Error("a Job that deletes itself is reported as missing")
	}
	if ExpectedAbsence(asJSON(t, `{apiVersion: batch/v1, kind: Job, spec: {}}`)) != "" {
		t.Error("a Job that should still be there is excused")
	}
}
