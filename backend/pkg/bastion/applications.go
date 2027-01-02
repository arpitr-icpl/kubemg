package bastion

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kubemg/kubemg/backend/pkg/auth"
	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/kubeparams"
	"github.com/kubemg/kubemg/backend/pkg/secretbox"
)

/*
 * Calls let through by access to an application.
 *
 * Somebody with only that has no grant on the cluster, so everything here is
 * refused until it is recognised: a short list of kinds, read with GET, in a
 * namespace their application is in, of objects their application owns. The
 * cluster's answer is never passed on. It is read, filtered by owner, and a new
 * one is built from the fields appshape.go names.
 *
 * kubectl and the console's own pages end up in the same functions, so there is
 * one decision about who owns what.
 */

const (
	// applicationRecheck is how often a followed log is asked about again. The
	// promise is thirty seconds.
	applicationRecheck = 10 * time.Second
	// discoveryTTL is how long an operator's kind keeps the address it was
	// found at. The uid is checked on every read, so a stale one refuses.
	discoveryTTL = 5 * time.Minute
)

// ApplicationStore is where application access is read. A clusterID of 0 is
// every cluster. Only live access is returned.
type ApplicationStore interface {
	ApplicationGrants(ctx context.Context, userID, clusterID uint) ([]db.ApplicationGrant, error)
}

// UsableApplicationGrants is what somebody can use now. A machine account has
// none whatever its groups hold: nobody is there to see that it was shown less
// than it asked for.
func UsableApplicationGrants(
	ctx context.Context, store ApplicationStore, user *db.User, clusterID uint,
) ([]db.ApplicationGrant, error) {
	if store == nil || user.ID == 0 || !user.IsActive || user.IsMachine() {
		return nil, nil
	}
	return store.ApplicationGrants(ctx, user.ID, clusterID)
}

// newPageBox seals continue tokens under a key of their own, derived from the
// one given.
func newPageBox(key []byte) *secretbox.Box {
	if len(key) == 0 {
		key = make([]byte, secretbox.KeySize)
		_, _ = rand.Read(key)
	}
	sum := sha256.Sum256(append([]byte("kubemg application list page\x00"), key...))
	box, err := secretbox.New(sum[:])
	if err != nil {
		// The key is always the right length.
		panic(err)
	}
	return box
}

func asCallError(err error) *CallError {
	if err == nil {
		return nil
	}
	var callErr *CallError
	if errors.As(err, &callErr) {
		return callErr
	}
	return &CallError{Status: http.StatusBadGateway, Message: err.Error()}
}

func refusal(message string) *CallError {
	return &CallError{Status: http.StatusForbidden, Message: message}
}

// appCall is one call made under application access, in one namespace.
type appCall struct {
	p         *Proxy
	user      *db.User
	cluster   *db.Cluster
	namespace string
	// grants are the caller's on applications that have something here.
	grants []db.ApplicationGrant
	walk   *ownerWalk
}

func (p *Proxy) newAppCall(user *db.User, cluster *db.Cluster, namespace string,
	grants []db.ApplicationGrant,
) *appCall {
	here := []db.ApplicationGrant{}
	for _, grant := range grants {
		if grant.ClusterID == cluster.ID && slices.Contains(grant.Namespaces(), namespace) {
			here = append(here, grant)
		}
	}
	return &appCall{p: p, user: user, cluster: cluster, namespace: namespace, grants: here,
		walk: p.newOwnerWalk(cluster, namespace)}
}

// clusterGrant is who the cluster is told is calling: the person, reading, with
// no team behind them. What the cluster's own rules hide from kubemg:view stays
// hidden whatever is decided here.
func (a *appCall) clusterGrant() db.UserClusterAccess {
	return db.UserClusterAccess{UserID: a.user.ID, ClusterID: a.cluster.ID,
		K8sRole: db.K8sRoleView, Namespaces: a.namespace}
}

func (a *appCall) canView() bool {
	return slices.ContainsFunc(a.grants, func(grant db.ApplicationGrant) bool {
		return grant.Level == db.ApplicationLevelViewer
	})
}

// name puts the applications a call was decided by on its record.
func nameApplications(event *Event, grants ...db.ApplicationGrant) {
	names, levels := []string{}, []string{}
	for _, grant := range grants {
		names, levels = append(names, grant.Name), append(levels, grant.Level)
	}
	event.Application, event.ApplicationLevel = strings.Join(names, ","), strings.Join(levels, ",")
}

// fetch makes one call to the cluster as the person. It does not record it: a
// request is one row in the trail, however many pages it took.
func (a *appCall) fetch(ctx context.Context, path, accept string) (*Response, *CallError) {
	if err := a.p.limiter.Wait(ctx, a.user.ID, a.user.Username, a.cluster.ID, a.cluster.Name); err != nil {
		return nil, throttledCallError(err)
	}
	tunnel, ok := a.p.registry.Get(a.cluster.ID)
	if !ok {
		return nil, &CallError{Status: http.StatusServiceUnavailable, Message: ErrNoTunnel.Error()}
	}
	resp, err := tunnel.Do(ctx, &Request{Method: http.MethodGet, Path: path, Header: a.header(accept)})
	if err != nil {
		return nil, a.tunnelRefusal(err)
	}
	if resp.Error != "" {
		return nil, a.agentRefusal(resp.Error)
	}
	if err := decodeBody(resp, maxDecodedBody); err != nil {
		if errors.Is(err, errDecodedTooLarge) {
			return nil, &CallError{Status: http.StatusBadGateway, Message: errDecodedTooLarge.Error(), TooLarge: true}
		}
		a.logFailure("the answer could not be unpacked", http.StatusBadGateway, err.Error())
		return nil, &CallError{Status: http.StatusBadGateway, Message: "the cluster's answer could not be read"}
	}
	return resp, nil
}

func (a *appCall) header(accept string) map[string][]string {
	return map[string][]string{
		"Accept":            {accept},
		"Accept-Encoding":   {"gzip"},
		"Impersonate-User":  {ImpersonationUser(a.user)},
		"Impersonate-Group": ImpersonationGroups(a.clusterGrant(), a.cluster),
	}
}

/*
 * What the agent and the cluster say about a failure is never passed on. The
 * agent sends its HTTP client's error, which holds the whole address: the name of
 * whatever was being read, the cluster's own continue token, and where the API
 * server is. A Status quotes names too. So the person is told one of the
 * sentences below, in the answer and in their own record, and the words go to the
 * server's log.
 */

func (a *appCall) logFailure(what string, status int, detail string) {
	a.p.logger.Warn("application access: "+what, slog.String("username", a.user.Username),
		slog.String("cluster", a.cluster.Name), slog.String("namespace", a.namespace),
		slog.Int("status", status), slog.String("detail", detail[:min(len(detail), 1000)]))
}

// tunnelRefusal is a call that never got the cluster's answer.
func (a *appCall) tunnelRefusal(err error) *CallError {
	var remote *ErrRemoteStatus
	if errors.As(err, &remote) {
		return a.clusterRefusal(remote.Status, []byte(remote.Message))
	}
	// Past ErrRemoteStatus these are sentences of its own.
	status, message := tunnelFailure(err)
	if !errors.Is(err, context.Canceled) {
		a.logFailure("the call failed on its way to the cluster", status, err.Error())
	}
	return &CallError{Status: status, Message: message}
}

