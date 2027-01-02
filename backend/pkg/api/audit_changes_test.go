package api

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

// Registering or removing a cluster and handing out access to one never reach a
// cluster, so these rows are the only account of who did it. Each attempt
// leaves exactly one, whether it landed, was refused or failed.

// onlyChange asserts the trail holds exactly one record, and returns it with
// the details on its path.
func onlyChange(t *testing.T, auditor *recordingAuditor, verb string, status int) (bastion.Event, url.Values) {
	t.Helper()
	events := auditor.all()
	if len(events) != 1 {
		t.Fatalf("expected exactly one audit record, got %d: %+v", len(events), events)
	}
	event := events[0]
	if event.Verb != verb || event.Status != status {
		t.Fatalf("expected %s with status %d, got %s with %d", verb, status, event.Verb, event.Status)
	}
	refused := status >= 400 && status < 500
	if (event.RefusedBy == bastion.RefusedByKubeMG) != refused {
		t.Fatalf("status %d carries refused_by=%q", status, event.RefusedBy)
	}
	if (event.Error != "") != (status >= 400) {
		t.Fatalf("status %d carries the error %q", status, event.Error)
	}
	parsed, err := url.Parse(event.Path)
	if err != nil {
		t.Fatalf("path %q: %v", event.Path, err)
	}
	return event, parsed.Query()
}

func expectDetails(t *testing.T, got url.Values, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if joined := strings.Join(got[key], "|"); joined != value {
			t.Errorf("%s is %q, want %q (all: %v)", key, joined, value, got)
		}
	}
}

