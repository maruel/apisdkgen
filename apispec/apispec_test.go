// Tests for API and storage specification validation.

package apispec

import (
	"reflect"
	"testing"

	"github.com/maruel/apisdkgen/apidto"
)

type testResponse struct{}

type testCustom struct{}

type testName string

func TestConfig(t *testing.T) {
	t.Parallel()
	t.Run("Validate", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name string
				cfg  Config[string]
			}{
				{"empty specification", Config[string]{}},
				{"output rules are deferred", Config[string]{KotlinPackage: "invalid..package", Routes: []Route{{Name: "events", IsSSE: true, Path: "/{onReady}", Resp: reflect.TypeFor[testResponse](), SSEEvents: []SSEEvent{{Name: "ready", Handler: "onReady"}, {Name: "failed", Handler: "onError"}}}}}},
				{"scoped method names are output dependent", Config[string]{ClientScopes: []ClientScope{{Name: "ws", PathPrefix: "/ws/{id}", Parameter: "id"}}, Routes: []Route{{Name: "get", Method: "GET", Path: "/event", Resp: reflect.TypeFor[testResponse]()}, {Name: "get", Method: "GET", Path: "/ws/{id}", Resp: reflect.TypeFor[testResponse]()}}}},
				{"special type with source and schema", Config[string]{SpecialTypes: []SpecialType{{Type: reflect.TypeFor[testCustom](), TSType: "testCustom", TSSource: "export type testCustom = string", TSValidator: "check", TSValidate: "check(%[1]s)", JSONSchema: `{"type": "string"}`}}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					if err := tc.cfg.Validate(); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			special := func(change func(*SpecialType)) func(*Config[string]) {
				return func(c *Config[string]) {
					s := SpecialType{Type: reflect.TypeFor[testCustom](), TSType: "testCustom", TSSource: "export type testCustom = string"}
					change(&s)
					c.SpecialTypes = []SpecialType{s}
				}
			}
			for _, tc := range []struct {
				name   string
				change func(*Config[string])
				want   string
			}{
				{"unregistered protobuf response", func(c *Config[string]) {
					c.Routes = []Route{{Name: "read", Method: "GET", Resp: reflect.TypeFor[testResponse](), ProtobufResponse: true}}
				}, `routes[0] ("read"): protobuf response must be in ProtobufRoots`},
				{"nil seed", func(c *Config[string]) { c.ExtraSeeds = []reflect.Type{nil} }, `ExtraSeeds[0]: type must not be nil`},
				{"legacy and string", func(c *Config[string]) {
					c.SpecialTypes = []SpecialType{{Type: reflect.TypeFor[testCustom]()}}
					c.StringTypes = []TypeSchema{{Type: reflect.TypeFor[testCustom]()}}
				}, "StringTypes[0]: duplicate type apispec.testCustom"},
				{"string and opaque JSON", func(c *Config[string]) {
					c.StringTypes = []TypeSchema{{Type: reflect.TypeFor[testCustom]()}}
					c.JSONValues = []JSONValue{{Type: reflect.TypeFor[testCustom]()}}
				}, "JSONValues[0]: duplicate type apispec.testCustom"},
				{"missing source", func(c *Config[string]) {
					c.ClientSources = []ClientSource{{Type: reflect.TypeFor[testCustom]()}}
				}, "ClientSources[0]: at least one source is required"},
				{"nil special type", func(c *Config[string]) { c.SpecialTypes = []SpecialType{{}} }, `SpecialTypes[0]: type must not be nil`},
				{"duplicate special type", func(c *Config[string]) {
					c.SpecialTypes = []SpecialType{{Type: reflect.TypeFor[testCustom]()}, {Type: reflect.TypeFor[testCustom]()}}
				}, `SpecialTypes[1]: duplicate type apispec.testCustom`},
				{"source mapping names another type", special(func(s *SpecialType) { s.TSType = "unknown" }), `SpecialTypes[0]: source mapping must name its Go type`},
				{"validator without TypeScript validation", special(func(s *SpecialType) { s.TSValidator = "check" }), `SpecialTypes[0]: TSValidator requires TypeScript source, a valid name, and TSValidate`},
				{"schema is not an object", special(func(s *SpecialType) { s.JSONSchema = `[]` }), `SpecialTypes[0]: JSONSchema must be a JSON object`},
				{"schema is null", special(func(s *SpecialType) { s.JSONSchema = `null` }), `SpecialTypes[0]: JSONSchema must be a JSON object`},
				{"schema repeats a member", special(func(s *SpecialType) { s.JSONSchema = `{"type": "string", "type": "number"}` }), `SpecialTypes[0]: JSONSchema must be a JSON object`},
				{"nil dependency", special(func(s *SpecialType) { s.Dependencies = []reflect.Type{nil} }), `SpecialTypes[0]: Dependencies[0] must not be nil`},
				{"apidto.Time", func(c *Config[string]) { c.SpecialTypes = []SpecialType{{Type: reflect.TypeFor[apidto.Time]()}} }, `SpecialTypes[0]: apidto.Time is built in`},
				{"invalid scope name", func(c *Config[string]) { c.ClientScopes = []ClientScope{{Name: "bad-name"}} }, `ClientScopes[0]: invalid name "bad-name"`},
				{"duplicate scope", func(c *Config[string]) {
					scope := ClientScope{Name: "ws", PathPrefix: "/ws/{id}", Parameter: "id"}
					c.ClientScopes = []ClientScope{scope, scope}
				}, `ClientScopes[1]: duplicate name "ws"`},
				{"malformed scope path", func(c *Config[string]) {
					c.ClientScopes = []ClientScope{{Name: "ws", PathPrefix: "/ws/{", Parameter: "id"}}
				}, `ClientScopes[0]: path "/ws/{" contains malformed parameters or URL delimiters`},
				{"missing scope parameter", func(c *Config[string]) {
					c.ClientScopes = []ClientScope{{Name: "ws", PathPrefix: "/ws", Parameter: "id"}}
				}, `ClientScopes[0]: parameter "id" must occur in PathPrefix`},
				{"invalid route", func(c *Config[string]) { c.Routes[0].Resp = nil }, `routes[0] ("get"): response type is required`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					cfg := Config[string]{Routes: []Route{{Name: "get", Method: "GET", Path: "/event", Resp: reflect.TypeFor[testResponse]()}}}
					tc.change(&cfg)
					if err := cfg.Validate(); err == nil || err.Error() != tc.want {
						t.Fatalf("Validate() = %v; want %q", err, tc.want)
					}
				})
			}
		})
		t.Run("error code package", func(t *testing.T) {
			t.Parallel()
			routes := []Route{{Name: "get", Method: "GET", Path: "/event", Resp: reflect.TypeFor[testResponse]()}}
			pkg := reflect.TypeFor[testName]().PkgPath()
			t.Run("valid", func(t *testing.T) {
				t.Parallel()
				for _, tc := range []struct {
					name string
					cfg  Config[testName]
				}{
					{"package listed", Config[testName]{Routes: routes, SDKPackagePaths: []string{pkg}}},
					{"custom error model", Config[testName]{Routes: routes, ErrorModel: ClientErrorModel{TypeName: "Failure"}}},
					{"no routes", Config[testName]{}},
				} {
					t.Run(tc.name, func(t *testing.T) {
						t.Parallel()
						if err := tc.cfg.Validate(); err != nil {
							t.Fatal(err)
						}
					})
				}
			})
			t.Run("error", func(t *testing.T) {
				t.Parallel()
				want := `error code type apispec.testName: add package "` + pkg + `" to SDKPackagePaths`
				if err := (&Config[testName]{Routes: routes}).Validate(); err == nil || err.Error() != want {
					t.Fatalf("Validate() = %v; want %q", err, want)
				}
			})
		})
	})
}