// agentRefusal is a call the agent could not make. An answer too large to carry
// is said as it is: the agent's words for that are fixed, and matched exactly.
func (a *appCall) agentRefusal(agentErr string) *CallError {
	const reason = "the in-cluster agent could not reach the API server"
	if responseTooLarge(agentErr) {
		return &CallError{Status: http.StatusBadGateway, TooLarge: true, Message: reason + ": " + kubectlRefusal(agentErr)}
	}
	a.logFailure(reason, http.StatusBadGateway, agentErr)
	return &CallError{Status: http.StatusBadGateway, Message: reason}
}

// clusterRefusal is a call the cluster answered and did not serve.
func (a *appCall) clusterRefusal(status int, body []byte) *CallError {
	a.logFailure("the cluster did not serve the call", status, string(body))
	if status < http.StatusBadRequest || status > 599 {
		status = http.StatusBadGateway
	}
	message := "the cluster answered with status " + strconv.Itoa(status)
	switch status {
	case http.StatusBadRequest:
		message = "the cluster did not accept the request; check the selector or the container name, " +
			"and for a log, that the container has started"
	case http.StatusForbidden:
		message = "the cluster does not allow this read"
	case http.StatusNotFound:
		message = "the cluster did not find what was asked for"
	case http.StatusGone:
		message = "the list is too old to go on with; start it again"
	case http.StatusTooManyRequests:
		message = "the cluster is busy; try again in a moment"
	}
	return &CallError{Status: status, Message: message, byCluster: true}
}

// streamEnd is why a followed log stopped, as it goes on the person's record.
func (a *appCall) streamEnd(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrTunnelClosed):
		return errors.New("the in-cluster agent disconnected, so the log ended")
	case errors.Is(err, ErrStreamBacklog):
		return ErrStreamBacklog
	}
	a.logFailure("a followed log was cut off", http.StatusBadGateway, err.Error())
	return errors.New("the log was cut off on the cluster's side")
}

// owned decides one object. subject is the object itself, or what an event is
// about.
func (a *appCall) owned(ctx context.Context, res appResource, raw json.RawMessage) (ownedObject, bool) {
	object := struct {
		Metadata       metav1.ObjectMeta      `json:"metadata"`
		InvolvedObject corev1.ObjectReference `json:"involvedObject"`
		Regarding      corev1.ObjectReference `json:"regarding"`
	}{}
	if json.Unmarshal(raw, &object) != nil || object.Metadata.Namespace != a.namespace {
		return ownedObject{}, false
	}
	subject := metaOf(res.kind, res.group, object.Metadata)
	if res.events {
		about := object.InvolvedObject
		if res.group != "" {
			about = object.Regarding
		}
		if about.Namespace != a.namespace {
			return ownedObject{}, false
		}
		group, version := splitAPIVersion(about.APIVersion)
		found, ok := a.walk.owner(ctx, ownerRef{Kind: about.Kind, Group: group, Version: version,
			Name: about.Name, UID: string(about.UID)}, true)
		if !ok {
			return ownedObject{}, false
		}
		subject = found
	}
	top, ok := a.walk.top(ctx, subject)
	if !ok {
		return ownedObject{}, false
	}
	usable := a.grants
	if res.logs == nil {
		usable = slices.DeleteFunc(slices.Clone(usable), func(grant db.ApplicationGrant) bool {
			return grant.Level != db.ApplicationLevelViewer
		})
	}
	grant, ok := owningGrant(usable, a.cluster.ID, a.namespace, top)
	return ownedObject{raw: raw, name: object.Metadata.Name, uid: string(object.Metadata.UID), grant: grant, top: top}, ok
}

// listOptions are the parts of a list request that are passed on. Anything else
// a client writes there is not.
type listOptions struct {
	labels, fields, version, versionMatch string
	limit                                 int
	token                                 string
	table                                 bool
	// metadata asks the cluster for nothing but the objects' metadata.
	metadata bool
	// whole asks for the object behind each row of a table, not its metadata.
	whole bool
	// name keeps only the object so named, and stops there.
	name string
}

// ownedObject is one entry of an answer that the caller may have.
type ownedObject struct {
	raw   json.RawMessage // the object; for a table, the whole row
	name  string
	uid   string
	grant db.ApplicationGrant
	top   objectMeta
}

type ownedPage struct {
	columns         []tableColumn
	objects         []ownedObject
	resourceVersion string
	next            string
}

// pageToken is where a filtered list goes on. It is sealed: the cluster's own
// token names the last object it read, whoever's that is.
type pageToken struct {
	User      uint   `json:"u"`
	Query     string `json:"q"`
	Namespace string `json:"n"`
	// Continue is the cluster's token for the page to read again, and Version
	// pins that page when it is the first. Skip is how many of the caller's own
	// objects on it were already sent.
	Continue string `json:"c,omitempty"`
	Version  string `json:"v,omitempty"`
	Skip     int    `json:"s,omitempty"`
	Size     int    `json:"z"`
}

var (
	// applicationPageSizes is how much of a namespace is read at a time. It is
	// never the caller's limit: a page of one would count the objects that are
	// not theirs, one empty page each.
	applicationPageSizes = []int{250, 50, 10, 1}
	errPageToken         = &CallError{Status: http.StatusBadRequest,
		Message: "the continue token is not one kubemg gave for this list; start the list again"}
)

const (
	// applicationPages is how many pages are read to fill a limit. An answer may
	// then be short, or empty with a token, which is not the end of the list.
	applicationPages = 8
	// allApplicationPages is the same for a caller who asked for everything.
	allApplicationPages = 80
)

const tableAccept = "application/json;as=Table;v=v1;g=meta.k8s.io"

