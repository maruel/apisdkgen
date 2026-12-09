// Tests for the error response wire format and the server error.

package apidto

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

type testCode string

func TestError(t *testing.T) {
	t.Parallel()
	t.Run("Error", func(t *testing.T) {
		t.Parallel()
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
		t.Parallel()
		for _, tc := range []struct {
			name      string
			in        Error[testCode]
			requestID string
			want      string
		}{
			{"no details", Error[testCode]{Status: 400, Code: "BAD_REQUEST", Message: "bad", Details: map[string]any{}}, "", `{"error":{"code":"BAD_REQUEST","message":"bad"}}`},
			{"details", Error[testCode]{Status: 404, Code: "NOT_FOUND", Message: "task not found", Details: map[string]any{"id": "t1"}}, "", `{"error":{"code":"NOT_FOUND","message":"task not found"},"details":{"id":"t1"}}`},
			// The cause stays in the server log.
			{"cause", Error[testCode]{Status: 500, Code: "INTERNAL_ERROR", Message: "read", Cause: fs.ErrNotExist}, "r1", `{"error":{"code":"INTERNAL_ERROR","message":"read","request_id":"r1"}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if got := mustJSON(t, tc.in.Response(tc.requestID)); got != tc.want {
					t.Errorf("got %s; want %s", got, tc.want)
				}
			})
		}
	})
}

func TestRequestIDHandler(t *testing.T) {
	t.Parallel()
	// serve returns the ID that the handler read and checks that the response
	// echoes it.
	serve := func(t *testing.T, sent []string) string {
		var got string
		h := RequestIDHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = r.Header.Get("X-Request-ID")
		}))
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		for _, v := range sent {
			r.Header.Add("X-Request-ID", v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if len(sent) != 0 && r.Header.Values("X-Request-ID")[0] != sent[0] {
			t.Errorf("the handler modified the request header: %q", r.Header.Values("X-Request-ID"))
		}
		if echo := w.Header().Get("X-Request-ID"); echo != got {
			t.Errorf("handler read %q, echoed %q", got, echo)
		}
		return got
	}
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, id := range []string{"a", "Zz09-._~", "0b3c6f0e-7a1d-4c8e-9f2b-5d6e7f8a9b0c", "q+/Zx9w=", "q-_Zx9w", `!"#$%&'()*,:;<>?@[\]^{|}`, strings.Repeat("x", 64)} {
			t.Run(id, func(t *testing.T) {
				t.Parallel()
				if got := serve(t, []string{id}); got != id {
					t.Errorf("handler read %q; want %q", got, id)
				}
			})
		}
	})
	t.Run("replaced", func(t *testing.T) {
		t.Parallel()
		random := regexp.MustCompile(`^[A-Z2-7]{26}$`)
		for _, tc := range []struct {
			name string
			sent []string
		}{
			{"missing", nil},
			{"empty", []string{""}},
			{"too long", []string{strings.Repeat("x", 65)}},
			{"space", []string{"a b"}},
			{"log injection", []string{"a\nlevel=ERROR"}},
			{"tab", []string{"a\tb"}},
			{"DEL", []string{"a\x7f"}},
			{"non-ASCII", []string{"é"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if got := serve(t, tc.sent); !random.MatchString(got) {
					t.Errorf("handler read %q; want a new random ID", got)
				}
			})
		}
		if a, b := serve(t, nil), serve(t, nil); a == b {
			t.Errorf("two requests got the same ID %q", a)
		}
	})
}