func TestRoute(t *testing.T) {
	t.Parallel()
	t.Run("Validate", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name  string
				route Route
			}{
				{"root path", Route{Name: "get", Method: "GET", Resp: reflect.TypeFor[testResponse]()}},
				{"keyword identifiers", Route{Name: "type", Method: "GET", Path: "/{range}", QueryParams: []string{"default"}, Resp: reflect.TypeFor[testResponse]()}},
				{"default SSE method and payloadless event", Route{Name: "events", IsSSE: true, Path: "/events", Resp: reflect.TypeFor[testResponse](), SSEEvents: []SSEEvent{{Name: "ready", Handler: "onReady"}}}},
				{"typed query", Route{Name: "list", Method: "GET", Path: "/items", Query: reflect.TypeFor[testResponse](), Resp: reflect.TypeFor[testResponse]()}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					if err := tc.route.Validate(); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			type É struct{} //nolint:asciicheck // The reflected name exercises ASCII validation.
			for _, tc := range []struct {
				name   string
				change func(*Route)
				want   string
			}{
				{"invalid name", func(r *Route) { r.Name = "get-event" }, `invalid name "get-event"`},
				{"protobuf write", func(r *Route) { r.ProtobufResponse = true; r.Method = "POST" }, "protobuf responses require a negotiated unary GET without a request body"},
				{"protobuf without negotiation", func(r *Route) { r.ProtobufResponse = true; r.SkipContentNegotiation = true }, "protobuf responses require a negotiated unary GET without a request body"},
				{"missing method", func(r *Route) { r.Method = "" }, "HTTP method is required"},
				{"unsupported method", func(r *Route) { r.Method = "get" }, `unsupported HTTP method "get"`},
				{"non-GET SSE", func(r *Route) { r.IsSSE = true; r.Method = "POST" }, "SSE method must be GET"},
				{"SSE request", func(r *Route) { r.IsSSE = true; r.Req = reflect.TypeFor[testResponse]() }, "SSE routes do not support request types"},
				{"SSE array", func(r *Route) { r.IsSSE = true; r.IsArray = true }, "SSE routes do not support array responses"},
				{"SSE headers", func(r *Route) { r.IsSSE = true; r.HeadersArg = true }, "SSE routes do not support custom header arguments"},
				{"relative path", func(r *Route) { r.Path = "event" }, `path "event" must start with /`},
				{"malformed path", func(r *Route) { r.Path = "/{id" }, `path "/{id" contains malformed parameters or URL delimiters`},
				{"invalid path parameter", func(r *Route) { r.Path = "/{1id}" }, `path "/{1id}" has invalid parameter "1id"`},
				{"repeated path parameter", func(r *Route) { r.Path = "/{id}/{id}" }, `path "/{id}/{id}" repeats parameter "id"`},
				{"missing response", func(r *Route) { r.Resp = nil }, "response type is required"},
				{"unnamed response", func(r *Route) { r.Resp = reflect.TypeFor[struct{}]() }, "response type struct {} must be named"},
				{"non-ASCII response", func(r *Route) { r.Resp = reflect.TypeFor[É]() }, "response type apispec.É must have an ASCII identifier name"},
				{"pointer request", func(r *Route) { r.Req = reflect.TypeFor[*testResponse]() }, "request type *apispec.testResponse must be named"},
				{"nonstruct query", func(r *Route) { r.Query = reflect.TypeFor[testName]() }, "query type must be a struct"},
				{"typed query with query parameters", func(r *Route) { r.Query = reflect.TypeFor[testResponse](); r.QueryParams = []string{"cursor"} }, "typed query cannot be combined with QueryParams"},
				{"invalid query parameter", func(r *Route) { r.QueryParams = []string{"page-size"} }, `invalid query parameter "page-size"`},
				{"duplicate parameter", func(r *Route) { r.Path = "/{id}"; r.QueryParams = []string{"id"} }, `duplicate parameter "id"`},
				{"events require SSE", func(r *Route) { r.SSEEvents = []SSEEvent{{Name: "ready", Handler: "onReady"}} }, "SSEEvents requires IsSSE"},
				{"empty event name", func(r *Route) { r.IsSSE = true; r.SSEEvents = []SSEEvent{{Handler: "onReady"}} }, `SSEEvents[0]: event name "" is empty or duplicated`},
				{"duplicate event", func(r *Route) {
					r.IsSSE = true
					r.SSEEvents = []SSEEvent{{Name: "ready", Handler: "onReady"}, {Name: "ready", Handler: "onAgain"}}
				}, `SSEEvents[1]: event name "ready" is empty or duplicated`},
				{"duplicate handler", func(r *Route) {
					r.IsSSE = true
					r.SSEEvents = []SSEEvent{{Name: "ready", Handler: "onReady"}, {Name: "reset", Handler: "onReady"}}
				}, `SSEEvents[1]: handler "onReady" is invalid or duplicated`},
				{"unnamed event response", func(r *Route) {
					r.IsSSE = true
					r.SSEEvents = []SSEEvent{{Name: "ready", Handler: "onReady", Resp: reflect.TypeFor[struct{}]()}}
				}, "SSEEvents[0]: response type struct {} must be named"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					route := Route{Name: "get", Method: "GET", Path: "/event", Resp: reflect.TypeFor[testResponse]()}
					tc.change(&route)
					if err := route.Validate(); err == nil || err.Error() != tc.want {
						t.Fatalf("Validate() = %v; want %q", err, tc.want)
					}
				})
			}
		})
	})
}

