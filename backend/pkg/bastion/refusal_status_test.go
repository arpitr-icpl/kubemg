package bastion

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

// listSecrets reads a namespace's Secrets the way kubectl and helm do, through
// client-go, so what is asserted is what a person at the terminal is shown.
func listSecrets(t *testing.T, h *harness, user *db.User, namespace string) error {
	t.Helper()
	client, err := rest.RESTClientFor(&rest.Config{
		Host:        h.server.URL + "/api/v1/clusters/1/proxy",
		APIPath:     "/api",
		BearerToken: h.token(user),
		ContentConfig: rest.ContentConfig{
			GroupVersion:         &schema.GroupVersion{Version: "v1"},
			NegotiatedSerializer: scheme.Codecs.WithoutConversion(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return client.Get().Namespace(namespace).Resource("secrets").Do(context.Background()).Error()
}

// Found on a real cluster: the size refusal was in the body, and helm printed
// `an error on the server ("unknown")`.
func TestAKubectlCallerReadsTheSizeRefusal(t *testing.T) {
	h := newHarness(t)
	h.addCluster(1, "prod-eu", "kmg_valid")
	admin := h.addUser(10, "admin", db.SystemRoleAdmin)
	if _, err := h.dialAgent("kmg_valid", func(Request) Response { return Response{Error: agentResponseTooLarge} }); err != nil {
		t.Fatalf("dial agent: %v", err)
	}
	waitFor(t, func() bool { return h.gateway.Registry().Connected(1) })

	err := listSecrets(t, h, admin, "team-a")
	if err == nil {
		t.Fatal("the read must fail")
	}
	for _, want := range []string{agentResponseTooLarge, "KUBEMG_TUNNEL_MAX_RESPONSE_BYTES"} {
		if strings.Count(err.Error(), want) != 1 {
			t.Errorf("client-go's error names %q %d times, want once: %v", want, strings.Count(err.Error(), want), err)
		}
	}
	if !apierrors.IsInternalError(err) {
		t.Errorf("reason = %q, want the one client-go gave this code before", apierrors.ReasonForError(err))
	}
}

// KubeMG's own refusals take the same path, so the reason reaches the caller
// and the client still knows a 403 for what it is.
func TestAKubectlCallerReadsANamespaceRefusal(t *testing.T) {
	h := newHarness(t)
	h.addCluster(1, "prod-eu", "kmg_valid")
	user := h.addUser(11, "alice", db.SystemRoleUser)
	h.grant(user.ID, 1, db.K8sRoleView, []string{"team-a"})

	err := listSecrets(t, h, user, "team-b")
	if !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), "team-b") {
		t.Fatalf("err = %v, want a Forbidden naming the namespace", err)
	}

	// The console reads `error`, and keeps reading it.
	resp := h.proxyRequest(http.MethodGet, "/api/v1/clusters/1/proxy/api/v1/namespaces/team-b/secrets", h.token(user))
	var body struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.NewDecoder(resp.Body).Decode(&body) != nil || body.Error == "" || body.Error != body.Message {
		t.Fatalf("body = %+v, want the same text as error and message", body)
	}
}
