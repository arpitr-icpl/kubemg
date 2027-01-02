// Package helmdrift says where a live object differs from what a Helm release
// recorded for it, and what the next upgrade does about each difference.
//
// It is arithmetic over two documents and holds no connection, no identity and
// no store, so every rule in it is pinned by a test rather than by a cluster.
//
// The question is narrower than "are these two objects equal", and the
// narrowing is what makes the answer usable. A live object always carries
// fields the chart never mentioned: defaults the API server filled in, an
// allocated clusterIP, a revision annotation. So:
//
//   - a field the chart declares is compared, and is changed or missing;
//   - a field the chart does not declare is extra only when there is a reason
//     to think somebody added it: a tool people edit with wrote it, or it is an
//     entry in a free-form map or a keyed list (a label, an env variable, a
//     container), which the API server does not fill in by default;
//   - a difference with a known harmless cause is still returned, marked with
//     that cause, and is not counted.
//
// Where the evidence runs out the comparison reports the difference. A false
// report costs a look; a missed one is a value the next upgrade overwrites
// without anybody having been told.
package helmdrift

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	kjson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/client-go/kubernetes/scheme"
)

// What happened to one field.
const (
	Changed = "changed"
	Missing = "missing"
	Extra   = "extra"
)

// What the next upgrade with the same chart and values does to one field.
const (
	// Overwrites puts the chart's value over the live one.
	Overwrites = "overwrites"
	// Restores puts back a field or an object that is gone.
	Restores = "restores"
	// Leaves does not touch the field: the chart never declared it.
	Leaves = "leaves"
	// Removes drops an addition, because the chart replaces the whole list it
	// was made in.
	Removes = "removes"
	// Conflicts stops a `helm upgrade` that uses server-side apply, because
	// another tool owns the field.
	Conflicts = "conflicts"
	// Refused is a field the API server does not let change, so the upgrade
	// that tries fails.
	Refused = "refused"
	// Depends is a custom resource: an upgrade from KubeMG puts the chart's
	// value back; the helm command line does so only when the chart's own value
	// has changed, because Helm compares two manifests there and not the live
	// object.
	Depends = "depends"
)

// maxFields bounds one object's differences. Past it the result says so.
const maxFields = 200

// Options is what the comparison has to know about the release.
type Options struct {
	// Current is whether the compared revision is the newest one. When a later
	// run failed part way, what Helm itself wrote is no evidence of anything.
	Current bool
	// Written is when Helm finished writing the compared revision, by the API
	// server's clock. Zero when it is not known.
	Written time.Time
	// Gateway is whether KubeMG wrote the release. Only then can a write KubeMG
	// made be the release's own.
	Gateway bool
	// ServerSide is whether the release was installed with server-side apply.
	ServerSide bool
}

// Field is one difference.
type Field struct {
	Path   string `json:"path"`
	Change string `json:"change"`
	// Declared and Live are the two values, in short. Empty on the side that
	// has none, and on both when Hidden.
	Declared string `json:"declared,omitempty"`
	Live     string `json:"live,omitempty"`
	// Hidden says the values are withheld: they may hold a credential.
	Hidden bool `json:"hidden,omitempty"`
	// By is the tool the API server recorded as the field's last writer. It
	// names a program, never a person.
	By string     `json:"by,omitempty"`
	At *time.Time `json:"at,omitempty"`
	// Upgrade is what the next upgrade does to this field.
	Upgrade string `json:"upgrade"`
	// Expected is why this difference is not drift. Empty when it is.
	Expected string `json:"expected,omitempty"`
}

// Result is one object's comparison.
type Result struct {
	Fields []Field
	// Truncated means there were more than maxFields differences.
	Truncated bool
}