func TestClusterChangesAreRecorded(t *testing.T) {
	env, auditor := newRefusalEnv(t)
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	rec := env.do(t, http.MethodPost, "/api/v1/clusters", env.tokenFor(t, admin),
		map[string]string{"name": "prod-eu", "environment": "staging", "connection_mode": "agent"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d (%s)", rec.Code, rec.Body.String())
	}
	id := decode[clusterResponse](t, rec).ID
	path := "/api/v1/clusters/" + itoa(id)

	about := func(verb string, status int) url.Values {
		t.Helper()
		event, details := onlyChange(t, auditor, verb, status)
		if event.Username != "admin" || event.UserID != admin.ID {
			t.Fatalf("the record must name who acted, got %q/%d", event.Username, event.UserID)
		}
		if event.Name != "prod-eu" || event.Cluster != "prod-eu" || event.ClusterID != id || event.Resource != "clusters" {
			t.Fatalf("the record must name the cluster, got %+v", event)
		}
		auditor.reset()
		return details
	}
	expectDetails(t, about(verbClusterCreate, http.StatusCreated),
		map[string]string{"environment": "staging", "connection_mode": "agent"})

	rec = env.do(t, http.MethodPatch, path, env.tokenFor(t, admin),
		map[string]string{"environment": "prod", "description": "pager: hunter2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d (%s)", rec.Code, rec.Body.String())
	}
	details := about(verbClusterUpdate, http.StatusOK)
	expectDetails(t, details, map[string]string{
		"environment": "prod", "previous_environment": "staging", "description": "changed", "short_name": "",
	})

	if rec = env.do(t, http.MethodDelete, path, env.tokenFor(t, admin), nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d (%s)", rec.Code, rec.Body.String())
	}
	// The cluster is gone by now, and the record still says which one it was.
	about(verbClusterDelete, http.StatusNoContent)
}

func TestPermissionChangesAreRecorded(t *testing.T) {
	env, auditor := newRefusalEnv(t)
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	ada := env.store.addUser("ada", "pw", db.RoleUser)
	team := env.store.addGroup("Payments Team")
	cluster := env.store.addAgentCluster("edge", db.EnvDev, "agent-token")

	cases := []struct {
		subjectType string
		subjectID   uint
		name        string
		namespaces  []string
		recorded    string
	}{
		{"user", ada.ID, "user ada", []string{"team-a", "team-b"}, "team-a,team-b"},
		{"group", team.ID, "group Payments Team", nil, "*"},
	}
	for _, tc := range cases {
		for _, step := range []struct {
			route, verb string
			status      int
		}{
			{"assign", verbPermissionAssign, http.StatusOK},
			{"revoke", verbPermissionRevoke, http.StatusNoContent},
		} {
			t.Run(tc.subjectType+" "+step.route, func(t *testing.T) {
				auditor.reset()
				rec := env.do(t, http.MethodPost, "/api/v1/permissions/"+step.route, env.tokenFor(t, admin), map[string]any{
					"subject_type": tc.subjectType, "subject_id": tc.subjectID, "cluster_id": cluster.ID,
					"k8s_role": "edit", "namespaces": tc.namespaces,
				})
				if rec.Code != step.status {
					t.Fatalf("got %d (%s)", rec.Code, rec.Body.String())
				}
				event, details := onlyChange(t, auditor, step.verb, step.status)
				if event.Username != "admin" || event.Name != tc.name || event.Resource != "permissions" ||
					event.Cluster != "edge" || event.ClusterID != cluster.ID {
					t.Fatalf("unexpected record: %+v", event)
				}
				expectDetails(t, details, map[string]string{
					"role": "edit", "namespaces": tc.recorded,
					"subject_type": tc.subjectType, "subject_id": itoa(tc.subjectID),
				})
			})
		}
	}
}

// A revoke takes a temporary grant along with the standing one, so the record
// names both.
func TestARevokeNamesEveryGrantItRemoved(t *testing.T) {
	change := permissionChange(subjectUser, 7, 3)
	change.addGrant("view", db.GrantSourceLocal, "")
	change.addGrant("cluster-admin", db.GrantSourceJIT, "team-a")
	expectDetails(t, change.details, map[string]string{
		"role": "view|cluster-admin", "namespaces": "*|team-a", "source": db.GrantSourceLocal + "|" + db.GrantSourceJIT,
	})
}

func TestRefusedAndFailedChangesAreRecordedOnce(t *testing.T) {
	const assign, revoke = "/api/v1/permissions/assign", "/api/v1/permissions/revoke"
	agent := map[string]any{"name": "new", "environment": "dev", "connection_mode": "agent"}
	grant := func(subject, cluster uint) map[string]any {
		return map[string]any{"subject_type": "user", "subject_id": subject, "cluster_id": cluster, "k8s_role": "edit"}
	}
	// The ids the store below hands out, in order.
	const admin, user, cluster, missing = 1, 2, 3, 999
	one := "/api/v1/clusters/" + itoa(cluster)
	gone := "/api/v1/clusters/" + itoa(missing)
	broken := errors.New("the database is away")

	cases := []struct {
		name         string
		caller       string
		method, path string
		body         any
		storeErr     error
		verb         string
		status       int
		object       string
	}{
		{"create by a non-admin", "user", "POST", "/api/v1/clusters", agent, nil, verbClusterCreate, 403, ""},
		{"update by a non-admin", "user", "PATCH", one, nil, nil, verbClusterUpdate, 403, ""},
		{"delete by a non-admin", "user", "DELETE", one, nil, nil, verbClusterDelete, 403, ""},
		{"assign by a non-admin", "user", "POST", assign, grant(user, cluster), nil, verbPermissionAssign, 403, ""},
		{"revoke by a non-admin", "user", "POST", revoke, grant(user, cluster), nil, verbPermissionRevoke, 403, ""},

		{"delete of no cluster by a non-admin", "user", "DELETE", gone, nil, nil, verbClusterDelete, 403, ""},

		{"create with no name", "admin", "POST", "/api/v1/clusters", map[string]any{}, nil, verbClusterCreate, 400, ""},
		{"create of a name taken", "admin", "POST", "/api/v1/clusters",
			map[string]any{"name": "edge", "environment": "dev", "connection_mode": "agent"}, nil, verbClusterCreate, 409, "edge"},
		{"update with a bad environment", "admin", "PATCH", one, map[string]any{"environment": "qa"}, nil, verbClusterUpdate, 400, ""},
		{"update of no cluster", "admin", "PATCH", gone, map[string]any{}, nil, verbClusterUpdate, 404, ""},
		{"delete of no cluster", "admin", "DELETE", gone, nil, nil, verbClusterDelete, 404, ""},
		{"assign with a bad namespace", "admin", "POST", assign,
			map[string]any{"subject_type": "user", "subject_id": user, "cluster_id": cluster, "k8s_role": "edit", "namespaces": []string{"Not A Name"}},
			nil, verbPermissionAssign, 400, "user #2"},
		{"assign to nobody", "admin", "POST", assign, grant(missing, cluster), nil, verbPermissionAssign, 404, "user #999"},
		{"assign on no cluster", "admin", "POST", assign, grant(user, missing), nil, verbPermissionAssign, 404, "user #2"},
		{"revoke of no grant", "admin", "POST", revoke, grant(user, cluster), nil, verbPermissionRevoke, 404, "user ada"},

		{"create that fails", "admin", "POST", "/api/v1/clusters", agent, broken, verbClusterCreate, 500, "new"},
		{"update that fails", "admin", "PATCH", one, map[string]any{"short_name": "ED"}, broken, verbClusterUpdate, 500, "edge"},
		{"delete that fails", "admin", "DELETE", one, nil, broken, verbClusterDelete, 500, "edge"},
		{"assign that fails", "admin", "POST", assign, grant(user, cluster), broken, verbPermissionAssign, 500, "user ada"},
		{"revoke that fails", "admin", "POST", revoke, grant(user, cluster), broken, verbPermissionRevoke, 500, "user ada"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, auditor := newRefusalEnv(t)
			callers := map[string]*db.User{
				"admin": env.store.addUser("admin", "pw", db.RoleAdmin),
				"user":  env.store.addUser("ada", "pw", db.RoleUser),
			}
			edge := env.store.addAgentCluster("edge", db.EnvDev, "agent-token")
			if callers["admin"].ID != admin || callers["user"].ID != user || edge.ID != cluster {
				t.Fatalf("the store handed out other ids: %d %d %d", callers["admin"].ID, callers["user"].ID, edge.ID)
			}
			env.store.createErr, env.store.changeErr = tc.storeErr, tc.storeErr

			rec := env.do(t, tc.method, tc.path, env.tokenFor(t, callers[tc.caller]), tc.body)
			if rec.Code != tc.status {
				t.Fatalf("expected %d, got %d (%s)", tc.status, rec.Code, rec.Body.String())
			}
			event, _ := onlyChange(t, auditor, tc.verb, tc.status)
			if event.Username != callers[tc.caller].Username {
				t.Fatalf("the record names %q as the caller", event.Username)
			}
			if (event.ClusterID != 0) != (event.Cluster != "") {
				t.Fatalf("the record names the cluster as %q/%d", event.Cluster, event.ClusterID)
			}
			if event.Name != tc.object {
				t.Fatalf("the record is about %q, want %q", event.Name, tc.object)
			}
		})
	}
}

