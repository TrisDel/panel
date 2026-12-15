package main

import (
	"net"
	"net/http"
	"strings"
)

/* Answering on port 80 to say the panel is somewhere else.
 *
 * Somebody typing the machine's address into a browser gets http, because that
 * is what a browser assumes. Without anything listening they get a connection
 * refused and no idea the panel is running; with this they get sent to the
 * https address and never notice the difference.
 *
 * It is deliberately not the panel. This listener serves exactly one response
 * -- a redirect -- and reaches no session, no database and no broker. A plain
 * HTTP port on a machine like this is the one place an attacker on the network
 * can read everything sent to it, so nothing is sent to it: not a cookie, not a
 * form, not an error message with anything in it.
 *
 * That is also why it does not simply proxy or serve the same handler over
 * http. A panel that answers usefully on port 80 is a panel whose session
 * cookie somebody can lift off the wire.
 */

// redirectHandler sends every request to the same path on https.
func redirectHandler(httpsPort string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if host == "" {
			// A request with no Host cannot be redirected anywhere sensible,
			// and guessing an address to send a browser to is how an open
			// redirect starts.
			http.Error(w, "no host", http.StatusBadRequest)
			return
		}
		// The port the browser used is not the port to send it back to.
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		// A bracketed literal for IPv6, which SplitHostPort strips.
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			host = "[" + host + "]"
		}
		if httpsPort != "" && httpsPort != "443" {
			host = net.JoinHostPort(strings.Trim(host, "[]"), httpsPort)
		}

		target := "https://" + host + r.URL.RequestURI()

		/* 308 rather than 301.
		 *
		 * A 301 lets a browser turn a POST into a GET, so a form submitted to
		 * the wrong scheme would arrive at the right one with its body thrown
		 * away -- and the person would see a page that looks like their change
		 * did nothing. 308 keeps the method and the body. Nothing should ever
		 * POST here, but "should never happen" is not a reason to handle it
		 * wrongly.
		 *
		 * Not cached: 301 is remembered by browsers more or less for ever,
		 * which is a nuisance on a machine whose ports somebody may change.
		 */
		w.Header().Set("Cache-Control", "no-store")
		/* The header and nothing else.
		 *
		 * http.Redirect writes a small HTML body naming the target, which is
		 * only ever the path the client just sent -- so it leaks nothing. But
		 * a plain HTTP listener that sends a body is one somebody will later
		 * make helpful, and the whole point of this one is that it has nothing
		 * to say. Location and a status is the entire protocol.
		 */
		w.Header().Set("Location", target)
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusPermanentRedirect)
	})
}

// httpsPortOf picks the port to send browsers to, from the addresses the panel
// is actually serving on.
//
// Taken from the configuration rather than assumed to be 443, because a panel
// on 8443 that redirects to 443 sends people somewhere nothing is listening.
func httpsPortOf(addrs []string) string {
	for _, a := range addrs {
		if _, port, err := net.SplitHostPort(a); err == nil && port != "" {
			return port
		}
	}
	return "443"
}

/* withHere answers /here/<token> on port 80 too (1.197.0, decision 391):
 * a phone scanning the Network page's code to say which device it is,
 * without a certificate it would have to be told to trust. It is still
 * not the panel: the answer is a few fixed sentences, no session is read
 * or set, and the token -- one use, ten minutes -- can at most say which
 * device opened it. Everything else is the redirect. */
/* withSpeed adds the Wi-Fi speed test's plain-HTTP side (1.222.0;
 * internal/api/speedtest.go): /speedtest/, its window and its bytes, each
 * asked with a ticket the HTTPS page gave. Everything else as before. */
func withSpeed(next, speed http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/speedtest/") && len(r.URL.Path) <= 40 {
			speed.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func withHere(redirect, here http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/here/") && len(r.URL.Path) <= len("/here/")+64 &&
			!strings.Contains(strings.TrimPrefix(r.URL.Path, "/here/"), "/") {
			here.ServeHTTP(w, r)
			return
		}
		redirect.ServeHTTP(w, r)
	})
}
