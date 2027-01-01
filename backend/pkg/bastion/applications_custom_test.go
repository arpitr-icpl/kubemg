package bastion

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

// Dana has Logs only on "shop" and a custom grant on its namespace. The cluster
// here binds her team to nothing, or to whatever teamMay says.
func newCustomAppHarness(t *testing.T, teamMay func(path string) bool) (*appHarness, func() []string) {
	t.Helper()
	h := newAppHarness(t, db.ApplicationLevelLogs)
	var mu sync.Mutex
	asked := []string{}
	h.answer = func(request Request) (Response, bool) {
		// A custom member is asserted with no role group. The application path
		// reads as a viewer, and finds owners as cluster-admin.
		if !slices.Equal(request.Header["Impersonate-Group"], []string{GroupAllUsers}) {
			return Response{}, false
		}
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, request.Method+" "+request.Path)
		return Response{Status: http.StatusForbidden, Body: []byte(`{"kind":"Status","code":403}`)},
			!teamMay(request.Path)
	}
	h.grant(9, 7, db.K8sRoleCustom, []string{"data"})
	return h, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}
}

func TestACustomGrantDoesNotTakeAwayAnApplication(t *testing.T) {
	h, asked := newCustomAppHarness(t, func(string) bool { return false })
	status, body := h.ask(t, http.MethodGet, podsPath+"?limit=500", "application/json")
	if status != http.StatusOK || !slices.Equal(podNames(t, body), shopPods) {
		t.Fatalf("got %d %s", status, body)
	}
	if got := asked(); len(got) != 1 || got[0] != "GET "+podsPath+"?limit=1" {
		t.Fatalf("the team was asked %v", got)
	}
	if status, body = h.ask(t, http.MethodGet, podsPath+"/shop-web-1-a/log", "*/*"); status != http.StatusOK ||
		body != "a line from shop-web-1-a\n" {
		t.Fatalf("the log: %d %s", status, body)
	}
}

func TestACustomTeamsOwnAccessIsAnsweredWhole(t *testing.T) {
	h, _ := newCustomAppHarness(t, func(string) bool { return true })
	_, body := h.ask(t, http.MethodGet, podsPath, "application/json")
	if len(podNames(t, body)) != 6 {
		t.Fatalf("what the team may list was narrowed: %s", body)
	}
}

func TestACustomGrantsWritesStayOnTheOrdinaryPath(t *testing.T) {
	h, asked := newCustomAppHarness(t, func(string) bool { return false })
	status, body := h.ask(t, http.MethodDelete, podsPath+"/shop-web-1-a", "application/json")
	if status != http.StatusForbidden || strings.Contains(body, "only reads") {
		t.Fatalf("got %d %s", status, body)
	}
	if got := asked(); len(got) != 1 || got[0] != "DELETE "+podsPath+"/shop-web-1-a" {
		t.Fatalf("the team was asked %v", got)
	}
}