// Each refusal the custom role has, and the grant that works, leaves one row that
// says what was asked for. A refusal met after the cluster was read names it.
func TestEachCustomRoleAttemptIsRecordedOnce(t *testing.T) {
	env, auditor := newRefusalEnv(t)
	token := env.tokenFor(t, env.store.addUser("admin", "pw", db.RoleAdmin))
	ada := env.store.addUser("ada", "pw", db.RoleUser)
	team := env.store.addGroup("Payments Team")
	nameless := env.store.addGroup("Legacy")
	nameless.K8sName = ""
	agent := env.store.addAgentCluster("edge", db.EnvDev, "agent-token")
	direct := env.store.addCluster("prod-eu", db.EnvProd)

	for _, tc := range []struct {
		name        string
		route       string
		subjectType string
		subjectID   uint
		cluster     *db.Cluster
		verb        string
		status      int
		object      string
		recordedOn  string
	}{
		{"to a user", "assign", "user", ada.ID, agent, verbPermissionAssign, 400, "user #" + itoa(ada.ID), ""},
		{"on a direct cluster", "assign", "group", team.ID, direct, verbPermissionAssign, 409, "group #" + itoa(team.ID), "prod-eu"},
		{"to a group with no Kubernetes name", "assign", "group", nameless.ID, agent, verbPermissionAssign, 409, "group Legacy", "edge"},
		{"to a group on an agent cluster", "assign", "group", team.ID, agent, verbPermissionAssign, 200, "group Payments Team", "edge"},
		{"revoked", "revoke", "group", team.ID, agent, verbPermissionRevoke, 204, "group Payments Team", "edge"},
		{"revoked twice", "revoke", "group", team.ID, agent, verbPermissionRevoke, 404, "group Payments Team", "edge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auditor.reset()
			rec := env.do(t, http.MethodPost, "/api/v1/permissions/"+tc.route, token, map[string]any{
				"subject_type": tc.subjectType, "subject_id": tc.subjectID, "cluster_id": tc.cluster.ID, "k8s_role": "custom",
			})
			if rec.Code != tc.status {
				t.Fatalf("expected %d, got %d (%s)", tc.status, rec.Code, rec.Body.String())
			}
			event, details := onlyChange(t, auditor, tc.verb, tc.status)
			if event.Name != tc.object || event.Cluster != tc.recordedOn || event.Username != "admin" {
				t.Errorf("the record is about %q on %q by %q, want %q on %q by admin",
					event.Name, event.Cluster, event.Username, tc.object, tc.recordedOn)
			}
			expectDetails(t, details, map[string]string{"cluster_id": itoa(tc.cluster.ID)})
			// A revoke that found nothing has no role to name.
			if tc.status != http.StatusNotFound {
				expectDetails(t, details, map[string]string{"role": "custom", "namespaces": "*"})
			}
		})
	}
}

