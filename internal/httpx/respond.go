// Package httpx holds the HTTP plumbing shared by the API tier: JSON
// responses, request context, and the middleware chain.
package httpx

import (
	"encoding/json"
	"log"
	"net/http"
)

// Problem is the single error shape the API returns. Messages are written for
// the person reading them in the UI, not for a log grep.
type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

type errEnvelope struct {
	Error Problem `json:"error"`
}

// JSON writes a value with the given status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("httpx: encode response: %v", err)
	}
}

// Fail writes a Problem.
func Fail(w http.ResponseWriter, status int, code, message string) {
	JSON(w, status, errEnvelope{Problem{Code: code, Message: message}})
}

// FailHint writes a Problem with a suggested next step.
func FailHint(w http.ResponseWriter, status int, code, message, hint string) {
	JSON(w, status, errEnvelope{Problem{Code: code, Message: message, Hint: hint}})
}

// DecodeJSON reads a request body into v, rejecting unknown fields and
// oversized bodies.
func DecodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		Fail(w, http.StatusBadRequest, "bad_request", "The request body could not be read: "+err.Error())
		return false
	}
	return true
}