// Compare reports where live differs from declared. Both are JSON objects; an
// error means the comparison could not be made, which a caller must report as
// unknown and never as no difference.
func Compare(declared, live []byte, opts Options) (Result, error) {
	want, err := decode(declared)
	if err != nil {
		return Result{}, fmt.Errorf("the recorded object could not be read")
	}
	have, err := decode(live)
	if err != nil {
		return Result{}, fmt.Errorf("the live object could not be read")
	}
	gvk := gvkOf(want)
	if gvk.Kind == "" || gvk != gvkOf(have) {
		return Result{}, fmt.Errorf("the cluster answered with a different kind of object")
	}

	c := &comparison{opts: opts, gvk: gvk}
	c.metadata, _ = have["metadata"].(map[string]any)
	c.immutable, _ = have["immutable"].(bool)
	c.aggregated = have["aggregationRule"] != nil
	var managers cursor
	managers, c.managers = readManagers(c.metadata)
	c.untouched = c.specUntouched()

	if object, err := scheme.Scheme.New(gvk); err == nil {
		c.typed = reflect.TypeOf(object).Elem()
		if gvk.Group == "" && gvk.Kind == "Secret" {
			// Helm applies stringData, which no other tool owns.
			c.plain, _ = want["stringData"].(map[string]any)
			want = foldStringData(want)
		}
		want = canonical(want, c.typed, true)
		have = canonical(have, c.typed, false)
	}

	for _, key := range unionKeys(want, have) {
		switch key {
		case "apiVersion", "kind", "status":
			continue
		case "metadata":
			c.compareMetadata(want, have, managers.field("metadata"))
			continue
		}
		c.entry(path{{key: key}}, want, have, key, fieldOf(c.typed, key), managers.field(key), false)
	}
	return Result{Fields: c.fields, Truncated: c.truncated}, nil
}

// ExpectedAbsence says why an object that is not in the cluster is not drift,
// or "" when it is.
func ExpectedAbsence(declared []byte) string {
	object, err := decode(declared)
	if err != nil {
		return ""
	}
	if gvk := gvkOf(object); gvk.Group != "batch" || gvk.Kind != "Job" {
		return ""
	}
	spec, _ := object["spec"].(map[string]any)
	if spec["ttlSecondsAfterFinished"] == nil {
		return ""
	}
	return "This Job is set to be deleted after it finishes."
}

type comparison struct {
	opts  Options
	gvk   schema.GroupVersionKind
	typed reflect.Type // nil for a kind client-go does not know

	metadata   map[string]any
	managers   []*manager
	immutable  bool
	aggregated bool
	// plain is a Secret's stringData as the chart declares it.
	plain map[string]any
	// untouched is whether the object's spec is provably as Helm created it.
	untouched bool

	fields    []Field
	truncated bool
}

// compareMetadata compares the two maps a chart sets there. Everything else in
// metadata is the API server's or a controller's.
func (c *comparison) compareMetadata(want, have map[string]any, owners cursor) {
	wantMeta, _ := want["metadata"].(map[string]any)
	haveMeta, _ := have["metadata"].(map[string]any)
	for _, key := range []string{"annotations", "labels"} {
		c.entry(path{{key: "metadata"}, {key: key}}, wantMeta, haveMeta, key,
			field{typ: stringMap}, owners.field(key), false)
	}
}

var stringMap = reflect.TypeOf(map[string]string{})

// entry compares one key two maps may both carry.
func (c *comparison) entry(at path, want, have map[string]any, key string, f field, owners cursor, atomic bool) {
	declared, isDeclared := want[key]
	live, isLive := have[key]
	if empty, ok := declared.(unstored); ok {
		c.emptied(at, empty, live, f, owners, atomic)
		return
	}
	switch {
	case !isDeclared || declared == nil:
		// A null in a manifest declares nothing: it is a value left unset.
		if isLive {
			c.extras(at, live, f, owners, atomic)
		}
	case !isLive || live == nil:
		if !isEmpty(declared) {
			c.report(at, Missing, declared, nil, owners, atomic)
		}
	default:
		c.value(at, declared, live, f, owners, atomic)
	}
}

// emptied compares a field the chart sets to nothing, in so many words. The
// cluster may have put its default there, so a value in its place is a
// difference only when another tool is recorded for it. An upgrade does empty it
// again, except for the entries of a keyed list.
func (c *comparison) emptied(at path, declared unstored, live any, f field, owners cursor, atomic bool) {
	if isZero(live) {
		return
	}
	owner := owners.last()
	_, isList := declared.value.([]any)
	if owner == nil || isHelm(owner.name) || c.writer(owner) == byHelm || (isList && f.mergeKey != "") {
		c.extras(at, live, f, owners, atomic)
		return
	}
	c.report(at, Changed, declared.value, live, owners, atomic)
}

