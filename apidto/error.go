// REST API error format and the server error that produces it.

package apidto

import "fmt"

// ErrorResponse is the JSON body of an API error response.
type ErrorResponse[C ~string] struct {
	// Error identifies the failure.
	Error ErrorDetails[C] `json:"error"`
	// Details holds optional context of the failure.
	Details map[string]any `json:"details,omitempty"`
}

// ErrorDetails holds the code and message of an API error.
type ErrorDetails[C ~string] struct {
	// Code is the machine-readable error identifier.
	Code C `json:"code"`
	// Message is the human-readable error message.
	Message string `json:"message"`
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
	// Cause is the optional underlying error.
	Cause error
}

// Error returns the message, followed by the cause when there is one.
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

// Response returns the JSON body that reports e. Its message is [Error.Error],
// so it includes the text of the cause. It shares the Details map of e.
func (e *Error[C]) Response() ErrorResponse[C] {
	return ErrorResponse[C]{Error: ErrorDetails[C]{Code: e.Code, Message: e.Error()}, Details: e.Details}
}