// An application's target on a cluster does not keep the cluster from being
// removed, and adds no row of its own.
func TestDeletingAClusterWithApplicationTargetsIsRecordedOnce(t *testing.T) {
	env := newAppEnv(t)
	env.audit.reset()
	rec := env.do(t, http.MethodDelete, "/api/v1/clusters/"+itoa(env.edge.ID), env.adminToken, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d (%s)", rec.Code, rec.Body.String())
	}
	event, _ := onlyChange(t, env.audit, verbClusterDelete, http.StatusNoContent)
	if event.Name != secretClusterName || event.Cluster != secretClusterName || event.ClusterID != env.edge.ID {
		t.Errorf("the record must name the cluster, got %+v", event)
	}
}

// A request with no session has nobody to put on the row.
func TestAChangeWithNoSessionIsNotRecorded(t *testing.T) {
	env, auditor := newRefusalEnv(t)
	if rec := env.do(t, http.MethodPost, "/api/v1/clusters", "", map[string]string{}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected %d, got %d", http.StatusUnauthorized, rec.Code)
	}
	if events := auditor.all(); len(events) != 0 {
		t.Fatalf("expected no record, got %+v", events)
	}
}

func TestNoCredentialReachesAChangeRecord(t *testing.T) {
	env, auditor := newRefusalEnv(t)
	admin := env.store.addUser("admin", "pw", db.RoleAdmin)
	const planted = "PLANTED"
	direct := func(change func(body map[string]any)) map[string]any {
		body := map[string]any{
			"name": "direct", "environment": "prod", "connection_mode": "direct",
			"api_url":               "https://root:" + planted + "@k8s.example.com",
			"service_account_token": planted + "-token",
			"ca_cert_data":          "",
			"description":           planted + " in free text",
		}
		change(body)
		return body
	}
	post := func(status int, path string, body any) {
		t.Helper()
		if rec := env.do(t, http.MethodPost, path, env.tokenFor(t, admin), body); rec.Code != status {
			t.Fatalf("expected %d, got %d (%s)", status, rec.Code, rec.Body.String())
		}
	}
	const clusters = "/api/v1/clusters"
	post(http.StatusCreated, clusters, direct(func(map[string]any) {}))
	post(http.StatusConflict, clusters, direct(func(map[string]any) {}))
	post(http.StatusBadRequest, clusters, direct(func(b map[string]any) { b["ca_cert_data"] = planted + "-certificate" }))
	post(http.StatusBadRequest, clusters, direct(func(b map[string]any) { b["api_url"] = planted + " not a url" }))
	post(http.StatusBadRequest, clusters, direct(func(b map[string]any) { b["service_account_token"] = []string{planted} }))
	post(http.StatusBadRequest, clusters, direct(func(b map[string]any) { b["service_account_token"] = 8675309 }))
	post(http.StatusBadRequest, clusters, planted)
	post(http.StatusBadRequest, clusters+"?service_account_token="+planted, map[string]string{})
	post(http.StatusCreated, clusters, map[string]string{"name": "agent", "environment": "dev", "connection_mode": "agent"})

	events := auditor.all()
	if len(events) != 9 {
		t.Fatalf("expected a record for each of the 9 attempts, got %d", len(events))
	}
	secrets := []string{planted, "8675309", "k8s.example.com"}
	for _, cluster := range env.store.clusters {
		if cluster.AgentToken != "" {
			secrets = append(secrets, cluster.AgentToken)
		}
	}
	if len(secrets) != 4 {
		t.Fatal("the agent cluster's registration token is not among the secrets looked for")
	}
	for _, event := range events {
		row := strings.Join([]string{event.Path, event.Name, event.Error, event.Resource, event.Cluster, string(event.Diff)}, "\n")
		for _, secret := range secrets {
			if strings.Contains(row, secret) {
				t.Errorf("a record carries %q: %+v", secret, event)
			}
		}
	}
}

// A refused registration's name is whatever was sent. One the database cannot
// store would take the rest of its batch of records with it.
func TestAnAuditNameCanAlwaysBeStored(t *testing.T) {
	for _, name := range []string{"a\x00b", strings.Repeat("é", 200), "x" + strings.Repeat("é", 200)} {
		got := auditName(name)
		if strings.Contains(got, "\x00") || !utf8.ValidString(got) || utf8.RuneCountInString(got) > 253 {
			t.Errorf("%q became %q", name, got)
		}
	}
}

// reset forgets what has been recorded, between the steps of one test.
func (a *recordingAuditor) reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events, a.sources, a.via = nil, nil, nil
}

// Every verb these handlers record can be named by an alarm rule, and fits the
// column it is stored in.
func TestChangeVerbsAreInTheAlarmVocabulary(t *testing.T) {
	for route, verb := range changeVerbs {
		if !slices.Contains(auditVerbVocabulary, verb) {
			t.Errorf("%s (%s) cannot be named by an alarm rule", verb, route)
		}
		if len(verb) > 20 {
			t.Errorf("%s is longer than the 20 characters audit_events.verb holds", verb)
		}
	}
}
