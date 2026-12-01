// REST API error format, the server error that produces it, and the request ID middleware.

package apidto

import (
	"crypto/rand"
	"fmt"
	"net/http"
)

// maxRequestIDLen bounds a request ID that a client sends. 64 bytes hold a
// UUID, a trace ID, or the base64 of 48 bytes.
const maxRequestIDLen = 64

// ErrorResponse is the JSON body of an API error response.
type ErrorResponse[C ~string] struct {
	// Error identifies the failure.
	Error ErrorDetails[C] `json:"error"`
	// Details holds optional context of the failure.
	Details map[string]any `json:"details,omitempty"`
}

// ErrorDetails holds the code, message, and request ID of an API error.
type ErrorDetails[C ~string] struct {
	// Code is the machine-readable error identifier.
	Code C `json:"code"`
	// Message is the client-facing error message. It never holds the cause.
	Message string `json:"message"`
	// RequestID is the ID of the failed request, which the server logs with
	// the cause.
	RequestID string `json:"request_id,omitempty"`
}

// Error is an API error that a server handler returns.
type Error[C ~string] struct {
	// Status is the HTTP status code.
	Status int
	// Code is the machine-readable error code.
	Code C
	// Message is the client-facing error message.
	Message string
	// Details holds optional context for the client.
	Details map[string]any
	// Cause is the optional underlying error. It is for server logs only.
	Cause error
}

// Error returns the message, followed by the cause when there is one. Log it
// with the request ID; never send it to the client.
func (e *Error[C]) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Cause)
	}
	return e.Message
}

// Unwrap returns the cause.
func (e *Error[C]) Unwrap() error {
	return e.Cause
}

// Response returns the JSON body that reports e for the request with ID
// requestID, usually r.Header.Get("X-Request-ID") behind [RequestIDHandler].
// Its message is e.Message, without the cause. It shares the Details map of e.
func (e *Error[C]) Response(requestID string) ErrorResponse[C] {
	return ErrorResponse[C]{Error: ErrorDetails[C]{Code: e.Code, Message: e.Message, RequestID: requestID}, Details: e.Details}
}

// RequestIDHandler returns a handler that gives each request one X-Request-ID
// and echoes it in the response header before it calls h.
//
// Generated clients send a new ID on each JSON call; Kotlin and Swift clients
// also send one on each SSE connection, which a browser EventSource cannot.
// The handler keeps the ID the client sent when it is 1 to 64 bytes of
// printable ASCII without space, such as a UUID or standard or URL-safe
// base64. Otherwise it replaces the request header with a new random ID.
// Handlers and access logs after it read the ID with
// r.Header.Get("X-Request-ID"). The bound keeps a client from writing control
// characters or large text into the server logs.
func RequestIDHandler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !validRequestID(id) {
			// A handler must not modify the request it receives.
			id = rand.Text()
			r = r.Clone(r.Context())
			r.Header.Set("X-Request-ID", id)
		}
		w.Header().Set("X-Request-ID", id)
		h.ServeHTTP(w, r)
	})
}

// validRequestID reports whether a client-sent request ID is safe to log.
func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for _, c := range []byte(id) {
		if c <= ' ' || c > '~' {
			return false
		}
	}
	return true
}