// list reads a namespace's objects of one kind and keeps the caller's.
func (a *appCall) list(ctx context.Context, res appResource, version string, opts listOptions) (ownedPage, *CallError) {
	signature := strings.Join([]string{res.group, version, res.resource, opts.labels, opts.fields}, "\x00")
	at := pageToken{User: a.user.ID, Query: signature, Namespace: a.namespace}
	if opts.token != "" {
		plain, err := a.p.pages.Open(opts.token)
		if !secretbox.IsSealed(opts.token) || err != nil || json.Unmarshal([]byte(plain), &at) != nil ||
			at.User != a.user.ID || at.Query != signature || at.Namespace != a.namespace ||
			at.Size < 0 || at.Size >= len(applicationPageSizes) || at.Skip < 0 {
			return ownedPage{}, errPageToken
		}
	}
	seal := func(token pageToken) string {
		plain, _ := json.Marshal(token)
		sealed, _ := a.p.pages.Seal(string(plain))
		return sealed
	}

	// What a selector finds depends on objects that are not the caller's, so who
	// owns what is settled before it is used: following the owners of only what it
	// found would take longer when it found somebody else's.
	decide := func(raw json.RawMessage) (ownedObject, bool) { return a.owned(ctx, res, raw) }
	if opts.labels != "" || opts.fields != "" {
		mine, refused := a.ownedIDs(ctx, res, version)
		if refused != nil {
			return ownedPage{}, refused
		}
		decide = func(raw json.RawMessage) (ownedObject, bool) {
			found, ok := mine[uidOf(raw)]
			return found, ok
		}
	}

	out := ownedPage{}
	budget := applicationPages
	if opts.limit <= 0 {
		budget = allApplicationPages
	}
	for page := 0; page < budget; {
		answer, refused := a.page(ctx, res, version, opts, at)
		if refused != nil {
			if refused.TooLarge && at.Size+1 < len(applicationPageSizes) && at.Skip == 0 {
				at.Size++
				continue
			}
			return ownedPage{}, refused
		}
		page++
		if out.columns == nil {
			out.columns = answer.columns
		}
		out.resourceVersion = answer.version

		mine := []ownedObject{}
		for _, raw := range answer.entries {
			object := raw
			if opts.table {
				object = rowObject(raw)
			}
			if found, ok := decide(object); ok && (opts.name == "" || found.name == opts.name) {
				found.raw = raw
				mine = append(mine, found)
			}
		}
		if opts.name != "" && len(mine) > 0 {
			// It is settled for this one, whatever could not be read of others.
			out.objects = mine
			return out, nil
		}
		// Asked about before anything is sent: an owner that could not be read
		// makes a short list look like the whole one.
		if a.walk.failed != nil {
			// Why is on the reader's own record: it names what was being read.
			return ownedPage{}, &CallError{Status: http.StatusBadGateway,
				Message: "kubemg could not find out which application owns these objects; try again"}
		}
		if ctx.Err() != nil {
			status, message := tunnelFailure(ctx.Err())
			return ownedPage{}, &CallError{Status: status, Message: message}
		}

		mine = mine[min(at.Skip, len(mine)):]
		if room := opts.limit - len(out.objects); opts.limit > 0 && len(mine) > room {
			out.objects = append(out.objects, mine[:room]...)
			if at.Continue == "" {
				at.Version = answer.version
			}
			at.Skip += room
			out.next = seal(at)
			return out, nil
		}
		out.objects = append(out.objects, mine...)
		if answer.next == "" {
			return out, nil
		}
		at.Continue, at.Version, at.Skip = answer.next, "", 0
		if opts.limit > 0 && len(out.objects) == opts.limit {
			break
		}
	}
	out.next = seal(at)
	return out, nil
}

type clusterPage struct {
	columns       []tableColumn
	entries       []json.RawMessage
	version, next string
}

// page reads one page of the cluster's own list.
func (a *appCall) page(ctx context.Context, res appResource, version string, opts listOptions, at pageToken) (clusterPage, *CallError) {
	query := url.Values{"limit": {strconv.Itoa(applicationPageSizes[at.Size])}}
	set := func(name, value string) {
		if value != "" {
			query.Set(name, value)
		}
	}
	set("labelSelector", opts.labels)
	set("fieldSelector", opts.fields)
	switch {
	case at.Continue != "":
		set("continue", at.Continue)
	case at.Version != "":
		set("resourceVersion", at.Version)
		set("resourceVersionMatch", "Exact")
	default:
		set("resourceVersion", opts.version)
		set("resourceVersionMatch", opts.versionMatch)
	}
	accept := "application/json"
	if opts.metadata {
		accept = metadataListAccept
	}
	if opts.table {
		accept = tableAccept
		// An event's row has to say what it is about to be decided on.
		query.Set("includeObject", "Metadata")
		if res.events || opts.whole {
			query.Set("includeObject", "Object")
		}
	}
	resp, refused := a.fetch(ctx, namespacedPath(res.group, version, a.namespace, res.resource)+"?"+query.Encode(), accept)
	if refused != nil {
		return clusterPage{}, refused
	}
	if resp.Status != http.StatusOK {
		return clusterPage{}, a.clusterRefusal(resp.Status, resp.Body)
	}
	list := struct {
		Kind     string            `json:"kind"`
		Metadata metav1.ListMeta   `json:"metadata"`
		Items    []json.RawMessage `json:"items"`
		Columns  []tableColumn     `json:"columnDefinitions"`
		Rows     []json.RawMessage `json:"rows"`
	}{}
	if json.Unmarshal(resp.Body, &list) != nil || (list.Kind == "Table") != opts.table {
		return clusterPage{}, &CallError{Status: http.StatusBadGateway,
			Message: "the cluster's answer is not in a form kubemg can filter"}
	}
	out := clusterPage{columns: list.Columns, entries: list.Items,
		version: list.Metadata.ResourceVersion, next: list.Metadata.Continue}
	if opts.table {
		out.entries = list.Rows
	}
	return out, nil
}

// notYours is the one answer for an object of somebody else's and an object that
// does not exist. It is the same down to the last word, or it would tell them apart.
func notYours(resource, name string) *CallError {
	return refusal(resource + " \"" + name + "\" does not exist, or is not part of an application you can open")
}

// located finds one of the caller's objects by its name, without asking the
// cluster about that name. What they own in the namespace is worked out first,
// which costs the same whatever was asked for; a call made because of the name
// would take longer for somebody else's object than for one that is not there.
func (a *appCall) located(ctx context.Context, res appResource, version, name string) (ownedObject, *CallError) {
	// An event says what it is about outside its metadata.
	page, refused := a.list(ctx, res, version, listOptions{metadata: !res.events, name: name})
	if refused != nil {
		return ownedObject{}, refused
	}
	if len(page.objects) > 0 {
		return page.objects[0], nil
	}
	if page.next != "" {
		return ownedObject{}, tooManyToDecide(res)
	}
	return ownedObject{}, notYours(res.resource, name)
}

func tooManyToDecide(res appResource) *CallError {
	return &CallError{Status: http.StatusBadGateway,
		Message: "the namespace has more " + res.resource + " than kubemg reads to find out which are yours"}
}

// ownedIDs are the uids of everything of a kind the caller owns in the namespace.
func (a *appCall) ownedIDs(ctx context.Context, res appResource, version string) (map[string]ownedObject, *CallError) {
	page, refused := a.list(ctx, res, version, listOptions{metadata: !res.events})
	if refused != nil {
		return nil, refused
	}
	if page.next != "" {
		return nil, tooManyToDecide(res)
	}
	out := make(map[string]ownedObject, len(page.objects))
	for _, object := range page.objects {
		out[object.uid] = object
	}
	return out, nil
}

