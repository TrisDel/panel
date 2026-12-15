package main

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

/* Who is using the shares (1.168.0): asked of the module itself, it says
 * no to a request without nas.access -- the core asks for that first, and
 * the module does not rely on it -- and with no broker, nobody. */
func TestWhoIsOnTheSharesAsksForAccess(t *testing.T) {
	h := routes(log.New(io.Discard, "", 0), nil)
	for _, c := range []struct {
		grants string
		code   int
		body   string
	}{
		{"", http.StatusForbidden, "forbidden"},
		{"nas.manage", http.StatusForbidden, "forbidden"},
		{"nas.access", http.StatusOK, `{"sessions":[]}`},
		{"nas.**", http.StatusOK, `{"sessions":[]}`},
	} {
		r := httptest.NewRequest("GET", "/sessions", nil)
		r.Header.Set("X-Panel-Grants", c.grants)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.body) {
			t.Errorf("%q: %d %s", c.grants, w.Code, w.Body.String())
		}
	}
}
