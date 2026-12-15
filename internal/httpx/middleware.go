package httpx

import (
	"log"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"panel/internal/secret"
)

// Middleware is the standard wrapper shape.
type Middleware func(http.Handler) http.Handler

// Chain applies middleware so that the first listed is the outermost.
func Chain(h http.Handler, mw ...Middleware) http.Handler {
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}

// TagRequests gives every request an id so an audit row, a log line and a
// broker record can be correlated after the fact.
func TagRequests() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := secret.Token(8)
			if err != nil {
				id = "unknown"
			}
			w.Header().Set("X-Request-Id", id)
			next.ServeHTTP(w, r.WithContext(WithRequestID(r.Context(), id)))
		})
	}
}

// Recover turns a panic into a 500 instead of a dropped connection, and keeps
// the stack out of the response.
func Recover(logger *log.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					logger.Printf("PANIC %s %s [%s]: %v\n%s",
						r.Method, r.URL.Path, RequestID(r.Context()), rec, debug.Stack())
					Fail(w, http.StatusInternalServerError, "internal",
						"Something went wrong handling that request. The failure has been logged.")
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// SecurityHeaders sets a policy that suits the panel exactly: everything is
// same-origin, including the module UI bundles, and nothing is inline.
func SecurityHeaders(devMode bool) Middleware {
	csp := strings.Join([]string{
		"default-src 'self'",
		"script-src 'self'",
		"style-src 'self'",
		"img-src 'self' data:",
		"font-src 'self'",
		"connect-src 'self'",
		"form-action 'self'",
		"frame-ancestors 'none'",
		"base-uri 'none'",
		"object-src 'none'",
	}, "; ")

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Security-Policy", csp)
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Permissions-Policy", "geolocation=(), camera=(), microphone=(), interest-cohort=()")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			h.Set("Cross-Origin-Resource-Policy", "same-origin")
			if !devMode {
				h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			next.ServeHTTP(w, r)
		})
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += n
	return n, err
}

// Flush forwards to the underlying writer so SSE keeps working through the
// logging wrapper.
func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// AccessLog records one line per request. Bodies are never logged.
func AccessLog(logger *log.Logger, proxies *TrustedProxies) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := &statusWriter{ResponseWriter: w}
			next.ServeHTTP(sw, r)
			if sw.status == 0 {
				sw.status = http.StatusOK
			}
			logger.Printf("%s %s %s %d %dB %s [%s]",
				proxies.ClientIP(r), r.Method, r.URL.Path,
				sw.status, sw.bytes, time.Since(start).Round(time.Millisecond),
				RequestID(r.Context()))
		})
	}
}

// StripActorHeaders removes the headers the core uses to tell a module who is
// calling, so a browser can never set them itself.
func StripActorHeaders() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for h := range r.Header {
				if strings.HasPrefix(strings.ToLower(h), "x-panel-") {
					r.Header.Del(h)
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