func TestStorage(t *testing.T) {
	t.Parallel()
	t.Run("Validate", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			// Storage ignores the SDK fields of a shared entry.
			s := Storage{Format: TOML, Types: []reflect.Type{reflect.TypeFor[testResponse]()}, SpecialTypes: []SpecialType{{Type: reflect.TypeFor[testCustom](), TSType: "string", JSONSchema: `{"type": "string"}`}}}
			if err := s.Validate(); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name   string
				change func(*Storage)
				want   string
			}{
				{"unsupported format", func(s *Storage) { s.Format = "YAML" }, `unsupported format "YAML"; want JSON or TOML`},
				{"duplicate storage schema", func(s *Storage) { s.Schemas = []TypeSchema{{Type: s.SpecialTypes[0].Type, JSONSchema: "{}"}} }, "storage.Schemas[0]: duplicate type apispec.testCustom"},
				{"nil special type", func(s *Storage) { s.SpecialTypes = []SpecialType{{}} }, "SpecialTypes[0]: type must not be nil"},
				{"duplicate special type", func(s *Storage) { s.SpecialTypes = append(s.SpecialTypes, s.SpecialTypes[0]) }, "SpecialTypes[1]: duplicate type apispec.testCustom"},
				{"special type without schema", func(s *Storage) { s.SpecialTypes[0].JSONSchema = "" }, "SpecialTypes[0]: JSONSchema of apispec.testCustom must be a JSON object"},
				{"apidto.Duration", func(s *Storage) { s.SpecialTypes[0].Type = reflect.TypeFor[apidto.Duration]() }, "SpecialTypes[0]: apidto.Duration is built in"},
				{"no types", func(s *Storage) { s.Types = nil }, "at least one storage type is required"},
				{"unnamed type", func(s *Storage) { s.Types = []reflect.Type{reflect.TypeFor[[]string]()} }, "types[0]: storage type []string must be named"},
				{"duplicate type", func(s *Storage) { s.Types = append(s.Types, s.Types[0]) }, "types[1]: duplicate type apispec.testResponse"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					s := Storage{Format: JSON, Types: []reflect.Type{reflect.TypeFor[testResponse]()}, SpecialTypes: []SpecialType{{Type: reflect.TypeFor[testCustom](), JSONSchema: `{"type": "string"}`}}}
					tc.change(&s)
					if err := s.Validate(); err == nil || err.Error() != tc.want {
						t.Fatalf("Validate() = %v; want %q", err, tc.want)
					}
				})
			}
		})
	})
}
