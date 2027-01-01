// Package fakecluster answers Kubernetes API reads from objects held in memory,
// for tests of what is done with the answers. It answers as an API server does
// where that can give something away: a page's token names the last object on
// it, a list says how many objects remain, and a table can carry whole objects.
package fakecluster

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Object is one object as the cluster holds it.
type Object = map[string]any

// Cluster holds the objects, by the path of their collection.
type Cluster struct {
	mu      sync.Mutex
	objects map[string][]Object
	// Fail answers a path itself when it returns a status that is not 0.
	Fail  func(path string) int
	calls []string
}

// New is an empty cluster.
func New() *Cluster { return &Cluster{objects: map[string][]Object{}} }

var resources = map[string]string{
	"Pod": "pods", "Deployment": "deployments", "ReplicaSet": "replicasets", "StatefulSet": "statefulsets",
	"DaemonSet": "daemonsets", "Job": "jobs", "CronJob": "cronjobs", "Service": "services", "Secret": "secrets",
	"Event": "events", "Ingress": "ingresses", "HorizontalPodAutoscaler": "horizontalpodautoscalers",
	"Kafka": "kafkas", "StrimziPodSet": "strimzipodsets",
}

func root(apiVersion string) string {
	if strings.Contains(apiVersion, "/") {
		return "/apis/" + apiVersion
	}
	return "/api/" + apiVersion
}

// Add puts an object in the cluster, replacing one of the same name.
func (c *Cluster) Add(objects ...Object) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, object := range objects {
		at := root(object["apiVersion"].(string)) + "/namespaces/" + meta(object, "namespace") + "/" + resources[object["kind"].(string)]
		kept := slices.DeleteFunc(slices.Clone(c.objects[at]), func(old Object) bool {
			return meta(old, "name") == meta(object, "name")
		})
		kept = append(kept, object)
		slices.SortFunc(kept, func(a, b Object) int { return strings.Compare(meta(a, "name"), meta(b, "name")) })
		c.objects[at] = kept
	}
}

func meta(object Object, field string) string {
	value, _ := object["metadata"].(map[string]any)[field].(string)
	return value
}

// Calls are the paths asked for, in order.
func (c *Cluster) Calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

// Forget clears Calls.
func (c *Cluster) Forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = nil
}

func status(code int, message string) (int, []byte) {
	body, _ := json.Marshal(Object{"kind": "Status", "apiVersion": "v1", "status": "Failure", "message": message, "code": code})
	return code, body
}

func answer(value any) (int, []byte) {
	body, _ := json.Marshal(value)
	return 200, body
}

// Get answers one GET.
func (c *Cluster) Get(full, accept string) (int, []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, full)
	path, raw, _ := strings.Cut(full, "?")
	query, _ := url.ParseQuery(raw)
	if c.Fail != nil {
		if code := c.Fail(path); code != 0 {
			return status(code, "the fake was told to fail")
		}
	}
	if strings.HasSuffix(path, "/log") {
		name := path[strings.LastIndex(strings.TrimSuffix(path, "/log"), "/")+1 : len(path)-len("/log")]
		return 200, []byte("a line from " + name + "\n")
	}
	if objects, ok := c.objects[path]; ok || strings.Contains(path, "/namespaces/") && slices.Contains(values(resources), path[strings.LastIndex(path, "/")+1:]) {
		return list(path, objects, query, accept)
	}
	if collection, name, ok := cutLast(path); ok {
		for _, object := range c.objects[collection] {
			if meta(object, "name") == name {
				return one(object, query, accept)
			}
		}
		if strings.Contains(path, "/namespaces/") {
			return status(404, fmt.Sprintf("%s %q not found", collection[strings.LastIndex(collection, "/")+1:], name))
		}
	}
	return c.discovery(path)
}

func values(from map[string]string) []string {
	out := []string{}
	for _, value := range from {
		out = append(out, value)
	}
	return out
}

func cutLast(path string) (string, string, bool) {
	at := strings.LastIndex(path, "/")
	if at <= 0 {
		return "", "", false
	}
	return path[:at], path[at+1:], true
}

func (c *Cluster) discovery(path string) (int, []byte) {
	if group, ok := strings.CutPrefix(path, "/apis/"); ok && !strings.Contains(group, "/") {
		versions := []Object{}
		for collection := range c.objects {
			version, inGroup := strings.CutPrefix(collection, path+"/")
			version, _, _ = strings.Cut(version, "/")
			one := Object{"groupVersion": group + "/" + version, "version": version}
			if inGroup && !slices.ContainsFunc(versions, func(had Object) bool { return had["version"] == version }) {
				versions = append(versions, one)
			}
		}
		if len(versions) > 0 {
			return answer(Object{"kind": "APIGroup", "name": group, "versions": versions, "preferredVersion": versions[0]})
		}
	}
	found := []Object{}
	for collection, objects := range c.objects {
		if strings.HasPrefix(collection, path+"/namespaces/") && len(objects) > 0 {
			found = append(found, Object{"name": collection[strings.LastIndex(collection, "/")+1:],
				"kind": objects[0]["kind"], "namespaced": true})
		}
	}
	if len(found) == 0 && path != "/api" && path != "/apis" {
		return status(404, "the server could not find the requested resource")
	}
	return answer(Object{"kind": "APIResourceList", "resources": found})
}

