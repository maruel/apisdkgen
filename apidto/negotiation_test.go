// HTTP fixtures for independent request and success response media type negotiation.

package apidto

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestSetProtobufHeaders(t *testing.T) {
	t.Parallel()
	h := http.Header{"Vary": {"Accept"}}
	SetProtobufHeaders(h, "stats.v2.Snapshot")
	if h.Get("Content-Type") != "application/protobuf" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Protobuf-Message") != "stats.v2.Snapshot" || h.Get("Vary") != "Accept" {
		t.Fatalf("unexpected protobuf headers: %v", h)
	}
}

func TestNegotiate(t *testing.T) {
	t.Parallel()
	const protobuf = "application/protobuf"
	const multipart = "multipart/form-data"
	const profiledJSON = `application/json; profile="a,; ;b"; charset=UTF-8`

	run := func(t *testing.T, f negotiationCase, status int, selected [2]string, vary []string) {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(f.body))
		if f.chunked {
			r.ContentLength = -1
			r.TransferEncoding = []string{"chunked"}
			r.Body = io.NopCloser(strings.NewReader(f.body))
		}
		for _, h := range f.content {
			r.Header.Add("Content-Type", h)
		}
		for _, h := range f.accept {
			r.Header.Add("Accept", h)
		}
		w := httptest.NewRecorder()
		for _, h := range f.vary {
			w.Header().Add("Vary", h)
		}
		mutations := 0
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req, resp, reject := Negotiate(w.Header(), r, f.request, f.response)
			if reject != 0 {
				w.WriteHeader(reject)
				return
			}
			if got := [2]string{req, resp}; got != selected {
				t.Errorf("media types = %q, want %q", got, selected)
			}
			body, err := io.ReadAll(io.LimitReader(r.Body, int64(len(f.body))+1))
			if err != nil || string(body) != f.body {
				t.Fatalf("body = %q, %v, want %q", body, err, f.body)
			}
			if req == MediaTypeJSON && !json.Valid(body) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mutations++
			w.WriteHeader(http.StatusOK)
		}).ServeHTTP(w, r)
		if w.Code != status {
			t.Errorf("status = %d, want %d", w.Code, status)
		}
		if (status == http.StatusOK && mutations != 1) || (status != http.StatusOK && mutations != 0) {
			t.Errorf("mutations = %d for status %d", mutations, status)
		}
		if got := w.Header().Values("Vary"); !slices.Equal(got, vary) {
			t.Errorf("Vary = %q, want %q", got, vary)
		}
	}

	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			negotiationCase

			selected [2]string
			wantVary []string
		}{
			{negotiationCase{name: "legacy JSON defaults", body: "{}",
				request: []string{MediaTypeJSON}, response: []string{MediaTypeJSON}}, [2]string{MediaTypeJSON, MediaTypeJSON}, []string{"Accept"}},
			{negotiationCase{name: "chunked JSON with charset", body: "{}", chunked: true, content: []string{"Application/JSON; charset=utf-8"}, accept: []string{"application/*"},
				request: []string{MediaTypeJSON}, response: []string{MediaTypeJSON}, vary: []string{"Origin", "Accept-Encoding"}}, [2]string{MediaTypeJSON, MediaTypeJSON}, []string{"Origin", "Accept-Encoding", "Accept"}},
			{negotiationCase{name: "empty request parameter slot", body: "{}", content: []string{"application/json; ; charset=UTF-8"},
				request: []string{MediaTypeJSON}}, [2]string{MediaTypeJSON, ""}, nil},
			{negotiationCase{name: "quoted request charset", body: "{}", content: []string{`application/json; charset="\utf-8"`},
				request: []string{"application/json; charset=UTF-8"}}, [2]string{"application/json; charset=UTF-8", ""}, nil},
			{negotiationCase{name: "literal starred parameter", accept: []string{"application/json;profile*0=abc"},
				response: []string{"application/json;profile=abc", "application/json;profile*0=abc"}}, [2]string{"", "application/json;profile*0=abc"}, []string{"Accept"}},
			{negotiationCase{name: "bodyless", content: []string{protobuf},
				request: []string{MediaTypeJSON}, response: []string{MediaTypeJSON}}, [2]string{"", MediaTypeJSON}, []string{"Accept"}},
			{negotiationCase{name: "empty chunked", chunked: true, content: []string{protobuf},
				request: []string{MediaTypeJSON}}, [2]string{}, nil},
			{negotiationCase{name: "skip undeclared formats", body: "data", content: []string{protobuf}, accept: []string{protobuf},
				vary: []string{"Accept-Encoding"}}, [2]string{}, []string{"Accept-Encoding"}},
			{negotiationCase{name: "binary response with JSON request", body: "{}", accept: []string{"application/json; q=0.2", "application/protobuf; q=0.8"},
				request: []string{MediaTypeJSON}, response: []string{MediaTypeJSON, protobuf}}, [2]string{MediaTypeJSON, protobuf}, []string{"Accept"}},
			{negotiationCase{name: "binary request with JSON fallback", body: "data", content: []string{protobuf}, accept: []string{"text/html, application/json;q=0.2"},
				request: []string{MediaTypeJSON, protobuf}, response: []string{MediaTypeJSON}}, [2]string{protobuf, MediaTypeJSON}, []string{"Accept"}},
			{negotiationCase{name: "multipart boundary", body: "data", content: []string{`multipart/form-data; boundary="foo"`},
				request: []string{MediaTypeJSON, multipart}}, [2]string{multipart, ""}, nil},
			{negotiationCase{name: "specificity before quality", accept: []string{"application/*;q=1, application/json;q=0.2, application/protobuf;q=0.3"},
				response: []string{MediaTypeJSON, protobuf}}, [2]string{"", protobuf}, []string{"Accept"}},
			{negotiationCase{name: "server order breaks tie", accept: []string{protobuf, MediaTypeJSON},
				response: []string{MediaTypeJSON, protobuf}}, [2]string{"", MediaTypeJSON}, []string{"Accept"}},
			{negotiationCase{name: "parameterized preference", accept: []string{`application/json; q=0, application/json; ; profile="a,; ;b"; charset=utf-8; q=0.7`},
				response: []string{MediaTypeJSON, profiledJSON}}, [2]string{"", profiledJSON}, []string{"Accept"}},
			{negotiationCase{name: "SSE default", response: []string{MediaTypeSSE}, vary: []string{"origin, aCcEpT"}},
				[2]string{"", MediaTypeSSE}, []string{"origin, aCcEpT"}},
			{negotiationCase{name: "SSE wildcard", accept: []string{"*/*"}, response: []string{MediaTypeSSE}, vary: []string{"*"}},
				[2]string{"", MediaTypeSSE}, []string{"*"}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				run(t, c.negotiationCase, http.StatusOK, c.selected, c.wantVary)
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			negotiationCase

			status   int
			selected [2]string
			wantVary []string
		}{
			{negotiationCase{name: "unsupported request", body: "data", chunked: true, content: []string{protobuf},
				request: []string{MediaTypeJSON}}, http.StatusUnsupportedMediaType, [2]string{}, nil},
			{negotiationCase{name: "repeated content type", body: "{}", content: []string{MediaTypeJSON, protobuf},
				request: []string{MediaTypeJSON}}, http.StatusUnsupportedMediaType, [2]string{}, nil},
			{negotiationCase{name: "explicit empty content type", body: "{}", content: []string{""},
				request: []string{MediaTypeJSON}}, http.StatusUnsupportedMediaType, [2]string{}, nil},
			{negotiationCase{name: "malformed content type parameter", body: "{}", content: []string{"application/json; ; charset"},
				request: []string{MediaTypeJSON}}, http.StatusUnsupportedMediaType, [2]string{}, nil},
			{negotiationCase{name: "unsupported response", body: "{}", accept: []string{protobuf},
				request: []string{MediaTypeJSON}, response: []string{MediaTypeJSON}, vary: []string{"Origin, Accept-Encoding"}}, http.StatusNotAcceptable, [2]string{}, []string{"Origin, Accept-Encoding", "Accept"}},
			{negotiationCase{name: "explicit empty accept", accept: []string{""},
				response: []string{MediaTypeJSON}}, http.StatusNotAcceptable, [2]string{}, []string{"Accept"}},
			{negotiationCase{name: "exact exclusion beats wildcards", accept: []string{"*/*;q=1, application/*;q=0.5", "application/json;q=0"},
				response: []string{MediaTypeJSON}}, http.StatusNotAcceptable, [2]string{}, []string{"Accept"}},
			{negotiationCase{name: "exact exclusion with empty parameter slot", accept: []string{"application/json; ;q=0, */*"},
				response: []string{MediaTypeJSON}}, http.StatusNotAcceptable, [2]string{}, []string{"Accept"}},
			{negotiationCase{name: "starred parameter cannot override quality", accept: []string{"application/json;q*0=1;q=0"},
				response: []string{MediaTypeJSON}}, http.StatusNotAcceptable, [2]string{}, []string{"Accept"}},
			{negotiationCase{name: "quoted charset exclusion", accept: []string{`text/plain; charset="\uTf-8";q=0, */*`},
				response: []string{"text/plain; charset=UTF-8"}}, http.StatusNotAcceptable, [2]string{}, []string{"Accept"}},
			{negotiationCase{name: "unterminated quoted pair", body: "{}", content: []string{`application/json; profile="abc\"`},
				request: []string{MediaTypeJSON}}, http.StatusUnsupportedMediaType, [2]string{}, nil},
			{negotiationCase{name: "duplicate parameter", body: "{}", content: []string{"application/json; profile=A; PROFILE=B"},
				request: []string{MediaTypeJSON}}, http.StatusUnsupportedMediaType, [2]string{}, nil},
			{negotiationCase{name: "invalid token", body: "{}", content: []string{"application/json;profile=a/b"},
				request: []string{MediaTypeJSON}}, http.StatusUnsupportedMediaType, [2]string{}, nil},
			{negotiationCase{name: "invalid quoted control", body: "{}", content: []string{"application/json;profile=\"a\x7fb\""},
				request: []string{MediaTypeJSON}}, http.StatusUnsupportedMediaType, [2]string{}, nil},
			{negotiationCase{name: "malformed accept parameter", accept: []string{"application/json; ;charset"},
				response: []string{MediaTypeJSON}}, http.StatusNotAcceptable, [2]string{}, []string{"Accept"}},
			{negotiationCase{name: "malformed quality", accept: []string{"application/json;q=1.1"},
				response: []string{MediaTypeJSON}}, http.StatusNotAcceptable, [2]string{}, []string{"Accept"}},
			{negotiationCase{name: "SSE must be acceptable", accept: []string{MediaTypeJSON},
				response: []string{MediaTypeSSE}}, http.StatusNotAcceptable, [2]string{}, []string{"Accept"}},
			{negotiationCase{name: "malformed JSON reaches decoder", body: "{", request: []string{MediaTypeJSON}, response: []string{MediaTypeJSON}},
				http.StatusBadRequest, [2]string{MediaTypeJSON, MediaTypeJSON}, []string{"Accept"}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				run(t, c.negotiationCase, c.status, c.selected, c.wantVary)
			})
		}
	})
}

type negotiationCase struct {
	name     string
	body     string
	chunked  bool
	content  []string
	accept   []string
	request  []string
	response []string
	vary     []string
}