// named reads one object, once it is known to be the caller's.
func (a *appCall) named(ctx context.Context, res appResource, version, name string, table, whole bool) (
	ownedObject, []tableColumn, *CallError,
) {
	found, refused := a.located(ctx, res, version, name)
	if refused != nil {
		return ownedObject{}, nil, refused
	}
	path, accept := namespacedPath(res.group, version, a.namespace, res.resource)+"/"+url.PathEscape(name), "application/json"
	if table {
		path, accept = path+"?includeObject=Metadata", tableAccept
		if whole {
			path = strings.TrimSuffix(path, "Metadata") + "Object"
		}
	}
	resp, refused := a.fetch(ctx, path, accept)
	if refused != nil {
		return ownedObject{}, nil, refused
	}
	if resp.Status == http.StatusForbidden || resp.Status == http.StatusNotFound {
		return ownedObject{}, nil, notYours(res.resource, name)
	}
	if resp.Status != http.StatusOK {
		return ownedObject{}, nil, a.clusterRefusal(resp.Status, resp.Body)
	}
	entry, object, columns := json.RawMessage(resp.Body), json.RawMessage(resp.Body), []tableColumn(nil)
	if table {
		answer := struct {
			Kind    string            `json:"kind"`
			Columns []tableColumn     `json:"columnDefinitions"`
			Rows    []json.RawMessage `json:"rows"`
		}{}
		if json.Unmarshal(resp.Body, &answer) != nil || answer.Kind != "Table" || len(answer.Rows) != 1 {
			return ownedObject{}, nil, &CallError{Status: http.StatusBadGateway,
				Message: "the cluster's answer is not in a form kubemg can filter"}
		}
		entry, object, columns = answer.Rows[0], rowObject(answer.Rows[0]), answer.Columns
	}
	// The name may have gone to another object since: only the one decided about
	// is sent.
	if uidOf(object) != found.uid {
		return ownedObject{}, nil, notYours(res.resource, name)
	}
	found.raw = entry
	return found, columns, nil
}

// rowObject is the object behind a table's row, or nil.
func rowObject(raw json.RawMessage) json.RawMessage {
	row := struct {
		Object json.RawMessage `json:"object"`
	}{}
	if json.Unmarshal(raw, &row) != nil {
		return nil
	}
	return row.Object
}

func uidOf(raw json.RawMessage) string {
	object := struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
	}{}
	_ = json.Unmarshal(raw, &object)
	return object.Metadata.UID
}

// tableAnswer builds the table kubectl prints: the named columns of the owned
// rows. Behind each is what include asks for: nothing, the metadata a level is
// shown, or the object as a JSON read shows it, which is what kubectl sorts by.
func (a *appCall) tableAnswer(res appResource, page ownedPage, objectVersion, version, include string) gin.H {
	// One table has one set of columns, so where two applications here differ in
	// level it is the narrower.
	keep := res.viewerColumns
	if res.logsColumns != nil && slices.ContainsFunc(a.grants, func(grant db.ApplicationGrant) bool {
		return grant.Level != db.ApplicationLevelViewer
	}) {
		keep = res.logsColumns
	}
	columns, at := []tableColumn{}, []int{}
	for i, column := range page.columns {
		if slices.Contains(keep, column.Name) {
			columns, at = append(columns, column), append(at, i)
		}
	}
	rows := []gin.H{}
	for _, object := range page.objects {
		row := struct {
			Cells      []json.RawMessage          `json:"cells"`
			Conditions []metav1.TableRowCondition `json:"conditions"`
			Object     json.RawMessage            `json:"object"`
		}{}
		if json.Unmarshal(object.raw, &row) != nil {
			continue
		}
		cells := make([]any, len(at))
		for i, from := range at {
			if from < len(row.Cells) {
				var cell any
				if decodeNumbers(row.Cells[from], &cell) == nil {
					cells[i], _ = build(cell, nil)
				}
			}
		}
		built := gin.H{"cells": cells}
		for i := range row.Conditions {
			row.Conditions[i].Message = ""
		}
		if len(row.Conditions) > 0 {
			built["conditions"] = row.Conditions
		}
		switch include {
		case "None":
		case "Object":
			if whole, ok := res.object(row.Object, objectVersion, object.grant.Level); ok {
				built["object"] = whole
			}
		default:
			decoded := map[string]any{}
			_ = decodeNumbers(row.Object, &decoded)
			want := reducedMeta
			if object.grant.Level == db.ApplicationLevelViewer {
				want = viewerMeta
			}
			meta, _ := build(decoded["metadata"], want)
			built["object"] = gin.H{"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1", "metadata": meta}
		}
		rows = append(rows, built)
	}
	return gin.H{"kind": "Table", "apiVersion": "meta.k8s.io/" + version,
		"metadata": listMeta(page), "columnDefinitions": columns, "rows": rows}
}

func listMeta(page ownedPage) gin.H {
	meta := gin.H{"resourceVersion": page.resourceVersion}
	if page.next != "" {
		meta["continue"] = page.next
	}
	return meta
}

// logQuery is what of a log request is passed on.
func logQuery(asked url.Values) url.Values {
	out := url.Values{}
	for _, name := range []string{"container", "follow", "previous", "sinceSeconds", "sinceTime",
		"timestamps", "tailLines", "limitBytes", "stream"} {
		if values := asked[name]; len(values) > 0 {
			out.Set(name, values[0])
		}
	}
	return out
}

var podResource = appResources[0]

// serveLog sends one pod's log. The namespace's pods are read fresh first, so
// what is decided on is the pod the log is about to come from. A nil answer means it was served
// or, once streaming, recorded.
func (a *appCall) serveLog(c *gin.Context, event *Event, pod string, query url.Values) *CallError {
	ctx, cancel := context.WithTimeout(c.Request.Context(), proxyTimeout)
	defer cancel()
	found, refused := a.located(ctx, podResource, "v1", pod)
	if refused != nil {
		return refused
	}
	nameApplications(event, found.grant)

	path := namespacedPath("", "v1", a.namespace, "pods") + "/" + url.PathEscape(pod) + "/log"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	c.Header("X-Content-Type-Options", "nosniff")
	if kubeparams.Bool(query, "follow") {
		if err := a.p.limiter.Wait(ctx, a.user.ID, a.user.Username, a.cluster.ID, a.cluster.Name); err != nil {
			return throttledCallError(err)
		}
		tunnel, ok := a.p.registry.Get(a.cluster.ID)
		if !ok {
			return &CallError{Status: http.StatusServiceUnavailable, Message: ErrNoTunnel.Error()}
		}
		event.Streaming, event.Path = true, path
		header := a.header("application/json, */*")
		// A chunk is passed on as it arrives, so it has to arrive readable.
		delete(header, "Accept-Encoding")
		a.p.serveBodyStream(c, tunnel, event, header, &applicationStream{call: a, still: a.stillAllowed(c, found)})
		return nil
	}
	resp, refused := a.fetch(ctx, path, "application/json, */*")
	if refused != nil {
		return refused
	}
	if resp.Status != http.StatusOK {
		return a.clusterRefusal(resp.Status, resp.Body)
	}
	a.p.served(c, event)
	c.Data(http.StatusOK, "text/plain; charset=utf-8", resp.Body)
	return nil
}

// applicationStream is what a followed log under application access needs that
// another stream does not: being asked about again, and failing in kubemg's words.
type applicationStream struct {
	call  *appCall
	still func() error
}

