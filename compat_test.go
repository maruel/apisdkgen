// Tests for OpenAPI compatibility rules and the previous-tag baseline.

package apisdkgen

import (
	"encoding/json/v2"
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
		data, err := os.ReadFile(filepath.Join("testdata", "golden", "TestAPI", "Generate", "valid", "package", "API.v1.openapi.json.golden"))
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
			"testOpenAPIEmpty":           directionBoth,
			"testOpenAPIItem":            directionBoth,
			"testOpenAPIItems":           directionBoth,
			"testOpenAPILevels":          directionBoth,
			"testOpenAPIState":           directionBoth,
		}
		if !maps.Equal(directions, want) {
			t.Fatalf("directions = %v; want %v", directions, want)
		}
		if got := slices.Sorted(maps.Keys(s.routes)); !slices.Equal(got, []string{
			"CONNECT /tunnel tunnel", "GET /item getRootItem", "GET /workspaces/{ws}/events watch",
			"GET /workspaces/{ws}/item getItem", "GET /workspaces/{ws}/items listItems",
			"POST / call", "POST /clear clear", "PUT /workspaces/{ws}/items putItems",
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
			{"missing message", string(protobufResponseDoc(t, obj{})), "operation GET /tasks list: response 200: application/protobuf requires x-protobuf-message"},
			{"unqualified message", string(protobufResponseDoc(t, obj{"x-protobuf-message": "Resp"})), `operation GET /tasks list: response 200: unknown protobuf message "Resp"`},
			{"wrong package", string(protobufResponseDoc(t, obj{"x-protobuf-message": "tasks.v2.Resp"})), `operation GET /tasks list: response 200: unknown protobuf message "tasks.v2.Resp"`},
			{"undeclared message", string(protobufResponseDoc(t, obj{"x-protobuf-message": "tasks.v1.Missing"})), `operation GET /tasks list: response 200: unknown protobuf message "tasks.v1.Missing"`},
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
	binary := func(message string) *apiSurface {
		return testSurface(t, protobufResponseDoc(t, obj{"x-protobuf-message": message}))
	}
	jsonOnly := testSurface(t, protobufResponseDoc(t, nil))
	named := binary("tasks.v1.Resp")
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
	// opaque is unconstrained, as an unmapped SpecialTypes entry renders.
	opaque := obj{"description": "ISOTimestamp"}
	num := obj{"type": "number"}
	index := obj{"type": "integer", "minimum": 0, "maximum": 4294967295}
	int64s := obj{"type": "integer", "format": "int64"}
	strEnum := obj{"type": "string", "enum": []any{"a", "b"}}
	numList := obj{"type": "array", "items": num}
	anyList := obj{"type": "array", "items": obj{}}
	anyMap := obj{"type": "object", "additionalProperties": obj{"description": "JSONValue"}}
	at := func(s any) testFields { return testFields{"at": field(s, true)} }
	t.Run("breaks", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name     string
				old, cur *apiSurface
			}{
				{"protobuf added", jsonOnly, named},
				{"route and type added", routes(base), document(obj{
					"/tasks": obj{"post": base, "get": operation("list", nil, obj{"type": []any{"array", "null"}, "items": ref("Resp")})},
				}, obj{"Req": object(id), "Resp": object(id), "Other": object(id), "U": obj{"type": "array", "items": ref("Resp")}})},
				{"optional query parameter added", routes(base), routes(operation("create", ref("Req"), ref("Resp"), query("limit", false, obj{"type": "integer", "format": "int64"}), query("q", false, str)))},
				{"event added", events(ref("Done")), document(obj{"/events": obj{"get": stream(ref("Resp"), obj{"done": ref("Done"), "ping": nil, "tick": nil})}}, obj{"Resp": object(id), "Done": object(id)})},
				{"optional field added", typed(directionBoth, id), typed(directionBoth, merge(id, note))},
				{"response gains a required field", typed(directionResponse, id), typed(directionResponse, merge(id, noteRequired))},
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
				{"enum excludes the null of its type", rooted(directionResponse, obj{"type": "string", "enum": []any{"a"}}), rooted(directionResponse, obj{"type": []any{"string", "null"}, "enum": []any{"a"}})},
				{"unconstrained response field narrows", typed(directionResponse, at(obj{"allOf": []any{opaque}, "description": "When."})), typed(directionResponse, at(num))},
				{"unconstrained response field becomes a nullable integer", typed(directionResponse, at(obj{})), typed(directionResponse, at(obj{"anyOf": []any{index, obj{"type": "null"}}}))},
				{"unconstrained response field becomes a map", typed(directionResponse, at(opaque)), typed(directionResponse, at(anyMap))},
				{"unconstrained response item narrows", typed(directionResponse, at(anyList)), typed(directionResponse, at(numList))},
				{"unconstrained response map value narrows", typed(directionResponse, at(anyMap)), typed(directionResponse, at(obj{"type": "object", "additionalProperties": num}))},
				{"unconstrained response definition becomes an object", rooted(directionResponse, opaque), rooted(directionResponse, object(id))},
				{"response definition item narrows", rooted(directionResponse, anyList), rooted(directionResponse, numList)},
				{"nullable unconstrained response item narrows", typed(directionResponse, at(obj{"type": "array", "items": obj{"anyOf": []any{obj{}, obj{"type": "null"}}}})), typed(directionResponse, at(numList))},
				{"unconstrained route response narrows", document(obj{"/": obj{"get": operation("get", nil, true)}}, obj{}), document(obj{"/": obj{"get": operation("get", nil, num)}}, obj{})},
				{"unconstrained event payload narrows", events(obj{}), events(ref("Done"))},
				{"route response drops null", document(obj{"/": obj{"get": operation("get", nil, nullList)}}, obj{}), document(obj{"/": obj{"get": operation("get", nil, strList)}}, obj{})},
				{"route response drops one of its alternatives", document(obj{"/": obj{"get": operation("get", nil, obj{"anyOf": []any{strList, numList, obj{"type": "null"}}})}}, obj{}), document(obj{"/": obj{"get": operation("get", nil, obj{"anyOf": []any{strList, numList}})}}, obj{})},
				{"nullable route response item narrows", document(obj{"/": obj{"get": operation("get", nil, obj{"type": []any{"array", "null"}, "items": obj{}})}}, obj{}), document(obj{"/": obj{"get": operation("get", nil, obj{"type": []any{"array", "null"}, "items": num})}}, obj{})},
				{"response map value drops null", typed(directionResponse, at(obj{"type": "object", "additionalProperties": obj{"type": []any{"string", "null"}}})), typed(directionResponse, at(obj{"type": "object", "additionalProperties": str}))},
				{"field moves into a named type", typed(directionBoth, at(nullStr)), document(obj{"/tasks": obj{"post": operation("create", ref("T"), ref("T"))}},
					obj{"T": object(at(obj{"anyOf": []any{ref("S"), obj{"type": "null"}}})), "S": obj{"type": "string", "description": "S."}})},
				{"request string becomes an enum", typed(directionRequest, at(str)), typed(directionRequest, at(strEnum))},
				{"shared nullable string moves into a named enum", typed(directionBoth, at(nullStr)), document(obj{"/tasks": obj{"post": operation("create", ref("T"), ref("T"))}},
					obj{"T": object(at(obj{"anyOf": []any{ref("S"), obj{"type": "null"}}})), "S": strEnum})},
				{"named string becomes an enum", rooted(directionBoth, str), rooted(directionBoth, strEnum)},
				{"string item becomes an enum", rooted(directionRequest, strList), rooted(directionRequest, obj{"type": "array", "items": strEnum})},
				{"query parameter gains limits", routes(operation("create", ref("Req"), ref("Resp"), query("limit", false, int64s), query("q", false, str))),
					routes(operation("create", ref("Req"), ref("Resp"), query("limit", false, index), query("q", false, strEnum)))},
				{"request integer gains bounds", typed(directionRequest, at(obj{"type": "integer"})), typed(directionRequest, at(index))},
				{"shared sized integer narrows", typed(directionBoth, at(int64s)), typed(directionBoth, at(index))},
				{"integer bounds tighten", typed(directionBoth, at(index)), typed(directionBoth, at(obj{"type": "integer", "minimum": 1, "maximum": 10}))},
				{"route response integer gains bounds", document(obj{"/": obj{"get": operation("get", nil, obj{"type": "integer"})}}, obj{}), document(obj{"/": obj{"get": operation("get", nil, index)}}, obj{})},
				{"field moves into a narrower named type", typed(directionBoth, at(str)), document(obj{"/tasks": obj{"post": operation("create", ref("T"), ref("T"))}},
					obj{"T": object(at(ref("S"))), "S": obj{"type": "string", "maxLength": 1}})},
				{"enum gains a keyword", rooted(directionRequest, obj{"type": "string", "enum": []any{"a"}}), rooted(directionRequest, obj{"type": "string", "enum": []any{"a"}, "maxLength": 1})},
				{"object gains a keyword", rooted(directionResponse, object(id)), rooted(directionResponse, merge2(object(id), obj{"additionalProperties": false}))},
				{"string gains length and pattern", typed(directionBoth, at(str)), typed(directionBoth, at(obj{"type": "string", "minLength": 1, "maxLength": 5, "pattern": "^a"}))},
				{"string gains a format", typed(directionBoth, at(str)), typed(directionBoth, at(obj{"type": "string", "format": "date-time"}))},
				{"string length tightens", typed(directionBoth, at(obj{"type": "string", "minLength": 1, "maxLength": 5})), typed(directionBoth, at(obj{"type": "string", "minLength": 2, "maxLength": 4}))},
				{"number gains bounds", typed(directionBoth, at(num)), typed(directionBoth, at(obj{"type": "number", "minimum": 0.5, "exclusiveMaximum": 1.5}))},
				{"double becomes a float", typed(directionBoth, at(obj{"type": "number", "format": "double"})), typed(directionBoth, at(obj{"type": "number", "format": "float"}))},
				{"bound becomes exclusive", typed(directionBoth, at(obj{"type": "number", "minimum": 0})), typed(directionBoth, at(obj{"type": "number", "exclusiveMinimum": 0}))},
				{"multiple tightens", typed(directionBoth, at(obj{"type": "number", "multipleOf": 0.5})), typed(directionBoth, at(obj{"type": "number", "multipleOf": 2}))},
				{"array gains limits", typed(directionBoth, at(strList)), typed(directionBoth, at(obj{"type": "array", "items": strEnum, "minItems": 1, "maxItems": 3, "uniqueItems": true}))},
				{"nullable item becomes an enum", typed(directionBoth, at(obj{"type": "array", "items": nullStr})), typed(directionBoth, at(obj{"type": "array", "items": obj{"anyOf": []any{strEnum, obj{"type": "null"}}}}))},
				{"map gains limits", typed(directionBoth, at(obj{"type": "object", "additionalProperties": str})), typed(directionBoth, at(obj{"type": "object", "additionalProperties": strEnum, "propertyNames": strEnum, "maxProperties": 2}))},
				{"bound becomes inclusive", typed(directionBoth, at(obj{"type": "number", "exclusiveMinimum": 0})), typed(directionBoth, at(obj{"type": "number", "minimum": 0}))},
				{"string pattern changes", typed(directionBoth, at(obj{"type": "string", "pattern": "^a"})), typed(directionBoth, at(obj{"type": "string", "pattern": "^b"}))},
				{"string length widens", typed(directionBoth, at(obj{"type": "string", "maxLength": 5})), typed(directionBoth, at(obj{"type": "string", "maxLength": 6}))},
				{"integer range moves", typed(directionBoth, at(int64s)), typed(directionBoth, at(obj{"type": "integer", "minimum": 0}))},
				{"integer range widens", typed(directionBoth, at(index)), typed(directionBoth, at(int64s))},
				{"constrained string becomes an enum", typed(directionBoth, at(obj{"type": "string", "maxLength": 1})), typed(directionBoth, at(strEnum))},
				{"enum becomes a string", typed(directionBoth, at(strEnum)), typed(directionBoth, at(str))},
				{"field constraint changed", typed(directionResponse, testFields{"id": field(obj{"type": "string", "maxLength": 5}, true)}), typed(directionResponse, id)},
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
				{"protobuf message changed", named, binary("tasks.v1.Other"), []string{`route GET /tasks list: protobuf message changed from "tasks.v1.Resp" to "tasks.v1.Other"`}},
				{"protobuf removed", named, jsonOnly, []string{"route GET /tasks list: protobuf response removed"}},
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
				{"type removed", unreferenced(id), unreferenced(nil), []string{"type T: removed"}},
				{"kind changed", typed(directionBoth, id), document(obj{"/tasks": obj{"post": operation("create", ref("T"), ref("T"))}}, obj{"T": obj{"type": "string", "enum": []any{"a"}}}), []string{
					`type T: kind changed from "object" to "enum"`,
				}},
				{"enum value removed", enum("a", "b"), enum("b"), []string{`type E: value "a" removed`}},
				{"container definition changed", list("A"), list("B"), []string{`type L: type changed from "A[]" to "B[]"`}},
				{"field removed", typed(directionResponse, merge(id, note)), typed(directionResponse, id), []string{`type T: field "note" removed`}},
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
				{"response enum may be null", rooted(directionResponse, obj{"type": "string", "enum": []any{"a"}}), rooted(directionResponse, obj{"type": []any{"string", "null"}, "enum": []any{"a", nil}}), []string{
					"type R: may be null",
				}},
				{"object composition changed", rooted(directionResponse, obj{"type": "object", "allOf": []any{ref("B")}, "properties": obj{"id": str}}),
					rooted(directionResponse, obj{"type": "object", "allOf": []any{ref("C")}, "properties": obj{"id": str}}), []string{
						`type R: type changed from {"allOf":[{"$ref":"#/components/schemas/B"}],"properties":{"id":{"type":"string"}},"type":"object"} to {"allOf":[{"$ref":"#/components/schemas/C"}],"properties":{"id":{"type":"string"}},"type":"object"}`,
					}},
				{"response item widens", typed(directionResponse, at(numList)), typed(directionResponse, at(anyList)), []string{
					`type T: field "at" type changed from "number[]" to "any[]"`,
				}},
				{"narrowed response item may be null", typed(directionResponse, testFields{"at": field(anyList, true)}), typed(directionResponse, testFields{"at": field(obj{"type": []any{"array", "null"}, "items": num}, true)}), []string{
					`type T: field "at" may be null`,
				}},
				{"route response may be null", document(obj{"/": obj{"get": operation("get", nil, strList)}}, obj{}), document(obj{"/": obj{"get": operation("get", nil, nullList)}}, obj{}), []string{
					`route GET / get: response changed from "string[]" to "string[] | null"`,
				}},
				{"request map value drops null", typed(directionRequest, at(obj{"type": "object", "additionalProperties": obj{"type": []any{"string", "null"}}})), typed(directionRequest, at(obj{"type": "object", "additionalProperties": str})), []string{
					`type T: field "at" type changed from "Record<string, string | null>" to "Record<string, string>"`,
				}},
				{"named string becomes a non-null enum", rooted(directionRequest, nullStr), rooted(directionRequest, strEnum), []string{"type R: no longer accepts null"}},
				{"nested alternative dropped", typed(directionBoth, at(obj{"type": "array", "items": nullStr})), typed(directionBoth, at(strList)), []string{
					`type T: field "at" type changed from "(string | null)[]" to "string[]"`,
				}},
				{"number becomes an integer", typed(directionBoth, at(num)), typed(directionBoth, at(int64s)), []string{
					`type T: field "at" type changed from "number" to "integer(int64)"`,
				}},
				{"unconstrained request field narrows", typed(directionRequest, at(opaque)), typed(directionRequest, at(num)), []string{
					`type T: field "at" type changed from "any" to "number"`,
				}},
				{"unconstrained shared field narrows", typed(directionBoth, at(obj{})), typed(directionBoth, at(index)), []string{
					`type T: field "at" type changed from "any" to {"maximum":4294967295,"minimum":0,"type":"integer"}`,
				}},
				{"unconstrained request definition becomes an object", rooted(directionRequest, opaque), rooted(directionRequest, object(id)), []string{
					`type R: kind changed from "other" to "object"`,
				}},
				{"map key type changed", typed(directionBoth, at(obj{"type": "object", "additionalProperties": str})), typed(directionBoth, at(obj{"type": "object", "additionalProperties": str, "propertyNames": obj{"type": "string", "format": "int64", "pattern": "^-?[0-9]+$"}})), []string{
					`type T: field "at" type changed from "Record<string, string>" to {"additionalProperties":{"type":"string"},"propertyNames":{"format":"int64","pattern":"^-?[0-9]+$","type":"string"},"type":"object"}`,
				}},
				{"inline enum value removed", typed(directionBoth, at(strEnum)), typed(directionBoth, at(obj{"type": "string", "enum": []any{"a"}})), []string{
					`type T: field "at" type changed from {"enum":["a","b"],"type":"string"} to {"enum":["a"],"type":"string"}`,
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

func protobufResponseDoc(t *testing.T, media obj) []byte {
	content := obj{"application/json": obj{"schema": obj{"$ref": "#/components/schemas/Resp"}}}
	if media != nil {
		content["application/protobuf"] = media
	}
	op := obj{"operationId": "list", "responses": obj{"200": obj{"content": content}}}
	data, err := json.Marshal(obj{
		"openapi":            "3.2.0",
		"x-protobuf-package": "tasks.v1",
		"paths":              obj{"/tasks": obj{"get": op}},
		"components": obj{"schemas": obj{
			"Resp":  obj{"x-protobuf-message": "Resp"},
			"Other": obj{"x-protobuf-message": "Other"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func testSurface(t *testing.T, data []byte) *apiSurface {
	s, err := parseSurface(data)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