func onlyMetadata(object Object) Object {
	return Object{"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1", "metadata": object["metadata"]}
}

func one(object Object, query url.Values, accept string) (int, []byte) {
	switch {
	case strings.Contains(accept, "as=Table"):
		return answer(table([]Object{object}, query, Object{"resourceVersion": "77"}))
	case strings.Contains(accept, "as=PartialObjectMetadata"):
		return answer(onlyMetadata(object))
	}
	return answer(object)
}

// Columns are the columns of every table here, the wide ones last.
var Columns = []string{"Name", "Ready", "Status", "Restarts", "Age", "IP", "Node", "Message", "Brand New Column"}

func table(objects []Object, query url.Values, listMeta Object) Object {
	columns, rows := []Object{}, []Object{}
	for i, name := range Columns {
		columns = append(columns, Object{"name": name, "type": "string", "priority": max(0, i-4)})
	}
	for _, object := range objects {
		cells := []any{meta(object, "name")}
		for _, column := range Columns[1:] {
			if column == "Message" {
				cells = append(cells, "EVENT-MESSAGE")
				continue
			}
			cells = append(cells, column+" of "+meta(object, "name"))
		}
		row := Object{"cells": cells, "object": onlyMetadata(object)}
		if query.Get("includeObject") == "Object" {
			row["object"] = object
		}
		rows = append(rows, row)
	}
	return Object{"kind": "Table", "apiVersion": "meta.k8s.io/v1", "metadata": listMeta, "columnDefinitions": columns, "rows": rows}
}

func list(path string, objects []Object, query url.Values, accept string) (int, []byte) {
	kept := []Object{}
	for _, object := range objects {
		if key, value, ok := strings.Cut(query.Get("labelSelector"), "="); ok {
			labels, _ := object["metadata"].(map[string]any)["labels"].(map[string]any)
			if labels[key] != value {
				continue
			}
		}
		if name, ok := strings.CutPrefix(query.Get("fieldSelector"), "metadata.name="); ok && meta(object, "name") != name {
			continue
		}
		kept = append(kept, object)
	}
	if token := query.Get("continue"); token != "" {
		after, err := base64.StdEncoding.DecodeString(token)
		if err != nil {
			return status(400, "continue key is not valid")
		}
		kept = slices.DeleteFunc(kept, func(object Object) bool { return meta(object, "name") <= string(after) })
	}
	listMeta := Object{"resourceVersion": "77"}
	if limit, _ := strconv.Atoi(query.Get("limit")); limit > 0 && len(kept) > limit {
		listMeta["remainingItemCount"] = len(kept) - limit
		kept = kept[:limit]
		listMeta["continue"] = base64.StdEncoding.EncodeToString([]byte(meta(kept[limit-1], "name")))
	}
	switch {
	case strings.Contains(accept, "as=Table"):
		return answer(table(kept, query, listMeta))
	case strings.Contains(accept, "as=PartialObjectMetadataList"):
		partial := []Object{}
		for _, object := range kept {
			partial = append(partial, onlyMetadata(object))
		}
		return answer(Object{"kind": "PartialObjectMetadataList", "apiVersion": "meta.k8s.io/v1", "metadata": listMeta, "items": partial})
	}
	return answer(Object{"kind": "List", "apiVersion": "v1", "metadata": listMeta, "items": kept})
}

// Owner names a controller owner for Make.
func Owner(object Object) Object {
	return Object{"apiVersion": object["apiVersion"], "kind": object["kind"], "name": meta(object, "name"),
		"uid": meta(object, "uid"), "controller": true}
}

// Make is an object in the namespace "data", with a uid of its own.
func Make(apiVersion, kind, name string, owner Object) Object {
	metadata := map[string]any{"name": name, "namespace": "data", "uid": "uid-" + strings.ToLower(kind) + "-" + name,
		"creationTimestamp": "2026-01-02T03:04:05Z"}
	if owner != nil {
		metadata["ownerReferences"] = []any{Owner(owner)}
	}
	return Object{"apiVersion": apiVersion, "kind": kind, "metadata": metadata}
}

// Release marks an object as made by a Helm release in "data".
func Release(object Object, release string) Object {
	object["metadata"].(map[string]any)["annotations"] = map[string]any{
		"meta.helm.sh/release-name": release, "meta.helm.sh/release-namespace": "data",
		"note": "ANNOTATION-VALUE",
	}
	return object
}

// Secret words a test looks for in every answer. None may ever arrive.
var Hidden = []string{"ENV-VALUE", "COMMAND-TEXT", "ARG-TEXT", "PROBE-HEADER", "ANNOTATION-VALUE", "STATE-MESSAGE", "EVENT-MESSAGE",
	"remainingItemCount", "BRAND-NEW-FIELD", "Brand New Column"}