// stillAllowed asks again whether an open log may go on: the credential, the
// account, access to the application that owns the pod and, where a label gave
// it, the label.
func (a *appCall) stillAllowed(c *gin.Context, pod ownedObject) func() error {
	claims, _ := auth.ClaimsFrom(c)
	return func() error {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
		defer cancel()
		if claims != nil && a.p.issued.Observe(claims.ID) {
			return errors.New("the credential was revoked, so kubemg ended the log")
		}
		user, err := a.p.store.UserByID(ctx, a.user.ID)
		if err != nil || !user.IsActive {
			return errors.New("the account could not be confirmed, so kubemg ended the log")
		}
		user.Normalize()
		grants, err := UsableApplicationGrants(ctx, a.p.applications, user, a.cluster.ID)
		if err != nil {
			return errors.New("access to the application could not be confirmed, so kubemg ended the log")
		}
		ended := errors.New("access to the application ended, so kubemg ended the log")
		grant, ok := owningGrant(grants, a.cluster.ID, a.namespace, pod.top)
		if !ok {
			return ended
		}
		if claimOf(grant.Targets, a.cluster.ID, a.namespace, pod.top) != claimLabel {
			return nil
		}
		// A label is the cluster's to change, so it is read again and not
		// remembered from when the log opened.
		kind := pod.top.Kind
		if pod.top.Group != "" {
			kind += "." + pod.top.Group
		}
		now, refused := a.p.TargetTop(ctx, a.cluster, db.ApplicationTarget{Namespace: a.namespace, Value: kind + "/" + pod.top.Name})
		if refused != nil {
			return errors.New("the application's label could not be confirmed, so kubemg ended the log")
		}
		if _, ok := owningGrant(grants, a.cluster.ID, a.namespace, now.meta()); !ok {
			return ended
		}
		return nil
	}
}

// served records a call that was answered.
func (p *Proxy) served(c *gin.Context, event *Event) {
	event.Status = http.StatusOK
	event.Duration = time.Since(event.At)
	p.auditor.Record(c.Request.Context(), *event)
}

// refuse records a call that was not, and answers it in both shapes.
func (p *Proxy) refuse(c *gin.Context, event *Event, refused *CallError) {
	if refused.RetryAfter > 0 {
		c.Header("Retry-After", strconv.Itoa(refused.RetryAfter))
	}
	switch refused.Status {
	case http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests:
		if !refused.byCluster {
			event.RefusedBy = RefusedByKubeMG
		}
	}
	p.fail(c, event, refused.Status, refused.Message)
}

// applicationRequest is what Handle knows of a call when it asks about
// applications.
type applicationRequest struct {
	started   time.Time
	user      *db.User
	cluster   *db.Cluster
	grant     db.UserClusterAccess
	held      bool
	path      string
	parsed    APIPath
	delimiter string
}

// handleApplication answers a call no grant on the cluster covers, and reports
// whether it did. A caller with a grant keeps the ordinary refusal unless the
// call is for a namespace one of their applications is in.
func (p *Proxy) handleApplication(c *gin.Context, req applicationRequest) bool {
	// A custom grant is whatever the cluster binds to the team, which may be
	// nothing here. It does not win over an application the way a role does.
	var custom *db.UserClusterAccess
	if req.held {
		here, outside := grantForCall(req.grant, c.Request.Method, req.parsed, req.path)
		if ambiguousPath(req.path) != "" || req.parsed.Namespace == "" {
			return false
		}
		if outside == "" {
			if here.K8sRole != db.K8sRoleCustom {
				return false
			}
			custom = &here
		}
	}
	grants, err := UsableApplicationGrants(c.Request.Context(), p.applications, req.user, req.cluster.ID)
	if err != nil {
		if req.held {
			return false
		}
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "could not load access to applications"})
		return true
	}
	if len(grants) == 0 {
		if req.held {
			return false
		}
		const reason = "no access to this cluster"
		if isDiscovery(req.path) {
			// kubectl prints the words of a refused discovery only when they come as
			// plain text; a Status there reads as "unknown".
			c.Abort()
			c.String(http.StatusForbidden, reason)
			return true
		}
		c.AbortWithStatusJSON(http.StatusForbidden, refusalBody(http.StatusForbidden, reason))
		return true
	}
	namespaces := db.ApplicationNamespaces(grants)
	if req.held && !slices.Contains(namespaces, req.parsed.Namespace) {
		return false
	}

	call := p.newAppCall(req.user, req.cluster, req.parsed.Namespace, grants)
	if custom != nil && !p.teamRefused(c, req, call, *custom, namespaces) {
		return false
	}
	event := call.event(req.started, c.Request.Method, req.path)
	if len(call.grants) == 0 {
		nameApplications(&event, grants...)
	}

	// The checks every call gets, in the order Handle makes them.
	switch reason := ambiguousPath(req.path); {
	case kubeparams.TooManyParams(req.path):
		event.RefusedBy = RefusedByKubeMG
		p.fail(c, &event, http.StatusBadRequest, "the query has more parameters than kubemg reads ("+
			strconv.Itoa(kubeparams.MaxParams)+" by default); split the call")
		return true
	case req.delimiter != "":
		p.refuse(c, &event, refusal(req.delimiter))
		return true
	case reason != "":
		p.refuse(c, &event, refusal(reason))
		return true
	}
	discovery := readOnlyMethod(c.Request.Method) && isDiscovery(req.path)
	if !discovery {
		if refused := call.refusal(c.Request.Method, req.path, req.parsed, namespaces); refused != nil {
			p.refuse(c, &event, refused)
			return true
		}
	}
	if reason := p.agentNamespaceRefusal(req.user, call.clusterGrant(), req.parsed); reason != "" {
		p.refuse(c, &event, refusal(reason))
		return true
	}
	decision := p.guardAPIRequest(req.cluster.ID, c.Request.Method, req.path)
	if decision.Blocked() {
		p.failGuardrail(c, &event, decision)
		return true
	}
	noteGuardrail(&event, decision)

	if discovery {
		p.applicationDiscovery(c, call, &event, req.path)
		return true
	}
	if req.parsed.Subresource == "log" {
		if refused := call.serveLog(c, &event, req.parsed.Name, logQuery(kubeparams.Query(req.path))); refused != nil {
			p.refuse(c, &event, refused)
		}
		return true
	}
	if refused := call.serveObjects(c, &event, req.path, req.parsed); refused != nil {
		p.refuse(c, &event, refused)
	}
	return true
}

