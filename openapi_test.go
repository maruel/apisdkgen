// Tests for OpenAPI 3.2 document generation.

package apisdkgen

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/maruel/apisdkgen/apispec"
)

// testOpenAPIState reports an item's lifecycle.
type testOpenAPIState string

const (
	// testOpenAPIStateReady means the item accepts changes.
	testOpenAPIStateReady testOpenAPIState = "ready" //nolint:unused // The generator reads the enum from source.
	testOpenAPIStateDone  testOpenAPIState = "done"  //nolint:unused // The generator reads the enum from source.
)

// testOpenAPIBase holds metadata promoted into each item.
type testOpenAPIBase struct {
	// ID identifies the item.
	ID string `json:"id"`
}

// testOpenAPIItem is one stored item.
type testOpenAPIItem struct {
	testOpenAPIBase

	State   testOpenAPIState  `json:"state"`
	Count   int32             `json:"count"`
	Size    uint64            `json:"size,omitempty"`
	Ratio   float64           `json:"ratio"`
	Tags    []string          `json:"tags"`
	Labels  map[string]string `json:"labels,omitempty"`
	Parent  *testOpenAPIItem  `json:"parent,omitempty"`
	Blob    []byte            `json:"blob,omitempty"`
	Meta    json.RawMessage   `json:"meta,omitzero"`
	Updated time.Time         `json:"updated"`
	// Note is null until set.
	Note     *string          `json:"note"`
	Clear    *[]string        `json:"clear,omitempty"`
	Children testOpenAPIItems `json:"children"`
}

// testOpenAPIItems lists items.
type testOpenAPIItems []testOpenAPIItem

func TestGenerateOpenAPI(t *testing.T) {
	t.Parallel()
	item := reflect.TypeFor[testOpenAPIItem]()
	cfg := apispec.Config[testGeneratedErrorCode]{
		APIDocTitle:     "OpenAPI fixture",
		APIDocIntro:     "Fixture <intro> & details.",
		ErrorDoc:        "Errors carry a code.",
		SDKPackagePaths: map[string]struct{}{item.PkgPath(): {}},
		ExtraSeeds:      []reflect.Type{reflect.TypeFor[testGeneratedErrorResponse]()},
		ErrorModel:      apispec.ClientErrorModel{TypeName: "testGeneratedErrorResponse", TSDetailsExpr: "undefined"},
		ErrorCodes: []apispec.ErrorCodeSpec[testGeneratedErrorCode]{
			{Code: testGeneratedCodeUnknown, Status: 500},
			{Code: testGeneratedCodeBadRequest, Status: 400},
		},
		SpecialTypes: []apispec.SpecialType{
			{Type: reflect.TypeFor[json.RawMessage](), TSType: "unknown", DocType: "JSONValue", TSValidate: "%[1]s", JSONSchema: `{"type": "object", "description": "Free-form <metadata>."}`},
			{Type: reflect.TypeFor[time.Time](), TSType: "string", DocType: "RFC 3339 timestamp", TSValidate: "asString(%[1]s, %[2]q)"},
		},
		ClientScopes: []apispec.ClientScope{{Name: "workspace", PathPrefix: "/workspaces/{ws}", Parameter: "ws"}},
		Routes: []apispec.Route{
			{Name: "listItems", Doc: "listItems returns the workspace's items.", Method: http.MethodGet, Path: "/workspaces/{ws}/items", Category: "Items", Resp: item, IsArray: true, QueryParams: []string{"cursor"}},
			{Name: "putItems", Method: http.MethodPut, Path: "/workspaces/{ws}/items", Category: "Items", Req: reflect.TypeFor[testOpenAPIItems](), Resp: reflect.TypeFor[testOpenAPIItems]()},
			{Name: "getItem", Method: http.MethodGet, Path: "/workspaces/{ws}/item", Query: reflect.TypeFor[testEmbeddedQueryRequest](), Resp: item},
			{Name: "getItem", Method: http.MethodGet, Path: "/item", Resp: item},
			{Name: "tunnel", Method: http.MethodConnect, Path: "/tunnel", Resp: item},
			{Name: "call", Method: http.MethodPost, Req: reflect.TypeFor[testOpenAPIBase](), Resp: item},
			{Name: "watch", Path: "/workspaces/{ws}/events", IsSSE: true, Resp: item, SSEEvents: []apispec.SSEEvent{
				{Name: "base", Handler: "onBase", Resp: reflect.TypeFor[testOpenAPIBase]()},
				{Name: "ping", Handler: "onPing"},
			}},
		},
	}
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		api := NewAPI(dir, "OpenAPISDK", NewVersion("v1", ".", cfg))
		api.Languages = []Language{TypeScript}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		data, err := fs.ReadFile(os.DirFS(dir), "API.v1.openapi.json")
		if err != nil {
			t.Fatal(err)
		}
		assertOpenAPIGolden(t, "API.v1.openapi.json", string(data))
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		t.Run("renamed path parameters", func(t *testing.T) {
			t.Parallel()
			event := reflect.TypeFor[testSDKEvent]()
			cfg := apispec.Config[string]{
				SDKPackagePaths: map[string]struct{}{event.PkgPath(): {}},
				Routes: []apispec.Route{
					{Name: "get", Method: http.MethodGet, Path: "/items/{id}", Resp: event},
					{Name: "remove", Method: http.MethodDelete, Path: "/items/{itemID}", Resp: event},
				},
			}
			api := NewAPI(t.TempDir(), "OpenAPISDK", NewVersion("v1", ".", cfg))
			api.Languages = []Language{TypeScript}
			const want = `version v1: OpenAPI document: routes[1] ("remove"): path /items/{itemID} renames the parameters of /items/{id} in routes[0] ("get"); OpenAPI requires one spelling per path`
			if err := api.Generate(); err == nil || err.Error() != want {
				t.Fatalf("Generate() = %v; want %q", err, want)
			}
		})
		t.Run("duplicate operation", func(t *testing.T) {
			t.Parallel()
			event := reflect.TypeFor[testSDKEvent]()
			cfg := apispec.Config[string]{
				SDKPackagePaths: map[string]struct{}{event.PkgPath(): {}},
				Routes: []apispec.Route{
					{Name: "get", Method: http.MethodGet, Path: "/items/{id}", Resp: event},
					{Name: "events", Path: "/items/{id}", IsSSE: true, Resp: event},
				},
			}
			api := NewAPI(t.TempDir(), "OpenAPISDK", NewVersion("v1", ".", cfg))
			api.Languages = []Language{TypeScript}
			const want = `version v1: OpenAPI document: routes[1] ("events"): GET /items/{id} duplicates routes[0] ("get"); OpenAPI holds one operation per method and path`
			if err := api.Generate(); err == nil || err.Error() != want {
				t.Fatalf("Generate() = %v; want %q", err, want)
			}
		})
	})
}
