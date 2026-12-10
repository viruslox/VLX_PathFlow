package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSPAHandlerServesIndexAndFallbackRoutes(t *testing.T) {
	h := Handler()

	for _, path := range []string{"/", "/zones", "/teams/team-red"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s expected 200, got %d", path, rec.Code)
		}
		if !strings.Contains(strings.ToLower(rec.Body.String()), "<html") {
			t.Errorf("GET %s expected HTML index fallback, got %q", path, rec.Body.String())
		}
	}

	// Missing static asset with extension returns 404
	miss := httptest.NewRecorder()
	h.ServeHTTP(miss, httptest.NewRequest(http.MethodGet, "/assets/does-not-exist.js", nil))
	if miss.Code != http.StatusNotFound {
		t.Errorf("missing asset expected 404, got %d", miss.Code)
	}
}
