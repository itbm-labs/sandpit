package frontend

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlaceholder(t *testing.T) {
	if Built() {
		t.Skip("the front end is built")
	}
	rec := httptest.NewRecorder()
	PlaceholderHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sandboxes", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "make desktop-frontend") {
		t.Fatalf("placeholder = %d %q", rec.Code, body)
	}
	if strings.Contains(strings.ToLower(body), "<script") {
		t.Fatal("the placeholder has a script")
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q", ct)
	}
}
