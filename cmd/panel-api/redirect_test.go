package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func redirectTo(t *testing.T, port, host, target string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	redirectHandler(port).ServeHTTP(rec, req)
	return rec.Result()
}

func TestRedirectsToHTTPS(t *testing.T) {
	res := redirectTo(t, "443", "panel.example", "/m/net")
	if got := res.Header.Get("Location"); got != "https://panel.example/m/net" {
		t.Errorf("Location = %q", got)
	}
}

// The path and query travel, so a link somebody was sent arrives where it meant
// to rather than at the front page.
func TestThePathAndQuerySurvive(t *testing.T) {
	res := redirectTo(t, "443", "panel.example", "/audit?since=yesterday&n=50")
	want := "https://panel.example/audit?since=yesterday&n=50"
	if got := res.Header.Get("Location"); got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}
}

/* 308, not 301.
 *
 * A 301 lets a browser turn a POST into a GET, so a form would arrive at the
 * right scheme with its body discarded and the person would see a page saying
 * their change did nothing. 308 keeps the method and the body.
 */
func TestTheMethodIsKept(t *testing.T) {
	res := redirectTo(t, "443", "panel.example", "/api/session")
	if res.StatusCode != http.StatusPermanentRedirect {
		t.Errorf("status = %d, want 308", res.StatusCode)
	}
}

// Not remembered: a 301 is cached by browsers more or less for ever, which is a
// nuisance on a machine whose ports somebody may change.
func TestTheRedirectIsNotCached(t *testing.T) {
	res := redirectTo(t, "443", "panel.example", "/")
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", res.Header.Get("Cache-Control"))
	}
}

// The port the browser used is not the port to send it back to.
func TestThePortOfTheRequestIsDropped(t *testing.T) {
	res := redirectTo(t, "443", "panel.example:80", "/")
	if got := res.Header.Get("Location"); got != "https://panel.example/" {
		t.Errorf("Location = %q; the incoming port must not travel", got)
	}
}

// A panel on 8443 that redirects to 443 sends people where nothing is
// listening, so the port comes from what is actually being served.
func TestANonStandardPortIsNamed(t *testing.T) {
	res := redirectTo(t, "8443", "panel.example:80", "/")
	if got := res.Header.Get("Location"); got != "https://panel.example:8443/" {
		t.Errorf("Location = %q", got)
	}
}

func TestIPv6KeepsItsBrackets(t *testing.T) {
	res := redirectTo(t, "443", "[2001:db8::1]:80", "/")
	if got := res.Header.Get("Location"); got != "https://[2001:db8::1]/" {
		t.Errorf("Location = %q", got)
	}
	res = redirectTo(t, "8443", "[2001:db8::1]:80", "/")
	if got := res.Header.Get("Location"); got != "https://[2001:db8::1]:8443/" {
		t.Errorf("Location = %q", got)
	}
}

/* A request with no Host is refused rather than sent somewhere invented.
 *
 * Choosing an address to send a browser to, when the request did not name one,
 * is how an open redirect starts.
 */
func TestNoHostIsRefused(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = ""
	rec := httptest.NewRecorder()
	redirectHandler("443").ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
	if rec.Header().Get("Location") != "" {
		t.Error("it redirected anyway")
	}
}

/* Nothing but the redirect.
 *
 * Plain HTTP is where somebody on the network reads what is sent, so this
 * listener must never carry a session, a form or a message with anything in it.
 * The body is checked because a handler that grows a helpful error is a handler
 * that has started leaking.
 */
func TestNothingIsSentOverPlainHTTP(t *testing.T) {
	res := redirectTo(t, "443", "panel.example", "/api/session")
	if len(res.Cookies()) != 0 {
		t.Errorf("it set %d cookie(s)", len(res.Cookies()))
	}
	buf := make([]byte, 512)
	n, _ := res.Body.Read(buf)
	body := strings.ToLower(string(buf[:n]))
	for _, leak := range []string{"session", "token", "password", "csrf"} {
		if strings.Contains(body, leak) {
			t.Errorf("the body mentions %q: %q", leak, body)
		}
	}
}

// The port to send browsers to is read from what the panel serves, not assumed.
func TestTheHTTPSPortComesFromTheConfiguration(t *testing.T) {
	if got := httpsPortOf([]string{"0.0.0.0:8443"}); got != "8443" {
		t.Errorf("got %q", got)
	}
	if got := httpsPortOf([]string{"127.0.0.1:443"}); got != "443" {
		t.Errorf("got %q", got)
	}
	if got := httpsPortOf(nil); got != "443" {
		t.Errorf("with nothing configured got %q, want the default", got)
	}
}

// The speed test's plain side (1.222.0) answers on the redirect's port; everything else is still sent to https.
func TestTheSpeedTestAnswersBesideTheRedirect(t *testing.T) {
	speed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("speed")) })
	h := withSpeed(redirectHandler("443"), speed)
	for path, want := range map[string]int{"/speedtest/down?t=x": 200, "/speedtest/": 200, "/": http.StatusMovedPermanently, "/speedtestx": http.StatusMovedPermanently} {
		req := httptest.NewRequest("GET", "http://panel.local"+path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want && !(want == http.StatusMovedPermanently && rec.Code >= 300 && rec.Code < 400) {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

/* Port 80 and a paused device (1.229.0): /more is the page; somebody
 * else's site -- what the firewall turned here -- is sent to it, by the
 * address the request came in on; this machine's own names keep the
 * redirect to https. */
func TestPort80SendsAPausedDevicesWebToThePage(t *testing.T) {
	more := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "the page") })
	h := withMore(redirectHandler("443"), more, "rpi")
	try := func(method, target, local string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey,
			&net.TCPAddr{IP: net.ParseIP(local), Port: 80}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, m := range []string{"GET", "POST"} {
		if rec := try(m, "http://192.168.10.1/more", "192.168.10.1"); rec.Body.String() != "the page" {
			t.Errorf("%s /more: %d %q", m, rec.Code, rec.Body.String())
		}
	}
	for _, target := range []string{
		"http://captive.apple.com/hotspot-detect.html",
		"http://connectivitycheck.gstatic.com/generate_204",
		"http://www.msftconnecttest.com/connecttest.txt",
		"http://203.0.113.9/",
	} {
		rec := try("GET", target, "192.168.10.1")
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "http://192.168.10.1/more" {
			t.Errorf("%s: %d %q", target, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := try("GET", "http://example.org/", "fd00::1"); rec.Header().Get("Location") != "http://[fd00::1]/more" {
		t.Errorf("over IPv6: %q", rec.Header().Get("Location"))
	}
	for _, target := range []string{
		"http://192.168.10.1/", "http://panel/", "http://panel.home.arpa/", "http://rpi.home.arpa/x",
		"http://rpi/", "http://localhost/", "http://PANEL.HOME.ARPA./",
	} {
		rec := try("GET", target, "192.168.10.1")
		if rec.Code != http.StatusPermanentRedirect || !strings.HasPrefix(rec.Header().Get("Location"), "https://") {
			t.Errorf("%s: %d %q, not the redirect to https", target, rec.Code, rec.Header().Get("Location"))
		}
	}
}
