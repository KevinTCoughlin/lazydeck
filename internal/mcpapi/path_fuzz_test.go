package mcpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func FuzzDeviceRoute(f *testing.F) {
	for _, id := range []string{".", "..", "a//b", "../deck", "%2e", "deck ?#", "🎮"} {
		f.Add(id)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/devices/{id}/status", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.PathValue("id")))
	})
	f.Fuzz(func(t *testing.T, id string) {
		if id == "" {
			return
		}
		r := httptest.NewRequest(http.MethodGet, "/v1/devices/"+escapeID(id)+"/status", nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		// ServeMux reserves a decoded slash for the end of a subtree.
		if id == "/" {
			if w.Code != http.StatusNotFound {
				t.Fatalf("slash routed to %d", w.Code)
			}
			return
		}
		if w.Code != http.StatusOK || w.Body.String() != id {
			t.Fatalf("device %q routed to %d %q", id, w.Code, w.Body.String())
		}
	})
}