// teamRefused reports whether a custom member's read is one access to an
// application serves and the cluster refuses their team. The two add up: what the
// team is bound to is answered first and whole, so a shell, or a list its Role
// allows, is never narrowed to an application. Every other call, and every
// refusal of KubeMG's own, stays on the ordinary path, which records it.
//
// The cluster is asked with the smallest read that has the same authorization,
// and the ask is not recorded: the request is one row, whichever path serves it.
func (p *Proxy) teamRefused(c *gin.Context, req applicationRequest, call *appCall,
	here db.UserClusterAccess, namespaces []string,
) bool {
	method := c.Request.Method
	if kubeparams.TooManyParams(req.path) || req.delimiter != "" ||
		call.refusal(method, req.path, req.parsed, namespaces) != nil ||
		p.agentNamespaceRefusal(req.user, here, req.parsed) != "" ||
		p.guardAPIRequest(req.cluster.ID, method, req.path).Blocked() {
		return false
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), proxyTimeout)
	defer cancel()
	if p.limiter.Wait(ctx, req.user.ID, req.user.Username, req.cluster.ID, req.cluster.Name) != nil {
		return false
	}
	tunnel, ok := p.registry.Get(req.cluster.ID)
	if !ok {
		return false
	}
	resp, err := tunnel.Do(ctx, &Request{Method: http.MethodGet, Path: probePath(req.path, req.parsed),
		Header: map[string][]string{
			"Accept":            {"application/json"},
			"Impersonate-User":  {ImpersonationUser(req.user)},
			"Impersonate-Group": ImpersonationGroups(here, req.cluster),
		}})
	if err != nil {
		var remote *ErrRemoteStatus
		return errors.As(err, &remote) && remote.Status == http.StatusForbidden
	}
	return resp.Status == http.StatusForbidden
}

// probePath is a read trimmed to as little as the API server will answer: a log
// of one line that is not followed, and a list of one object.
func probePath(path string, parsed APIPath) string {
	bare, _, _ := strings.Cut(path, "?")
	asked := kubeparams.Query(path)
	keep := url.Values{}
	switch {
	case parsed.Subresource == "log":
		keep.Set("tailLines", "1")
		if container := asked.Get("container"); container != "" {
			keep.Set("container", container)
		}
	case parsed.Name == "":
		keep.Set("limit", "1")
		for _, name := range []string{"labelSelector", "fieldSelector"} {
			if value := asked.Get(name); value != "" {
				keep.Set(name, value)
			}
		}
	}
	if len(keep) == 0 {
		return bare
	}
	return bare + "?" + keep.Encode()
}

func (a *appCall) event(started time.Time, method, path string) Event {
	parsed := ParsePath(path)
	event := Event{
		At: started.UTC(), UserID: a.user.ID, Username: a.user.Username,
		ClusterID: a.cluster.ID, Cluster: a.cluster.Name,
		Verb: VerbFor(method, path), Method: method, Path: path,
		Namespace: parsed.Namespace, Resource: parsed.Resource,
		ImpersonatedUser:   ImpersonationUser(a.user),
		ImpersonatedGroups: ImpersonationGroups(a.clusterGrant(), a.cluster),
	}
	event.Name = ObjectName(parsed, event.Verb, path, nil)
	nameApplications(&event, a.grants...)
	return event
}

// address splits a namespaced API path into group, version and what follows.
func address(path string) (group, version string, rest []string) {
	bare, _, _ := strings.Cut(path, "?")
	segments := strings.Split(strings.TrimPrefix(bare, "/"), "/")
	switch {
	case len(segments) >= 5 && segments[0] == "api" && segments[2] == "namespaces":
		return "", segments[1], segments[4:]
	case len(segments) >= 6 && segments[0] == "apis" && segments[3] == "namespaces":
		return segments[1], segments[2], segments[5:]
	}
	return "", "", nil
}

// refusal says why access to an application does not cover a call, or nil.
func (a *appCall) refusal(method, path string, parsed APIPath, namespaces []string) *CallError {
	if parsed.Namespace == "" {
		return refusal("your access is to applications in " + strings.Join(namespaces, ", ") +
			"; name one of those namespaces")
	}
	if !slices.Contains(namespaces, parsed.Namespace) {
		return refusal("namespace " + parsed.Namespace + " holds none of your applications")
	}
	query := kubeparams.Query(path)
	if kubeparams.Bool(query, "watch") || parsed.Legacy == "watch" {
		return refusal("access to an application does not include watching; run the command again to refresh")
	}
	if method != http.MethodGet {
		return refusal("access to an application only reads; this request would change something")
	}
	group, version, rest := address(path)
	res, known := findAppResource(group, version, parsed.Resource)
	log := known && res.kind == "Pod" && parsed.Subresource == "log"
	if !known || parsed.Legacy != "" || len(rest) > 3 || slices.Contains(rest, "") ||
		(parsed.Subresource != "" && !log) {
		what := parsed.Resource
		if parsed.Subresource != "" {
			what += "/" + parsed.Subresource
		}
		return refusal("access to an application does not include " + what)
	}
	if res.logs == nil && !a.canView() {
		return refusal("your access here is Logs only, which covers pods and their logs, not " + parsed.Resource)
	}
	return nil
}

// serveObjects answers a get or a list of a kind application access can read.
func (a *appCall) serveObjects(c *gin.Context, event *Event, path string, parsed APIPath) *CallError {
	format, ok := negotiate(c.Request.Header)
	if !ok {
		return &CallError{Status: http.StatusNotAcceptable,
			Message: "with access to an application kubemg answers in JSON only; ask for application/json"}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), proxyTimeout)
	defer cancel()

	query := kubeparams.Query(path)
	include := query.Get("includeObject")
	group, version, _ := address(path)
	res, _ := findAppResource(group, version, parsed.Resource)

	var answer any
	if parsed.Name != "" {
		found, columns, refused := a.named(ctx, res, version, parsed.Name, format.table, include == "Object")
		if refused != nil {
			return refused
		}
		nameApplications(event, found.grant)
		if format.table {
			answer = a.tableAnswer(res, ownedPage{columns: columns, objects: []ownedObject{found}}, version, format.tableVersion, include)
		} else if answer, ok = res.object(found.raw, version, found.grant.Level); !ok {
			return notYours(res.resource, parsed.Name)
		}
	} else {
		limit := 0
		if raw := query.Get("limit"); raw != "" {
			parsedLimit, err := strconv.Atoi(raw)
			if err != nil || parsedLimit < 0 {
				return &CallError{Status: http.StatusBadRequest, Message: "limit must be a whole number, zero or more"}
			}
			limit = parsedLimit
		}
		page, refused := a.list(ctx, res, version, listOptions{
			labels: query.Get("labelSelector"), fields: query.Get("fieldSelector"),
			version: query.Get("resourceVersion"), versionMatch: query.Get("resourceVersionMatch"),
			limit: limit, token: query.Get("continue"), table: format.table, whole: include == "Object",
		})
		if refused != nil {
			return refused
		}
		if format.table {
			answer = a.tableAnswer(res, page, version, format.tableVersion, include)
		} else {
			items := []any{}
			for _, object := range page.objects {
				if built, ok := res.object(object.raw, version, object.grant.Level); ok {
					items = append(items, built)
				}
			}
			answer = gin.H{"kind": res.kind + "List", "apiVersion": res.apiVersion(version),
				"metadata": listMeta(page), "items": items}
		}
	}
	a.p.served(c, event)
	c.JSON(http.StatusOK, answer)
	return nil
}