// value compares two values that are both there.
func (c *comparison) value(at path, declared, live any, f field, owners cursor, atomic bool) {
	switch want := declared.(type) {
	case map[string]any:
		if have, ok := live.(map[string]any); ok {
			freeForm := f.typ != nil && deref(f.typ).Kind() == reflect.Map
			for _, key := range unionKeys(want, have) {
				if want[key] == nil && freeForm && !isEmpty(have[key]) {
					c.addition(at.child(key), have[key], owners.field(key), atomic)
					continue
				}
				c.entry(at.child(key), want, have, key, fieldOf(f.typ, key), owners.field(key), atomic)
			}
			return
		}
	case []any:
		if have, ok := live.([]any); ok {
			c.list(at, want, have, f, owners, atomic)
			return
		}
	}
	if sameScalar(declared, live) || (at.holdsQuantity() && sameQuantity(declared, live)) {
		return
	}
	c.report(at, Changed, declared, live, owners, atomic)
}

func (c *comparison) list(at path, want, have []any, f field, owners cursor, atomic bool) {
	element := field{typ: elementOf(f.typ)}
	if f.mergeKey != "" {
		if pairs, added, ok := pairByKey(want, have, f.mergeKey); ok {
			c.keyed(at, pairs, added, f.mergeKey, element, owners, atomic)
			return
		}
	}

	// Replaced whole by an upgrade, so anything added inside it is lost.
	if len(want) != len(have) {
		c.report(at, Changed, want, have, owners, true)
		return
	}
	before, wasTruncated := len(c.fields), c.truncated
	for i := range want {
		c.value(at.element(fmt.Sprint(i)), want[i], have[i], element, owners.element(have[i], i), true)
	}
	if len(c.fields) > before && c.sameInAnotherOrder(at, want, have, element, owners) {
		c.fields, c.truncated = c.fields[:before], wasTruncated
		c.add(at, Field{
			Change: Changed, Upgrade: c.effect(at, Changed, nil, true),
			Expected: "The same entries are there in another order.",
		}, want, have, owners.last())
	}
}

// pair is one list entry as the chart declares it and as the cluster holds it.
type pair struct {
	key        string
	want, have map[string]any // have is nil when the entry is gone
}

func (c *comparison) keyed(at path, pairs []pair, added []map[string]any, mergeKey string,
	element field, owners cursor, atomic bool,
) {
	for _, p := range pairs {
		here := at.element(p.key)
		if p.have == nil {
			c.report(here, Missing, p.want, nil, nil, atomic)
			continue
		}
		c.value(here, p.want, p.have, element, owners.element(p.have, -1), atomic)
	}
	for _, entry := range added {
		c.addition(at.element(fmt.Sprint(entry[mergeKey])), entry, owners.element(entry, -1), atomic)
	}
}

// pairByKey matches two lists the way a strategic merge does. A key can repeat
// (port 53 over TCP and over UDP), so among equals the entry that agrees with
// the most declared fields is taken. ok is false when an entry has no key, and
// the lists are then compared by position.
func pairByKey(want, have []any, key string) (pairs []pair, added []map[string]any, ok bool) {
	free := make([]map[string]any, 0, len(have))
	for _, item := range have {
		entry, isMap := item.(map[string]any)
		if !isMap || entry[key] == nil {
			return nil, nil, false
		}
		free = append(free, entry)
	}
	for _, item := range want {
		entry, isMap := item.(map[string]any)
		if !isMap || entry[key] == nil {
			return nil, nil, false
		}
		best, score := -1, -1
		for i, candidate := range free {
			if candidate == nil || !sameScalar(entry[key], candidate[key]) {
				continue
			}
			agree := 0
			for name, value := range entry {
				if reflect.DeepEqual(value, candidate[name]) {
					agree++
				}
			}
			if agree > score {
				best, score = i, agree
			}
		}
		p := pair{key: fmt.Sprint(entry[key]), want: entry}
		if best >= 0 {
			p.have, free[best] = free[best], nil
		}
		pairs = append(pairs, p)
	}
	for _, entry := range free {
		if entry != nil {
			added = append(added, entry)
		}
	}
	return pairs, added, true
}