// PodSpec is a pod's spec with one of everything that must not be shown.
func PodSpec() Object {
	container := func(name string) Object {
		return Object{"name": name, "image": "registry.example/" + name + ":1", "command": []any{"COMMAND-TEXT"},
			"args": []any{"ARG-TEXT"}, "env": []any{Object{"name": "PASSWORD", "value": "ENV-VALUE"}},
			"livenessProbe": Object{"httpGet": Object{"httpHeaders": []any{Object{"name": "X", "value": "PROBE-HEADER"}}}},
			"brandNewField": "BRAND-NEW-FIELD", "image2": Object{"x": "BRAND-NEW-FIELD"}}
	}
	return Object{"nodeName": "node-1", "containers": []any{container("app")}, "initContainers": []any{container("setup")}}
}

// Pod is a running, ready pod.
func Pod(name string, owner Object) Object {
	pod := Make("v1", "Pod", name, owner)
	pod["spec"] = PodSpec()
	pod["status"] = Object{"phase": "Running", "podIP": "10.0.0.9", "message": "STATE-MESSAGE",
		"conditions": []any{Object{"type": "Ready", "status": "True", "message": "STATE-MESSAGE"}},
		"containerStatuses": []any{Object{"name": "app", "ready": true, "restartCount": 2,
			"state":     Object{"running": Object{"startedAt": "2026-01-02T03:04:05Z"}},
			"lastState": Object{"terminated": Object{"reason": "Error", "exitCode": 1, "message": "STATE-MESSAGE"}}}},
		"initContainerStatuses": []any{Object{"name": "setup", "ready": true, "restartCount": 0,
			"state": Object{"terminated": Object{"reason": "Completed", "exitCode": 0}}}},
	}
	return pod
}

// Workload is a Deployment, StatefulSet and so on, of one replica.
func Workload(apiVersion, kind, name string, owner Object) Object {
	object := Make(apiVersion, kind, name, owner)
	object["spec"] = Object{"replicas": 1, "selector": Object{"matchLabels": Object{"app": name}}, "template": Object{"spec": PodSpec()}}
	object["status"] = Object{"readyReplicas": 1, "replicas": 1}
	return object
}

// ShopAndPay is the namespace the tests are about: two releases, "shop" and
// "pay", sharing "data". Each has a Deployment with a ReplicaSet and one pod,
// and shop has a Kafka whose pod is made by an operator. "pay-fake" wears shop's
// label, "pay-liar" claims shop's ReplicaSet with a false uid, and "pay-loose"
// has no owner.
func ShopAndPay() *Cluster {
	c := New()
	for _, release := range []string{"pay", "shop"} {
		deployment := Release(Workload("apps/v1", "Deployment", release+"-web", nil), release)
		set := Workload("apps/v1", "ReplicaSet", release+"-web-1", deployment)
		pod := Pod(release+"-web-1-a", set)
		pod["metadata"].(map[string]any)["labels"] = map[string]any{"app": release}
		service := Release(Make("v1", "Service", release+"-web", nil), release)
		service["spec"] = Object{"type": "ClusterIP", "clusterIP": "10.1.0.1"}
		event := Make("v1", "Event", release+"-web-1-a.1", nil)
		event["involvedObject"] = Owner(pod)
		event["involvedObject"].(Object)["namespace"] = "data"
		event["reason"], event["message"] = "Failed", "Error: exec: EVENT-MESSAGE: not found"
		secret := Make("v1", "Secret", "sh.helm.release.v1."+release+".v1", nil)
		secret["metadata"].(map[string]any)["labels"] = map[string]any{"owner": "helm", "name": release}
		secret["data"] = Object{"release": "RELEASE-CONTENT"}
		c.Add(deployment, set, pod, service, event, secret)
	}
	kafka := Release(Make("kafka.strimzi.io/v1", "Kafka", "shop-bus", nil), "shop")
	podSet := Make("core.strimzi.io/v1", "StrimziPodSet", "shop-bus-kafka", kafka)
	c.Add(kafka, podSet, Pod("shop-bus-kafka-0", podSet))

	fake := Pod("pay-fake", nil)
	fake["metadata"].(map[string]any)["ownerReferences"] = []any{
		Owner(Make("apps/v1", "ReplicaSet", "pay-web-1", nil))}
	liar := Pod("pay-liar", Make("apps/v1", "ReplicaSet", "shop-web-1", nil))
	liar["metadata"].(map[string]any)["ownerReferences"].([]any)[0].(Object)["uid"] = "a-false-uid"
	loose := Pod("pay-loose", nil)
	for _, pod := range []Object{fake, liar, loose} {
		pod["metadata"].(map[string]any)["labels"] = map[string]any{"app": "shop", "app.kubernetes.io/instance": "shop"}
	}
	c.Add(fake, liar, loose)
	return c
}