// applicationDiscovery passes on what kubectl has to read before it can ask for
// anything: which kinds the cluster has, and none of its objects.
func (p *Proxy) applicationDiscovery(c *gin.Context, call *appCall, event *Event, path string) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), proxyTimeout)
	defer cancel()
	if err := p.limiter.Wait(ctx, call.user.ID, call.user.Username, call.cluster.ID, call.cluster.Name); err != nil {
		p.failThrottled(c, event, err)
		return
	}
	tunnel, ok := p.registry.Get(call.cluster.ID)
	if !ok {
		p.fail(c, event, http.StatusServiceUnavailable, ErrNoTunnel.Error())
		return
	}
	resp, err := tunnel.Do(ctx, &Request{Method: c.Request.Method, Path: path,
		Header: forwardHeaders(c.Request.Header, call.user, call.cluster, call.clusterGrant())})
	if err != nil {
		refused := call.tunnelRefusal(err)
		p.fail(c, event, refused.Status, refused.Message)
		return
	}
	if resp.Error != "" {
		refused := call.agentRefusal(resp.Error)
		p.fail(c, event, refused.Status, refused.Message)
		return
	}
	if resp.Status >= http.StatusMultipleChoices && resp.Status != http.StatusNotModified {
		refused := call.clusterRefusal(resp.Status, resp.Body)
		p.fail(c, event, refused.Status, refused.Message)
		return
	}
	event.Status, event.Duration = resp.Status, time.Since(event.At)
	p.auditor.Record(c.Request.Context(), *event)
	writeResponse(c, resp)
}

/*
 * What the console's own pages read. The same calls as kubectl's, by the same
 * functions, answered in the console's words.
 */

// ApplicationPod is a pod as the console lists it.
type ApplicationPod struct {
	Name       string                 `json:"name"`
	Namespace  string                 `json:"namespace"`
	Phase      string                 `json:"phase"`
	Ready      bool                   `json:"ready"`
	Containers []ApplicationContainer `json:"containers"`
	CreatedAt  time.Time              `json:"created_at"`
	// Workload is the object at the top of the pod's owners, as Kind/name, or nil
	// for a pod nothing controls.
	Workload *string `json:"workload"`
}

// ApplicationContainer is one container's state, without the cluster's message.
type ApplicationContainer struct {
	Name     string `json:"name"`
	Ready    bool   `json:"ready"`
	Restarts int32  `json:"restarts"`
	State    string `json:"state"`
	Reason   string `json:"reason"`
	Init     bool   `json:"init"`
}

// ApplicationWorkload is a workload as the console lists it. Desired and Ready
// are nil for a kind that keeps no such count.
type ApplicationWorkload struct {
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	Namespace string    `json:"namespace"`
	Desired   *int32    `json:"desired"`
	Ready     *int32    `json:"ready"`
	Images    []string  `json:"images"`
	CreatedAt time.Time `json:"created_at"`
}

// PodCount is how many of an application's pods are ready.
type PodCount struct {
	Ready int `json:"ready"`
	Total int `json:"total"`
}

// applicationPodPage is how many pods one console page asks for.
const applicationPodPage = 500

// consoleRead vets and records one read of the console's, around work.
func (a *appCall) consoleRead(ctx context.Context, path string, work func(*Event) *CallError) *CallError {
	event := a.event(time.Now(), http.MethodGet, path)
	refused := func() *CallError {
		parsed := ParsePath(path)
		if reason := a.p.agentNamespaceRefusal(a.user, a.clusterGrant(), parsed); reason != "" {
			return refusal(reason)
		}
		decision := a.p.guardAPIRequest(a.cluster.ID, http.MethodGet, path)
		noteGuardrail(&event, decision)
		if decision.Blocked() {
			return &CallError{Status: http.StatusForbidden, Message: decision.Message(),
				Policy: decision.Policy, Scope: decision.Scope}
		}
		return work(&event)
	}()
	event.Status, event.Duration = http.StatusOK, time.Since(event.At)
	if refused != nil {
		event.Status, event.Error = refused.Status, refused.Message
		if refused.Status < http.StatusInternalServerError && !refused.byCluster {
			event.RefusedBy = RefusedByKubeMG
		}
	}
	a.p.auditor.Record(ctx, event)
	return refused
}

// ApplicationPods lists the pods of the application a grant is for, a page at a
// time. An empty page with a token is not the end.
func (p *Proxy) ApplicationPods(ctx context.Context, user *db.User, cluster *db.Cluster,
	grant db.ApplicationGrant, token string,
) ([]ApplicationPod, string, *CallError) {
	ctx, cancel := context.WithTimeout(ctx, proxyTimeout)
	defer cancel()
	namespaces := grant.Namespaces()
	at := 0
	if token != "" {
		// The token says which namespace it belongs to; list checks the rest.
		var opened pageToken
		plain, err := p.pages.Open(token)
		if !secretbox.IsSealed(token) || err != nil || json.Unmarshal([]byte(plain), &opened) != nil {
			return nil, "", errPageToken
		}
		if at = slices.Index(namespaces, opened.Namespace); at < 0 {
			return nil, "", errPageToken
		}
	}
	pods := []ApplicationPod{}
	for ; at < len(namespaces); at, token = at+1, "" {
		call := p.newAppCall(user, cluster, namespaces[at], []db.ApplicationGrant{grant})
		var page ownedPage
		refused := call.consoleRead(ctx, namespacedPath("", "v1", namespaces[at], "pods"), func(*Event) *CallError {
			var refused *CallError
			page, refused = call.list(ctx, podResource, "v1", listOptions{limit: applicationPodPage, token: token})
			return refused
		})
		if refused != nil {
			return nil, "", refused
		}
		for _, object := range page.objects {
			var pod corev1.Pod
			if json.Unmarshal(object.raw, &pod) == nil {
				pods = append(pods, consolePod(&pod, object.top))
			}
		}
		if page.next != "" {
			return pods, page.next, nil
		}
	}
	return pods, "", nil
}

func consolePod(pod *corev1.Pod, top objectMeta) ApplicationPod {
	out := ApplicationPod{Name: pod.Name, Namespace: pod.Namespace, Phase: string(pod.Status.Phase),
		Ready: podReady(pod), Containers: []ApplicationContainer{}, CreatedAt: pod.CreationTimestamp.UTC()}
	if top.UID != string(pod.UID) {
		workload := top.Kind + "/" + top.Name
		out.Workload = &workload
	}
	add := func(names []corev1.Container, statuses []corev1.ContainerStatus, init bool) {
		for _, one := range names {
			built := ApplicationContainer{Name: one.Name, State: "waiting", Init: init}
			for _, status := range statuses {
				if status.Name != one.Name {
					continue
				}
				built.Ready, built.Restarts = status.Ready, status.RestartCount
				switch {
				case status.State.Running != nil:
					built.State = "running"
				case status.State.Terminated != nil:
					built.State, built.Reason = "terminated", status.State.Terminated.Reason
				case status.State.Waiting != nil:
					built.Reason = status.State.Waiting.Reason
				}
			}
			out.Containers = append(out.Containers, built)
		}
	}
	add(pod.Spec.InitContainers, pod.Status.InitContainerStatuses, true)
	add(pod.Spec.Containers, pod.Status.ContainerStatuses, false)
	return out
}

func podReady(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Status.Conditions, func(condition corev1.PodCondition) bool {
		return condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue
	})
}

