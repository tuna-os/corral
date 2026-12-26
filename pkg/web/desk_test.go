package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The page for people is the same app, so it has the theme of the server and the
// same check of who asks.
func TestDeskPageIsTheApp(t *testing.T) {
	mux, err := routes(false)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	if desk := get("/desk"); desk != get("/") || !strings.Contains(desk, `src="app.js"`) {
		t.Error("/desk is not the same page as /")
	}
}
