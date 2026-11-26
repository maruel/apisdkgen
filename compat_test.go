// Tests for OpenAPI compatibility rules and the previous-tag baseline.

package apisdkgen

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// obj is a decoded JSON object in test documents.
type obj = map[string]any

// testFields are the properties of a test object schema.
type testFields = map[string]testField

type testField struct {
	schema   any
	required bool
}

func TestParseSurface(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		data, err := os.ReadFile(filepath.Join("testdata", "golden", "TestGenerateOpenAPI", "valid", "API.v1.openapi.json.golden"))
		if err != nil {
			t.Fatal(err)
		}
		s, err := parseSurface(data)
		if err != nil {
			t.Fatal(err)
		}
		directions := map[string]direction{}
		for name, typ := range s.types {
			directions[name] = typ.direction
		}
		want := map[string]direction{
			// Typed query inputs are parameters, not $ref targets.
			"testEmbeddedQueryRequest":   directionBoth,
			"testGeneratedErrorCode":     directionResponse,
			"testGeneratedErrorDetails":  directionResponse,
			"testGeneratedErrorResponse": directionResponse,
			"testOpenAPIBase":            directionBoth,
			"testOpenAPIItem":            directionBoth,
			"testOpenAPIItems":           directionBoth,
			"testOpenAPIState":           directionBoth,
		}
		if !maps.Equal(directions, want) {
			t.Fatalf("directions = %v; want %v", directions, want)
		}
		if got := slices.Sorted(maps.Keys(s.routes)); !slices.Equal(got, []string{
			"CONNECT /tunnel tunnel", "GET /item getItem", "GET /workspaces/{ws}/events watch",
			"GET /workspaces/{ws}/item workspace.getItem", "GET /workspaces/{ws}/items listItems",
			"POST / call", "PUT /workspaces/{ws}/items putItems",
		}) {
			t.Fatalf("routes = %q", got)
		}
		watch := s.routes["GET /workspaces/{ws}/events watch"]
		if !watch.sse || watch.response.label != "testOpenAPIItem" || watch.events["base"].label != "testOpenAPIBase" || watch.events["ping"] != noSchema || len(watch.events) != 2 {
			t.Fatalf("watch = %+v", watch)
		}
		// Descriptions, extensions, and key order are cosmetic.
		var raw any
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		var strip func(any)
		strip = func(v any) {
			switch v := v.(type) {
			case obj:
				if _, ok := v["description"].(string); ok {
					delete(v, "description")
					v["x-note"] = "changed"
				}
				for _, c := range v {
					strip(c)
				}
			case []any:
				for _, c := range v {
					strip(c)
				}
			}
		}
		strip(raw)
		cosmetic, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.breaks(testSurface(t, cosmetic)); len(got) != 0 {
			t.Fatalf("breaks = %q", got)
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, doc, want string
		}{
			{"OpenAPI 3.1", `{"openapi": "3.1.0"}`, `unsupported OpenAPI version "3.1.0"; want 3.2.x`},
			{"Swagger", `{"swagger": "2.0"}`, `unsupported OpenAPI version ""; want 3.2.x`},
			{"unresolved response", `{"openapi": "3.2.0", "paths": {"/": {"get": {"operationId": "get", "responses": {"200": {"$ref": "#/components/responses/missing"}}}}}}`,
				`operation GET / get: response 200: unresolved reference "#/components/responses/missing"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if _, err := parseSurface([]byte(tc.doc)); err == nil || err.Error() != tc.want {
					t.Fatalf("parseSurface: %v; want %s", err, tc.want)
				}
			})
		}
	})
}

func TestAPISurface(t *testing.T) {
	t.Parallel()
	ref := func(name string) obj { return obj{"$ref": "#/components/schemas/" + name} }
	str := obj{"type": "string"}
	nullStr := obj{"type": []any{"string", "null"}}
	content := func(s any) obj { return obj{"application/json": obj{"schema": s}} }
	// operation is a JSON operation; a nil req omits the request body.
	operation := func(id string, req, resp any, params ...obj) obj {
		op := obj{"operationId": id, "responses": obj{
			"200": obj{"description": "Success.", "content": content(resp)},
			"500": obj{"$ref": "#/components/responses/error"},
		}}
		if req != nil {
			op["requestBody"] = obj{"required": true, "content": content(req)}
		}
		if len(params) != 0 {
			list := make([]any, len(params))
			for i, p := range params {
				list[i] = p
			}
			op["parameters"] = list
		}
		return op
	}
	query := func(name string, required bool, s any) obj {
		return obj{"name": name, "in": "query", "required": required, "schema": s}
	}
	// stream is an SSE operation with the default message payload and named events.
	stream := func(primary any, events obj) obj {
		branches := make([]any, 0, len(events)+1)
		branches = append(branches, obj{"properties": obj{"event": obj{"const": "message"}, "data": obj{"contentSchema": primary}}})
		for _, name := range slices.Sorted(maps.Keys(events)) {
			props := obj{"event": obj{"const": name}}
			if events[name] != nil {
				props["data"] = obj{"contentSchema": events[name]}
			}
			branches = append(branches, obj{"properties": props, "required": []any{"event"}})
		}
		return obj{"operationId": "watch", "responses": obj{"200": obj{"content": obj{"text/event-stream": obj{"itemSchema": obj{"type": "object", "oneOf": branches}}}}}}
	}
	document := func(paths, schemas obj) *apiSurface {
		schemas = maps.Clone(schemas)
		if _, ok := schemas["Error"]; !ok {
			schemas["Error"] = obj{"type": "object", "properties": obj{"code": str}, "required": []any{"code"}}
		}
		data, err := json.Marshal(obj{
			"openapi": "3.2.0",
			"paths":   paths,
			"components": obj{
				"schemas":   schemas,
				"responses": obj{"error": obj{"description": "API error.", "content": content(ref("Error"))}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return testSurface(t, data)
	}
	field := func(s any, required bool) testField { return testField{schema: s, required: required} }
	object := func(fields testFields) obj {
		props := obj{}
		var required []any
		for _, name := range slices.Sorted(maps.Keys(fields)) {
			props[name] = fields[name].schema
			if fields[name].required {
				required = append(required, name)
			}
		}
		s := obj{"type": "object", "properties": props}
		if required != nil {
			s["required"] = required
		}
		return s
	}
	// typed returns a document whose type T is a request, a response, or both.
	typed := func(d direction, fields testFields) *apiSurface {
		var req, resp any = nil, str
		if d != directionResponse {
			req = ref("T")
		}
		if d != directionRequest {
			resp = ref("T")
		}
		return document(obj{"/tasks": obj{"post": operation("create", req, resp)}}, obj{"T": object(fields)})
	}
	id := testFields{"id": field(str, true)}
	note := testFields{"note": field(str, false)}
	noteRequired := testFields{"note": field(str, true)}
	nullable := testFields{"id": field(nullStr, true)}
	merge2 := func(a, b obj) obj { out := maps.Clone(a); maps.Copy(out, b); return out }
	merge := func(a, b testFields) testFields { out := maps.Clone(a); maps.Copy(out, b); return out }
	// routes returns a document with one operation and an optional query
	// parameter type Q.
	routes := func(op obj, q ...testFields) *apiSurface {
		schemas := obj{"Req": object(id), "Resp": object(id), "Other": object(id)}
		if len(q) != 0 {
			schemas["Q"] = object(q[0])
		}
		return document(obj{"/tasks": obj{"post": op}}, schemas)
	}
	base := operation("create", ref("Req"), ref("Resp"), query("limit", false, obj{"type": "integer", "format": "int64"}))
	events := func(payload any) *apiSurface {
		return document(obj{"/events": obj{"get": stream(ref("Resp"), obj{"done": payload, "ping": nil})}}, obj{"Resp": object(id), "Done": object(id)})
	}
	enum := func(values ...any) *apiSurface {
		return document(obj{"/": obj{"get": operation("get", nil, ref("E"))}}, obj{"E": obj{"type": "string", "enum": values}})
	}
	list := func(item string) *apiSurface {
		return document(obj{"/": obj{"get": operation("get", nil, ref("L"))}}, obj{"L": obj{"type": "array", "items": ref(item)}, "A": object(id), "B": object(id)})
	}
	// unreferenced returns a document with an unreferenced type T, or none
	// when fields is nil.
	unreferenced := func(fields testFields) *apiSurface {
		schemas := obj{}
		if fields != nil {
			schemas["T"] = object(fields)
		}
		return document(obj{"/": obj{"get": operation("get", nil, str)}}, schemas)
	}
	errorModel := func(fields testFields) *apiSurface {
		return document(obj{"/": obj{"get": operation("get", nil, str)}}, obj{"Error": object(fields)})
	}
	param := func(fields testFields) *apiSurface {
		return routes(operation("create", ref("Req"), ref("Resp"), query("filter", false, ref("Q"))), fields)
	}
	// rooted returns a document whose type R is a request, a response, or both.
	rooted := func(d direction, r any) *apiSurface {
		var req, resp any = nil, str
		if d != directionResponse {
			req = ref("R")
		}
		if d != directionRequest {
			resp = ref("R")
		}
		return document(obj{"/r": obj{"post": operation("r", req, resp)}}, obj{"R": r, "B": object(testFields{"x": field(str, true)}), "C": object(id)})
	}
	strList := obj{"type": "array", "items": str}
	nullList := obj{"type": []any{"array", "null"}, "items": str}
	t.Run("breaks", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name     string
				old, cur *apiSurface
			}{
				{"route and type added", routes(base), document(obj{
					"/tasks": obj{"post": base, "get": operation("list", nil, obj{"type": []any{"array", "null"}, "items": ref("Resp")})},
				}, obj{"Req": object(id), "Resp": object(id), "Other": object(id), "U": obj{"type": "array", "items": ref("Resp")}})},
				{"optional query parameter added", routes(base), routes(operation("create", ref("Req"), ref("Resp"), query("limit", false, obj{"type": "integer", "format": "int64"}), query("q", false, str)))},
				{"query parameter becomes optional", routes(operation("create", ref("Req"), ref("Resp"), query("q", true, str))), routes(operation("create", ref("Req"), ref("Resp"), query("q", false, str)))},
				{"event added", events(ref("Done")), document(obj{"/events": obj{"get": stream(ref("Resp"), obj{"done": ref("Done"), "ping": nil, "tick": nil})}}, obj{"Resp": object(id), "Done": object(id)})},
				{"optional field added", typed(directionBoth, id), typed(directionBoth, merge(id, note))},
				{"response gains a required field", typed(directionResponse, id), typed(directionResponse, merge(id, noteRequired))},
				{"response field becomes required", typed(directionResponse, note), typed(directionResponse, noteRequired)},
				{"response field stops being null", typed(directionResponse, nullable), typed(directionResponse, id)},
				{"request field becomes optional", typed(directionRequest, noteRequired), typed(directionRequest, note)},
				{"request field accepts null", typed(directionRequest, id), typed(directionRequest, nullable)},
				{"released direction applies", typed(directionResponse, note), document(obj{"/tasks": obj{
					"post": operation("create", nil, ref("T")),
					"put":  operation("update", ref("T"), str),
				}}, obj{"T": object(noteRequired)})},
				{"enum value added", enum("a"), enum("b", "a")},
				{"error model gains a required field", errorModel(testFields{"code": field(str, true)}), errorModel(testFields{"code": field(str, true), "x": field(str, true)})},
				{"event payload gains a required field", events(ref("Done")), document(obj{"/events": obj{"get": stream(ref("Resp"), obj{"done": ref("Done"), "ping": nil})}}, obj{"Resp": object(id), "Done": object(merge(id, noteRequired))})},
				{"parameter type field becomes optional", param(noteRequired), param(note)},
				{"request container accepts null", rooted(directionRequest, strList), rooted(directionRequest, nullList)},
				{"response object stops being null", rooted(directionResponse, obj{"anyOf": []any{object(id), obj{"type": "null"}}}), rooted(directionResponse, object(id))},
				{"enum excludes the null of its type", rooted(directionResponse, obj{"type": "string", "enum": []any{"a"}}), rooted(directionResponse, obj{"type": []any{"string", "null"}, "enum": []any{"a"}})},
				{"null spelling and wrappers", typed(directionBoth, testFields{"id": field(obj{"anyOf": []any{obj{"type": "null"}, ref("Other")}}, true)}),
					typed(directionBoth, testFields{"id": field(obj{"allOf": []any{obj{"anyOf": []any{ref("Other"), obj{"type": "null", "description": "None."}}}}, "description": "ID."}, true)})},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					if got := tc.old.breaks(tc.cur); len(got) != 0 {
						t.Fatalf("breaks = %q", got)
					}
				})
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name     string
				old, cur *apiSurface
				want     []string
			}{
				{"route removed", routes(base), document(obj{}, obj{"Req": object(id), "Resp": object(id), "Other": object(id)}), []string{"route POST /tasks create: removed"}},
				{"operationId renamed", routes(base), routes(operation("make", ref("Req"), ref("Resp"), query("limit", false, obj{"type": "integer", "format": "int64"}))), []string{"route POST /tasks create: removed"}},
				{"request changed", routes(base), routes(operation("create", ref("Other"), ref("Resp"), query("limit", false, obj{"type": "integer", "format": "int64"}))), []string{
					`route POST /tasks create: request changed from "Req" to "Other"`,
				}},
				{"query parameter removed", routes(base), routes(operation("create", ref("Req"), ref("Resp"))), []string{`route POST /tasks create: query parameter "limit" removed`}},
				{"query parameter becomes required", routes(base), routes(operation("create", ref("Req"), ref("Resp"), query("limit", true, obj{"type": "integer", "format": "int64"}))), []string{
					`route POST /tasks create: query parameter "limit" became required`,
				}},
				{"query parameter type changed", routes(base), routes(operation("create", ref("Req"), ref("Resp"), query("limit", false, str))), []string{
					`route POST /tasks create: query parameter "limit" type changed from "integer(int64)" to "string"`,
				}},
				{"required query parameter added", routes(base), routes(operation("create", ref("Req"), ref("Resp"), query("limit", false, obj{"type": "integer", "format": "int64"}), query("q", true, str))), []string{
					`route POST /tasks create: required query parameter "q" added`,
				}},
				{"response becomes an array", routes(base), routes(operation("create", ref("Req"), obj{"type": []any{"array", "null"}, "items": ref("Resp")}, query("limit", false, obj{"type": "integer", "format": "int64"}))), []string{
					`route POST /tasks create: response changed from "Resp" to "Resp[] | null"`,
				}},
				{"route becomes SSE", document(obj{"/events": obj{"get": operation("watch", nil, ref("Resp"))}}, obj{"Resp": object(id)}), events(ref("Done")), []string{
					`route GET /events watch: SSE changed from "false" to "true"`,
				}},
				{"event removed and changed", events(ref("Done")), document(obj{"/events": obj{"get": stream(ref("Resp"), obj{"ping": ref("Done")})}}, obj{"Resp": object(id), "Done": object(id)}), []string{
					`route GET /events watch: event "done" removed`,
					`route GET /events watch: event "ping" type changed from "none" to "Done"`,
				}},
				{"event payload changed", events(ref("Done")), events(ref("Resp")), []string{`route GET /events watch: event "done" type changed from "Done" to "Resp"`}},
				{"type removed", unreferenced(id), unreferenced(nil), []string{"type T: removed"}},
				{"kind changed", typed(directionBoth, id), document(obj{"/tasks": obj{"post": operation("create", ref("T"), ref("T"))}}, obj{"T": obj{"type": "string", "enum": []any{"a"}}}), []string{
					`type T: kind changed from "object" to "enum"`,
				}},
				{"enum value removed", enum("a", "b"), enum("b"), []string{`type E: value "a" removed`}},
				{"container definition changed", list("A"), list("B"), []string{`type L: type changed from "A[]" to "B[]"`}},
				{"field removed", typed(directionResponse, merge(id, note)), typed(directionResponse, id), []string{`type T: field "note" removed`}},
				{"field type changed", typed(directionResponse, id), typed(directionResponse, testFields{"id": field(obj{"type": "integer", "format": "int64"}, true)}), []string{
					`type T: field "id" type changed from "string" to "integer(int64)"`,
				}},
				{"request gains a required field", typed(directionRequest, id), typed(directionRequest, merge(id, noteRequired)), []string{`type T: required field "note" added`}},
				{"request field becomes required", typed(directionRequest, note), typed(directionRequest, noteRequired), []string{`type T: field "note" became required`}},
				{"request field rejects null", typed(directionRequest, nullable), typed(directionRequest, id), []string{`type T: field "id" no longer accepts null`}},
				{"response field becomes optional", typed(directionResponse, noteRequired), typed(directionResponse, note), []string{`type T: field "note" became optional`}},
				{"response field may be null", typed(directionResponse, id), typed(directionResponse, nullable), []string{`type T: field "id" may be null`}},
				{"shared type follows both rules", typed(directionBoth, noteRequired), typed(directionBoth, merge(note, testFields{"x": field(str, true)})), []string{
					`type T: field "note" became optional`,
					`type T: required field "x" added`,
				}},
				{"unreferenced type follows both rules", unreferenced(noteRequired), unreferenced(merge(note, testFields{"x": field(str, true)})), []string{
					`type T: field "note" became optional`,
					`type T: required field "x" added`,
				}},
				{"response container may be null", rooted(directionResponse, strList), rooted(directionResponse, nullList), []string{"type R: may be null"}},
				{"request container rejects null", rooted(directionRequest, nullList), rooted(directionRequest, strList), []string{"type R: no longer accepts null"}},
				{"response object may be null", rooted(directionResponse, object(id)), rooted(directionResponse, obj{"type": []any{"object", "null"}, "properties": obj{"id": str}, "required": []any{"id"}}), []string{
					"type R: may be null",
				}},
				{"response enum may be null", rooted(directionResponse, obj{"type": "string", "enum": []any{"a"}}), rooted(directionResponse, obj{"type": []any{"string", "null"}, "enum": []any{"a", nil}}), []string{
					"type R: may be null",
				}},
				{"request enum rejects null", rooted(directionRequest, obj{"enum": []any{"a", nil}}), rooted(directionRequest, obj{"enum": []any{"a"}}), []string{"type R: no longer accepts null"}},
				{"object composition changed", rooted(directionResponse, obj{"type": "object", "allOf": []any{ref("B")}, "properties": obj{"id": str}}),
					rooted(directionResponse, obj{"type": "object", "allOf": []any{ref("C")}, "properties": obj{"id": str}}), []string{
						`type R: type changed from {"allOf":[{"$ref":"#/components/schemas/B"}],"properties":{"id":{"type":"string"}},"type":"object"} to {"allOf":[{"$ref":"#/components/schemas/C"}],"properties":{"id":{"type":"string"}},"type":"object"}`,
					}},
				{"object gains a keyword", rooted(directionResponse, object(id)), rooted(directionResponse, merge2(object(id), obj{"additionalProperties": false})), []string{
					`type R: kind changed from "object" to "other"`,
				}},
				{"enum gains a keyword", rooted(directionRequest, obj{"type": "string", "enum": []any{"a"}}), rooted(directionRequest, obj{"type": "string", "enum": []any{"a"}, "maxLength": 1}), []string{
					`type R: kind changed from "enum" to "other"`,
				}},
				{"field constraint changed", typed(directionResponse, testFields{"id": field(obj{"type": "string", "maxLength": 5}, true)}), typed(directionResponse, id), []string{
					`type T: field "id" type changed from {"maxLength":5,"type":"string"} to "string"`,
				}},
				{"error model field becomes optional", errorModel(testFields{"code": field(str, true)}), errorModel(testFields{"code": field(str, false)}), []string{
					`type Error: field "code" became optional`,
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					if got := tc.old.breaks(tc.cur); !slices.Equal(got, tc.want) {
						t.Fatalf("breaks = %q; want %q", got, tc.want)
					}
				})
			}
		})
	})
}

func testSurface(t *testing.T, data []byte) *apiSurface {
	s, err := parseSurface(data)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