// ApplicationWorkloads lists what the application runs, for a Viewer.
func (p *Proxy) ApplicationWorkloads(ctx context.Context, user *db.User, cluster *db.Cluster,
	grant db.ApplicationGrant,
) ([]ApplicationWorkload, *CallError) {
	ctx, cancel := context.WithTimeout(ctx, proxyTimeout)
	defer cancel()
	out := []ApplicationWorkload{}
	for _, namespace := range grant.Namespaces() {
		call := p.newAppCall(user, cluster, namespace, []db.ApplicationGrant{grant})
		for _, res := range appResources {
			if _, workload := listedKinds[res.kind]; !workload || res.logs != nil {
				continue
			}
			refused := call.consoleRead(ctx, namespacedPath(res.group, "v1", namespace, res.resource), func(*Event) *CallError {
				if !call.canView() {
					return refusal("your access to " + grant.Name + " is Logs only, which does not include workloads")
				}
				page, refused := call.list(ctx, res, "v1", listOptions{})
				if refused != nil {
					return refused
				}
				if page.next != "" {
					return &CallError{Status: http.StatusBadGateway,
						Message: "the namespace has more " + res.resource + " than kubemg reads at once"}
				}
				for _, object := range page.objects {
					if built, ok := consoleWorkload(res.kind, object.raw); ok {
						out = append(out, built)
					}
				}
				return nil
			})
			if refused != nil {
				return nil, refused
			}
		}
	}
	return out, nil
}

// consoleWorkload reads one workload. One made by another workload is left out:
// a Deployment's ReplicaSets and a CronJob's Jobs are that Deployment and CronJob.
func consoleWorkload(kind string, raw json.RawMessage) (ApplicationWorkload, bool) {
	type podTemplate struct {
		Spec struct {
			InitContainers []struct{ Image string } `json:"initContainers"`
			Containers     []struct{ Image string } `json:"containers"`
		} `json:"spec"`
	}
	object := struct {
		Metadata metav1.ObjectMeta `json:"metadata"`
		Spec     struct {
			Replicas    *int32      `json:"replicas"`
			Template    podTemplate `json:"template"`
			JobTemplate struct {
				Spec struct {
					Template podTemplate `json:"template"`
				} `json:"spec"`
			} `json:"jobTemplate"`
		} `json:"spec"`
		Status struct {
			Ready     int32 `json:"readyReplicas"`
			Desired   int32 `json:"desiredNumberScheduled"`
			NodeReady int32 `json:"numberReady"`
		} `json:"status"`
	}{}
	if json.Unmarshal(raw, &object) != nil {
		return ApplicationWorkload{}, false
	}
	if owner := metav1.GetControllerOfNoCopy(&object.Metadata); owner != nil && owner.Kind != "" {
		if _, listed := listedKinds[owner.Kind]; listed {
			return ApplicationWorkload{}, false
		}
	}
	out := ApplicationWorkload{Kind: kind, Name: object.Metadata.Name, Namespace: object.Metadata.Namespace,
		Images: []string{}, CreatedAt: object.Metadata.CreationTimestamp.UTC()}
	switch kind {
	case "Deployment", "StatefulSet", "ReplicaSet":
		desired := int32(1)
		if object.Spec.Replicas != nil {
			desired = *object.Spec.Replicas
		}
		out.Desired, out.Ready = &desired, &object.Status.Ready
	case "DaemonSet":
		out.Desired, out.Ready = &object.Status.Desired, &object.Status.NodeReady
	}
	from := object.Spec.Template
	if kind == "CronJob" {
		from = object.Spec.JobTemplate.Spec.Template
	}
	for _, one := range append(from.Spec.InitContainers, from.Spec.Containers...) {
		if one.Image != "" && !slices.Contains(out.Images, one.Image) {
			out.Images = append(out.Images, one.Image)
		}
	}
	return out, true
}

// ApplicationHealth counts the ready pods of each application a person has on
// one cluster, by application id. An application whose pods could not all be
// read is left out, which is not the same as having none.
func (p *Proxy) ApplicationHealth(ctx context.Context, user *db.User, cluster *db.Cluster,
	grants []db.ApplicationGrant,
) map[uint]PodCount {
	counts, unread := map[uint]PodCount{}, map[uint]bool{}
	for _, grant := range grants {
		counts[grant.ApplicationID] = PodCount{}
	}
	for _, namespace := range db.ApplicationNamespaces(grants) {
		call := p.newAppCall(user, cluster, namespace, grants)
		var page ownedPage
		refused := call.consoleRead(ctx, namespacedPath("", "v1", namespace, "pods"), func(*Event) *CallError {
			var refused *CallError
			page, refused = call.list(ctx, podResource, "v1", listOptions{})
			return refused
		})
		if refused != nil || page.next != "" {
			for _, grant := range call.grants {
				unread[grant.ApplicationID] = true
			}
			continue
		}
		for _, object := range page.objects {
			var pod corev1.Pod
			// A Job's finished pod is not one that should be ready.
			if json.Unmarshal(object.raw, &pod) != nil || pod.Status.Phase == corev1.PodSucceeded {
				continue
			}
			for _, grant := range call.grants {
				if _, ok := owningGrant([]db.ApplicationGrant{grant}, cluster.ID, namespace, object.top); !ok {
					continue
				}
				count := counts[grant.ApplicationID]
				count.Total++
				if podReady(&pod) {
					count.Ready++
				}
				counts[grant.ApplicationID] = count
			}
		}
	}
	for id := range unread {
		delete(counts, id)
	}
	return counts
}

// consoleAnswerKey marks a request of the console's own that the proxy answers
// itself: a refusal is then the API's {"error"}, not a Kubernetes Status.
const consoleAnswerKey = "kubemg_console_answer"

// ApplicationLog serves one pod's log to the console. missing is its answer for
// a pod that is not the application's, or is not there.
func (p *Proxy) ApplicationLog(c *gin.Context, user *db.User, cluster *db.Cluster,
	grant db.ApplicationGrant, namespace, pod string, query url.Values, missing *CallError,
) {
	c.Set(consoleAnswerKey, true)
	call := p.newAppCall(user, cluster, namespace, []db.ApplicationGrant{grant})
	path := namespacedPath("", "v1", namespace, "pods") + "/" + url.PathEscape(pod) + "/log?" + query.Encode()
	event := call.event(time.Now(), http.MethodGet, path)
	if len(call.grants) == 0 || !pathPart.MatchString(pod) {
		p.refuse(c, &event, missing)
		return
	}
	if reason := p.agentNamespaceRefusal(user, call.clusterGrant(), ParsePath(path)); reason != "" {
		p.refuse(c, &event, refusal(reason))
		return
	}
	decision := p.guardAPIRequest(cluster.ID, http.MethodGet, path)
	if decision.Blocked() {
		p.failGuardrail(c, &event, decision)
		return
	}
	noteGuardrail(&event, decision)
	refused := call.serveLog(c, &event, pod, logQuery(query))
	if refused == nil {
		return
	}
	if *refused == *notYours(podResource.resource, pod) {
		refused = missing
	}
	p.refuse(c, &event, refused)
}
