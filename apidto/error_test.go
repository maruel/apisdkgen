// Tests for the error response wire format and the server error.

package apidto

import (
	"errors"
	"io/fs"
	"testing"
)

type testCode string

func TestError(t *testing.T) {
	t.Run("Error", func(t *testing.T) {
		e := &Error[testCode]{Status: 404, Code: "NOT_FOUND", Message: "task not found"}
		if got := e.Error(); got != "task not found" {
			t.Errorf("Error() = %q", got)
		}
		e.Cause = fs.ErrNotExist
		if got := e.Error(); got != "task not found: file does not exist" {
			t.Errorf("Error() = %q", got)
		}
		if !errors.Is(e, fs.ErrNotExist) {
			t.Error("errors.Is(e, fs.ErrNotExist) = false")
		}
	})
	t.Run("Response", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			in   Error[testCode]
			want string
		}{
			{"no details", Error[testCode]{Status: 400, Code: "BAD_REQUEST", Message: "bad", Details: map[string]any{}}, `{"error":{"code":"BAD_REQUEST","message":"bad"}}`},
			{"details", Error[testCode]{Status: 404, Code: "NOT_FOUND", Message: "task not found", Details: map[string]any{"id": "t1"}}, `{"error":{"code":"NOT_FOUND","message":"task not found"},"details":{"id":"t1"}}`},
			{"cause", Error[testCode]{Status: 500, Code: "INTERNAL_ERROR", Message: "read", Cause: fs.ErrNotExist}, `{"error":{"code":"INTERNAL_ERROR","message":"read: file does not exist"}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := mustJSON(t, tc.in.Response()); got != tc.want {
					t.Errorf("got %s; want %s", got, tc.want)
				}
			})
		}
	})
}
