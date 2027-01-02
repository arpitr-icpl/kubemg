package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReadyIsNotHealth(t *testing.T) {
	ready := false
	router := NewRouter(Options{Ready: func() bool { return ready }})
	get := func(path string) int {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code
	}
	if got := get("/ready"); got != http.StatusServiceUnavailable {
		t.Fatalf("not ready = %d", got)
	}
	if got := get("/health"); got != http.StatusOK {
		t.Fatalf("a replica that is not ready must not be restarted: %d", got)
	}
	ready = true
	if got := get("/ready"); got != http.StatusOK {
		t.Fatalf("ready = %d", got)
	}
}