// sameInAnotherOrder reports whether every declared entry has a live entry of
// its own that it does not differ from. An autoscaler's metrics come back from
// the cluster reordered. A list of plain values keeps its order as part of its
// meaning, so it never qualifies.
func (c *comparison) sameInAnotherOrder(at path, want, have []any, element field, owners cursor) bool {
	if len(want) > 50 {
		return false
	}
	used := make([]bool, len(have))
	for _, item := range want {
		if _, isMap := item.(map[string]any); !isMap {
			return false
		}
		found := false
		for i := range have {
			if used[i] {
				continue
			}
			// With the owners, so that something added to an entry still shows.
			trial := &comparison{opts: c.opts, gvk: c.gvk}
			trial.value(at.element(fmt.Sprint(i)), item, have[i], element, owners.element(have[i], i), true)
			if len(trial.fields) == 0 {
				used[i], found = true, true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

/* ------------------------------------------------------------ additions --- */

// extras walks something the chart does not declare, looking for what somebody
// added rather than what the API server filled in.
func (c *comparison) extras(at path, live any, f field, owners cursor, atomic bool) {
	if isEmpty(live) {
		return
	}
	switch value := live.(type) {
	case map[string]any:
		if f.typ != nil && deref(f.typ).Kind() == reflect.Map {
			for _, key := range sortedKeys(value) {
				c.addition(at.child(key), value[key], owners.field(key), atomic)
			}
			return
		}
		for _, key := range sortedKeys(value) {
			c.extras(at.child(key), value[key], fieldOf(f.typ, key), owners.field(key), atomic)
		}
		return
	case []any:
		if f.mergeKey != "" && !atomic {
			for i, item := range value {
				entry, ok := item.(map[string]any)
				if !ok || entry[f.mergeKey] == nil {
					continue
				}
				c.addition(at.element(fmt.Sprint(entry[f.mergeKey])), entry, owners.element(entry, i), atomic)
			}
			return
		}
	}

	// A single field nobody declared. It is the API server's default unless a
	// tool people edit with wrote it - and inside a list that is owned whole,
	// that tool owns the defaults of every entry too.
	owner := owners.last()
	if owner == nil || (atomic && (isListDefault(at, live) || isHelm(owner.name))) {
		return
	}
	switch c.writer(owner) {
	case byPerson:
		c.report(at, Extra, nil, live, owners, atomic)
	case byOther:
		if atomic {
			c.report(at, Extra, nil, live, owners, atomic)
		}
	}
}

// addition is an undeclared entry in a free-form map or a keyed list. Nothing
// fills those in by default, so each was added by something.
func (c *comparison) addition(at path, live any, owners cursor, atomic bool) {
	if c.ownBookkeeping(at, live) {
		return
	}
	owner := owners.last()
	expected := ""
	switch {
	case atomic:
	case at.last().key == "kubectl.kubernetes.io/restartedAt":
		expected = "A rollout restart leaves this mark."
	case owner == nil && len(c.managers) > 0:
		// The API server signs what a tool sends, and not what admission adds.
		expected = "No tool is recorded for it, so an admission webhook or the API server added it."
	case owner == nil:
	case c.writer(owner) == byHelm:
		expected = "It was added as Helm wrote the object, by an admission webhook or the API server."
	case c.writer(owner) == byOther:
		expected = "It was added by " + owner.name + ", not by a tool people edit with."
	}
	c.add(at, Field{Change: Extra, Upgrade: c.effect(at, Extra, owner, atomic), Expected: expected}, nil, live, owner)
}

// bookkeepingPrefixes are keys controllers and the API server maintain on
// objects as a matter of course. They say nothing about drift.
var bookkeepingPrefixes = []string{
	"meta.helm.sh/",
	"deployment.kubernetes.io/",
	"deprecated.daemonset.template.generation",
	"batch.kubernetes.io/",
	"autoscaling.alpha.kubernetes.io/",
	"pv.kubernetes.io/",
	"volume.kubernetes.io/",
	"volume.beta.kubernetes.io/",
	"kubernetes.io/metadata.name",
	"rbac.authorization.kubernetes.io/autoupdate",
	"kubectl.kubernetes.io/last-applied-configuration",
}

func (c *comparison) ownBookkeeping(at path, live any) bool {
	key := at.last().key
	if key == "app.kubernetes.io/managed-by" {
		return live == "Helm"
	}
	if c.gvk.Group == "batch" && (key == "controller-uid" || key == "job-name") {
		return true
	}
	// The token controller lists a ServiceAccount's tokens on it.
	if c.gvk.Kind == "ServiceAccount" && at[0].key == "secrets" {
		return true
	}
	for _, prefix := range bookkeepingPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// isListDefault knows the few defaults the API server writes into the entries
// of a list that is owned whole. Ownership cannot tell them from an edit.
func isListDefault(at path, live any) bool {
	switch at.last().key {
	case "protocol":
		return live == "TCP"
	case "apiGroup":
		return live == "rbac.authorization.k8s.io"
	case "scope":
		return live == "*"
	case "expirationSeconds":
		return sameScalar(live, int64(3600))
	}
	// A claim template is stored as a whole claim.
	if at.last().key == "apiVersion" || at.last().key == "kind" || at.last().key == "volumeMode" || at.last().key == "phase" {
		return len(at) > 1 && at[1].key == "volumeClaimTemplates"
	}
	return false
}

/* ------------------------------------------------------------- reporting --- */

func (c *comparison) report(at path, change string, declared, live any, owners cursor, atomic bool) {
	owner := owners.last()
	c.add(at, Field{
		Change:   change,
		Upgrade:  c.effect(at, change, owner, atomic),
		Expected: c.expected(at, change, owner),
	}, declared, live, owner)
}

func (c *comparison) add(at path, f Field, declared, live any, owner *manager) {
	if len(c.fields) >= maxFields {
		c.truncated = true
		return
	}
	f.Path = at.String()
	if owner != nil {
		f.By = owner.name
		if !owner.time.IsZero() {
			when := owner.time
			f.At = &when
		}
	}
	if c.hides(at, declared) || c.hides(at, live) {
		f.Hidden = true
	} else {
		f.Declared, f.Live = brief(declared), brief(live)
	}
	c.fields = append(c.fields, f)
}

// expected names the harmless cause of a declared field's difference.
func (c *comparison) expected(at path, change string, owner *manager) string {
	if change == Extra {
		return ""
	}
	if at.last().key == "caBundle" {
		return "A certificate controller fills this in."
	}
	if c.aggregated && at[0].key == "rules" {
		return "The cluster fills this role's rules in from other roles."
	}
	if change == Changed && len(at) == 2 && at[0].key == "spec" && at[1].key == "replicas" &&
		owner != nil && owner.subresource == "scale" && c.writer(owner) == byOther {
		if c.opts.ServerSide {
			return "An autoscaler sets this."
		}
		return "An autoscaler sets this. An upgrade resets it until the autoscaler changes it again."
	}
	if change == Changed && owner != nil && c.writer(owner) == byHelm {
		return "Helm wrote the object and the cluster stored this value: an admission webhook or the API server changed it."
	}
	if at[0].key == "spec" && c.untouched {
		return "The object has not been edited since Helm created it: an admission webhook or the API server changed this."
	}
	return ""
}

// specUntouched reports whether the spec is provably as Helm created it. The
// API server counts every spec change in metadata.generation, so 1 means there
// was none - provided that Helm is who created this object, and not somebody
// who deleted it and made another by hand.
func (c *comparison) specUntouched() bool {
	generation, _ := c.metadata["generation"].(int64)
	if generation != 1 || len(c.managers) == 0 {
		return false
	}
	byHelmAtAll := false
	for _, m := range c.managers {
		switch c.writer(m) {
		case byHelm:
			byHelmAtAll = true
		case byPerson:
			return false
		}
	}
	return byHelmAtAll
}

func (c *comparison) effect(at path, change string, owner *manager, atomic bool) string {
	custom := c.typed == nil && c.gvk.GroupVersion().String() != "apiextensions.k8s.io/v1"
	// Helm never conflicts with itself, and a list owned as one value conflicts
	// over anything inside it.
	contested := c.opts.ServerSide && owner != nil && !isHelm(owner.name) && c.plain[at.last().key] == nil
	if change == Extra {
		switch {
		case !atomic:
			return Leaves
		case contested:
			return Conflicts
		case custom && !c.opts.ServerSide:
			return Depends
		}
		return Removes
	}
	switch {
	case c.cannotChange(at):
		return Refused
	case contested && change == Changed:
		return Conflicts
	case custom && !c.opts.ServerSide:
		return Depends
	case change == Missing:
		return Restores
	}
	return Overwrites
}

// mutableStatefulSet is what the API server lets change in a StatefulSet's
// spec; everything else in it is fixed at creation.
var mutableStatefulSet = map[string]bool{
	"replicas": true, "ordinals": true, "template": true, "updateStrategy": true, "minReadySeconds": true,
	"revisionHistoryLimit": true, "persistentVolumeClaimRetentionPolicy": true,
}

// cannotChange knows the fields the API server refuses to change, where a
// difference means the next upgrade fails rather than wins.
func (c *comparison) cannotChange(at path) bool {
	second := ""
	if len(at) > 1 {
		second = at[1].key
	}
	inSpec := at[0].key == "spec"
	switch c.gvk.Kind {
	case "Deployment", "DaemonSet", "ReplicaSet":
		return c.gvk.Group == "apps" && inSpec && second == "selector"
	case "StatefulSet":
		return c.gvk.Group == "apps" && inSpec && !mutableStatefulSet[second]
	case "Job":
		return c.gvk.Group == "batch" && inSpec && (second == "selector" || second == "template")
	case "PersistentVolumeClaim":
		// A claim can grow and never shrink, and growing is how one drifts.
		return c.gvk.Group == "" && inSpec && second != "volumeAttributesClassName"
	case "RoleBinding", "ClusterRoleBinding":
		return at[0].key == "roleRef"
	case "Service":
		return c.gvk.Group == "" && inSpec && (second == "clusterIP" || second == "clusterIPs")
	case "StorageClass":
		return at[0].key == "provisioner" || at[0].key == "parameters" ||
			at[0].key == "reclaimPolicy" || at[0].key == "volumeBindingMode"
	case "Secret", "ConfigMap":
		if c.gvk.Group != "" {
			return false
		}
		return at[0].key == "type" ||
			(c.immutable && (at[0].key == "data" || at[0].key == "binaryData" || at[0].key == "immutable"))
	}
	return false
}

/* -------------------------------------------------------------- documents --- */

func decode(document []byte) (map[string]any, error) {
	var object map[string]any
	// The cluster's own decoder: case sensitive, and a whole number stays one.
	if err := kjson.Unmarshal(document, &object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, fmt.Errorf("not an object")
	}
	return object, nil
}

func gvkOf(object map[string]any) schema.GroupVersionKind {
	apiVersion, _ := object["apiVersion"].(string)
	kind, _ := object["kind"].(string)
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return schema.GroupVersionKind{}
	}
	return gv.WithKind(kind)
}

// foldStringData does what the API server does with a Secret's write-only
// stringData, which is never there to be read back.
func foldStringData(secret map[string]any) map[string]any {
	plain, ok := secret["stringData"].(map[string]any)
	if !ok {
		return secret
	}
	data := map[string]any{}
	if existing, ok := secret["data"].(map[string]any); ok {
		for key, value := range existing {
			data[key] = value
		}
	}
	for key, value := range plain {
		if text, ok := value.(string); ok {
			encoded, _ := json.Marshal([]byte(text))
			data[key] = strings.Trim(string(encoded), `"`)
		}
	}
	out := map[string]any{}
	for key, value := range secret {
		if key != "stringData" {
			out[key] = value
		}
	}
	out["data"] = data
	return out
}

func unionKeys(a, b map[string]any) []string {
	out := sortedKeys(a)
	for key := range b {
		if _, both := a[key]; !both {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}
