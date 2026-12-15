package apps

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

/* Newer versions (1.212.0): which steps are small, which image is the
 * app's own, and what a registry is asked. */

func TestSmallSteps(t *testing.T) {
	for _, c := range []struct {
		from, to string
		small    bool
	}{
		{"12.1", "12.1.1", true},
		{"12.1.1", "12.1.3", true},
		{"12.1", "12.2", false},     // a minor version: a panel release's
		{"12.1", "13.0", false},     // a major one
		{"12.1.1", "12.1", false},   // older
		{"12.1.1", "12.1.1", false}, // the same
		{"1.43.4", "1.43.5.10300-a0bfb8370", true},
		{"1.43.4", "1.43.4.10052-a0bfb8370", true}, // numerically; Latest leaves out the image installed
		{"10.6.106", "10.6.107-ls123", false},      // not a version tag
		{"12.1", "latest", false},
	} {
		if got := SmallUpdate(c.from, c.to); got != c.small {
			t.Errorf("%s to %s: %v", c.from, c.to, got)
		}
	}
	if ShownVersion("1.43.5.10300-a0bfb8370") != "1.43.5.10300" || ShownVersion("12.1.1") != "12.1.1" {
		t.Error("shown versions")
	}
}

func TestTheAppAsItRuns(t *testing.T) {
	d := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	a := App{ID: "jellyfin", Image: "docker.io/jellyfin/jellyfin", Version: "12.1", Digest: d("a")}
	// At the recipe: the recipe.
	if Effective(a, Installed{Version: "12.1", Ref: a.Ref()}).Ref() != a.Ref() {
		t.Error("at the recipe")
	}
	// Moved on: the recipe at that image.
	on := Installed{Version: "12.1.1", Ref: a.Image + "@" + d("b")}
	if e := Effective(a, on); e.Version != "12.1.1" || e.Digest != d("b") || !Ahead(a, on) {
		t.Errorf("moved on: %+v", e)
	}
	// Behind the recipe, an update waiting: the recipe, to update to.
	if e := Effective(a, Installed{Version: "12.0", Ref: a.Image + "@" + d("c")}); e.Ref() != a.Ref() {
		t.Error("behind: the recipe")
	}
	// Another repository's image is never the app's own.
	if e := Effective(a, Installed{Version: "12.1.1", Ref: "docker.io/evil/jellyfin@" + d("b")}); e.Ref() != a.Ref() {
		t.Error("another repository")
	}
	// A panel release past it: the release, to update to.
	newer := a
	newer.Version, newer.Digest = "12.1.2", d("e")
	if Ahead(newer, on) {
		t.Error("a release past it is no longer behind it")
	}
	if DigestOf(on.Ref) != d("b") || DigestOf("x:1") != "" {
		t.Error("digests")
	}
}

/* A registry as Docker Hub is: a bearer token asked for, tags a page at a
 * time, the digest from a HEAD of the manifest. */
func TestTheRegistryIsAsked(t *testing.T) {
	d := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	var srv *httptest.Server
	var heads int
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			if r.URL.Query().Get("scope") != "repository:jellyfin/jellyfin:pull" {
				http.Error(w, "scope", 400)
				return
			}
			fmt.Fprint(w, `{"token":"tok"}`)
			return
		case r.Header.Get("Authorization") != "Bearer tok":
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="registry.docker.io",scope="repository:jellyfin/jellyfin:pull"`)
			w.WriteHeader(401)
			return
		case r.URL.Path == "/v2/jellyfin/jellyfin/tags/list" && r.URL.Query().Get("last") == "":
			w.Header().Set("Link", `</v2/jellyfin/jellyfin/tags/list?last=12.1&n=1000>; rel="next"`)
			fmt.Fprint(w, `{"tags":["latest","10.11.11","12.0","12.1"]}`)
		case r.URL.Path == "/v2/jellyfin/jellyfin/tags/list":
			fmt.Fprint(w, `{"tags":["12.1.1","12.1.3","12.1.2","12.2","13.0","12.1.4-rc1"]}`)
		case r.URL.Path == "/v2/jellyfin/jellyfin/manifests/12.1.3":
			if r.Method != http.MethodHead || !strings.Contains(r.Header.Get("Accept"), "image.index") {
				http.Error(w, "head the index", 400)
				return
			}
			heads++
			w.Header().Set("Docker-Content-Digest", d("b"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	reg := Registry{Scheme: "http", Host: func(string) string { return host }}
	got, ok, err := reg.Latest(context.Background(), "docker.io/jellyfin/jellyfin", "12.1", d("a"))
	if err != nil || !ok || got.Tag != "12.1.3" || got.Digest != d("b") || heads != 1 {
		t.Fatalf("the newest small step: %+v %v %v (heads %d)", got, ok, err, heads)
	}
	// The newest is what is installed: none.
	if _, ok, err := reg.Latest(context.Background(), "docker.io/jellyfin/jellyfin", "12.1", d("b")); ok || err != nil {
		t.Errorf("the image installed is no update: %v %v", ok, err)
	}
	// Past every small step: none.
	if _, ok, _ := reg.Latest(context.Background(), "docker.io/jellyfin/jellyfin", "13.0", d("z")); ok {
		t.Error("13.0 has no small step here")
	}
}
