// Tests for generated client behavior and JSON field selection.

package apisdkgen

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/apisdkgen/apispec"
	"github.com/maruel/apisdkgen/testdata/mcpschematest"
)

type State string
type testAuthKind string

type testSDKEvent struct {
	Kind string `json:"kind"`
	Text string `json:"text,omitempty"`
}

type testSSEError struct {
	Message string `json:"message"`
}

type testSSECheckpoint struct {
	Cursor string `json:"cursor"`
}

type testSSEReset struct {
	BootstrapURL string `json:"bootstrapURL"`
}

// Task reproduces API DTO names colliding with Swift's concurrency type.
type Task struct {
	ID string `json:"id"`
}

// Error reproduces API DTO names colliding with Swift's error protocol.
type Error struct {
	Message string `json:"message"`
}

type testGeneratedErrorCode string

const (
	testGeneratedCodeBadRequest testGeneratedErrorCode = "BAD_REQUEST"
	testGeneratedCodeUnknown    testGeneratedErrorCode = "UNKNOWN"
)

type testGeneratedErrorDetails struct {
	Code    testGeneratedErrorCode `json:"code"`
	Message string                 `json:"message"`
}

type testGeneratedErrorResponse struct {
	Error testGeneratedErrorDetails `json:"error"`
}

type testNamedBytes []byte

type testAlwaysNonzeroList []int

func (testAlwaysNonzeroList) IsZero() bool { return false }

type testJSONKeys struct {
	Proto       *string            `json:"__proto__,omitempty"`
	Constructor *string            `json:"constructor,omitempty"`
	Values      map[string]*string `json:"values"`
	Fixed       [1]string          `json:"fixed"`
	Empty       [0]string          `json:"empty,omitempty"`
}

type testJSONEmptyable struct {
	Note string `json:"note,omitempty"`
}

type testJSONWire struct {
	Required   *string         `json:"required"`
	List       []int           `json:"list"`
	Bytes      []byte          `json:"bytes"`
	NamedBytes testNamedBytes  `json:"namedBytes"`
	Hash       [3]byte         `json:"hash"`
	Raw        jsontext.Value  `json:"raw"`
	Lookup     map[string]*int `json:"lookup"`
	// Omitted matches paths like a/*/b; generated block comments must survive
	// both delimiters.
	Omitted     *string               `json:"omitted,omitempty"`
	Container   *map[string]int       `json:"container,omitempty"`
	PointerZero *int                  `json:"pointerZero,omitzero"`
	ZeroList    testAlwaysNonzeroList `json:"zeroList,omitzero"`
	RawOptional jsontext.Value        `json:"rawOptional,omitempty"`
	RawZero     jsontext.Value        `json:"rawZero,omitzero"`
	Emptyable   testJSONEmptyable     `json:"emptyable,omitempty"` // encoding/json/v2 omits a struct that encodes as {}.
	C           string                `json:"c"`
	Decoder     string                `json:"decoder"`
	Encoder     string                `json:"encoder"`
	CodingKeys  string                `json:"CodingKeys"`
	Tree        testRecursiveTree     `json:"tree"`
	Numbers     testJSONNumbers       `json:"numbers"`
	Any         any                   `json:"any"`
	Meta        map[string]any        `json:"meta"`
}

// testJSONNumbers holds the numeric kinds without a dedicated wire form.
type testJSONNumbers struct {
	I8  int8    `json:"i8"`
	I16 int16   `json:"i16"`
	U   uint    `json:"u"`
	U8  uint8   `json:"u8"`
	U16 uint16  `json:"u16"`
	U32 uint32  `json:"u32"`
	F32 float32 `json:"f32"`
}

type testDiscriminator struct {
	Kind string  `json:"kind"`
	Text *string `json:"text,omitzero"`
}

type testEnvelopeKind string

const testEnvelopeKindText testEnvelopeKind = "text" //nolint:unused // The generator reads the enum from source.

type testEnvelopeSource struct {
	Agent string `json:"agent"`
}

type testEnvelopePayload struct {
	Text string `json:"text"`
}

type testEnvelope struct {
	Kind   testEnvelopeKind     `json:"kind"`
	Source testEnvelopeSource   `json:"source,omitzero"`
	Label  *string              `json:"label,omitzero"`
	Text   *testEnvelopePayload `json:"text,omitempty"`
}

type testRootList []int
type testRootMap map[string]int
type testRootBytes []byte
type testRootNestedBytes [][]byte
type testRootBytesMap map[string][]byte

type testQueryIDs []string

type testQueryScalar struct{ Value string }
type testStructOnlyQuery struct {
	Since testQueryScalar `json:"since,omitempty" query:"since"` // Query omitempty is meaningful for mapped structs.
}

type testQueryInput struct {
	Path  string        `json:"-" path:"id"`
	Limit *int          `json:"limit" query:"limit"`
	Only  *bool         `json:"unread" query:"unread_only"`
	Text  *string       `json:"text" query:"q"`
	IDs   *testQueryIDs `json:"ids" query:"ids"`
	Maybe *string       `json:"maybe,omitempty" query:"maybe"`
	Extra string        `json:"extra"`
}

type testEmbeddedQueryFields struct {
	Limit int `json:"limit" query:"limit"`
}

type testEmbeddedQueryRequest struct {
	testEmbeddedQueryFields
}

type testMetaIdentity struct {
	Name string `json:"name"`
}

type testCustomMeta struct {
	Kind     string `json:"kind"`
	Identity testMetaIdentity
	Extra    map[string]any
}

func (m testCustomMeta) MarshalJSON() ([]byte, error) {
	fields := make(map[string]any, len(m.Extra)+1)
	maps.Copy(fields, m.Extra)
	fields["identity"] = m.Identity
	fields["kind"] = m.Kind
	return json.Marshal(fields)
}

// testTimes holds each layout of apidto times that a generated client
// converts.
type testTimes struct {
	At       apidto.Time                `json:"at"`
	Took     apidto.Duration            `json:"took"`
	Expires  *apidto.Time               `json:"expires"`
	Optional apidto.Time                `json:"optional,omitzero"`
	Presence **apidto.Time              `json:"presence,omitzero"`
	List     []apidto.Time              `json:"list"`
	Maybe    []*apidto.Time             `json:"maybe"`
	ByName   map[string]apidto.Time     `json:"byName"`
	Spans    map[string]apidto.Duration `json:"spans"`
	Entry    testTimeEntry              `json:"entry"`
	Entries  []testTimeEntry            `json:"entries"`
}

type testTimeEntry struct {
	At apidto.Time `json:"at"`
}

type testTimeNested struct {
	Entry testTimeEntry `json:"entry"`
}

// testTimeList is a root that holds apidto.Time outside a struct.
type testTimeList []apidto.Time

type testTimeQuery struct {
	Since apidto.Time     `json:"since" query:"since"`
	Took  apidto.Duration `json:"took" query:"took"`
}

type testMetaEnvelope struct {
	Meta testCustomMeta `json:"meta"`
}

type testJSONQuotas struct {
	Limit int `json:"limit"`
}

type testJSONShadow struct {
	testJSONQuotas

	Limit string `json:"limit"`
}

type testJSONSameName struct {
	Limit string `json:"limit"`
}

type testJSONConflict struct {
	testJSONQuotas
	testJSONSameName //nolint:govet // Deliberately tests an encoding/json name collision.

	Name string `json:"name"`
}

type testJSONDiamondLeaf struct {
	Value int `json:"value"`
}
type testJSONDiamondLeft struct{ testJSONDiamondLeaf }
type testJSONDiamondRight struct{ testJSONDiamondLeaf }
type testJSONDiamond struct {
	testJSONDiamondLeft
	testJSONDiamondRight

	Name string `json:"name"`
}
type testJSONRecovered struct {
	testJSONDiamond

	Value string `json:"value"`
}
type testJSONUntagged struct{ Value int }
type testJSONTagged struct {
	Tagged string `json:"Value"`
}
type testJSONTagWins struct {
	testJSONUntagged
	testJSONTagged
}
type testJSONEmbedOption struct {
	Named testJSONSameName `json:",embed"`
}

// TestJSONFields compares the selected fields with the names encoding/json/v2
// emits; every selected field is a string so a wrong choice is visible.
func TestJSONFields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"outer field wins", testJSONShadow{Limit: "outer"}},
		{"equal depth conflict disappears", testJSONConflict{Name: "visible"}},
		{"diamond", testJSONDiamond{Name: "visible"}},
		{"ignored and unexported fields", testIgnoredCycle{Name: "visible", hidden: testRecursiveMap{}}},
		{"conflict then stronger candidate", testJSONRecovered{Value: "selected"}},
		{"tagged wins", testJSONTagWins{testJSONUntagged{Value: 42}, testJSONTagged{Tagged: "selected"}}},
		{"embed option", testJSONEmbedOption{Named: testJSONSameName{Limit: "promoted"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]jsontext.Value
			if err := json.Unmarshal(data, &object); err != nil {
				t.Fatal(err)
			}
			fields, err := jsonFields(reflect.TypeOf(tc.value))
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]struct{}{}
			for _, field := range fields {
				if field.field.Type.Kind() != reflect.String {
					t.Fatalf("selected field %s.%s has type %s; visible JSON fields are strings", field.owner, field.field.Name, field.field.Type)
				}
				got[field.name] = struct{}{}
			}
			want := map[string]struct{}{}
			for name := range object {
				want[name] = struct{}{}
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("field visibility (-encoding/json/v2 +SDK):\n%s", diff)
			}
		})
	}
}

func TestRouteClientScope(t *testing.T) {
	t.Parallel()
	scopes := []apispec.ClientScope{{Name: "ws", PathPrefix: "/api/v1/workspaces/{wsID}", Parameter: "wsID"}}
	for _, tc := range []struct {
		name string
		path string
		want *apispec.ClientScope
	}{
		{"descendant", "/api/v1/workspaces/{wsID}/items", &scopes[0]},
		{"prefix boundary", "/api/v1/workspaces/{wsID}extra", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := routeClientScope(scopes, tc.path); got != tc.want {
				t.Fatalf("routeClientScope() = %v, want %v", got, tc.want)
			}
		})
	}
}

// testGeneratedClients compiles generated clients with consumer programs and
// runs them against Go-encoded payloads and local servers.
func testGeneratedClients(t *testing.T) {
	t.Parallel()
	t.Run("JSON wire", testJSONWireClients)
	t.Run("discriminated types", testDiscriminatedClients)
	t.Run("custom sources", testCustomSourceClients)
	t.Run("times", testTimeClients)
	t.Run("MCP", testMCPClients)
	t.Run("SSE", testSSEClients)
	t.Run("typed queries", testTypedQueryClients)
	t.Run("protobuf", testProtobufClients)
	t.Run("TypeScript cancellation", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		cfg := apispec.Config[string]{
			SDKPackagePaths: []string{reflect.TypeFor[testSDKEvent]().PkgPath()},
			ExtraSeeds:      []reflect.Type{reflect.TypeFor[testGeneratedErrorResponse]()},
			ErrorModel:      apispec.ClientErrorModel{TypeName: "testGeneratedErrorResponse", TSDetailsExpr: "undefined"},
			Routes: []apispec.Route{
				{Name: "read", Method: "GET", Path: "/read", Resp: reflect.TypeFor[testSDKEvent]()},
				{Name: "write", Method: "POST", Path: "/write", Req: reflect.TypeFor[testSDKEvent](), Resp: reflect.TypeFor[testSDKEvent]()},
				{Name: "query", Method: "GET", Path: "/query", Query: reflect.TypeFor[testEmbeddedQueryRequest](), Resp: reflect.TypeFor[testSDKEvent]()},
				{Name: "queryHeaders", Method: "GET", Path: "/query-headers", Query: reflect.TypeFor[testEmbeddedQueryRequest](), Resp: reflect.TypeFor[testSDKEvent](), HeadersArg: true},
			},
		}
		api := NewAPI(root, "FixtureSDK", NewVersion("v1", ".", cfg))
		api.Languages = []Language{TypeScript}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		compileTypes(t, TypeScript, root)
		canceled := make(chan string, 4)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/canceled" {
				select {
				case <-canceled:
					_, _ = w.Write([]byte("canceled"))
				case <-r.Context().Done():
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"kind":"`))
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush response: %v", err)
				return
			}
			<-r.Context().Done()
			canceled <- r.URL.Path
		}))
		t.Cleanup(server.Close)
		consumer, err := os.ReadFile(filepath.Join("testdata", "CancellationClient.ts"))
		if err != nil {
			t.Fatal(err)
		}
		if out := runTypeScript(t, filepath.Join(root, "ts", "v1"), string(consumer), server.URL); strings.TrimSpace(out) != "cancellation verified" {
			t.Fatalf("Cancellation fixture did not report completion: %s", out)
		}
	})
}

func testJSONWireClients(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[testJSONWire]()
	var nilMap map[string]int
	zero := 0
	// payload holds nil and zero values; full holds the values that the
	// omission rules keep.
	payload, err := json.Marshal(testJSONWire{PointerZero: &zero, Lookup: map[string]*int{"nil": nil}, Bytes: []byte{0, 1, 255}, Hash: [3]byte{0, 1, 255}, Container: &nilMap, RawOptional: jsontext.Value("null"), RawZero: jsontext.Value("null"), C: "c", Decoder: "decoder", Encoder: "encoder", CodingKeys: "keys", Tree: testRecursiveTree{Children: []testRecursiveTree{{Children: []testRecursiveTree{{}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	text := "o"
	full, err := json.Marshal(testJSONWire{Omitted: &text, Container: &map[string]int{"x": 2}, ZeroList: testAlwaysNonzeroList{1}, RawOptional: jsontext.Value("1"), RawZero: jsontext.Value(`{"a":1}`), Emptyable: testJSONEmptyable{Note: "n"}, Numbers: testJSONNumbers{I8: -8, I16: -16, U: 7, U8: 255, U16: 65535, U32: 4294967295, F32: 1.5}, Any: "x", Meta: map[string]any{"k": 1}})
	if err != nil {
		t.Fatal(err)
	}
	generate := func(t *testing.T, lang Language, cfg apispec.Config[string]) string {
		root := t.TempDir()
		api := NewAPI(root, "WireSDK", NewVersion("v1", ".", cfg))
		api.Languages = []Language{lang}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		for name, data := range map[string][]byte{"payload.json": payload, "full.json": full} {
			if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	t.Run("TypeScript", func(t *testing.T) {
		t.Parallel()
		cfg := apispec.Config[string]{SDKPackagePaths: []string{typ.PkgPath()}, SpecialTypes: []apispec.SpecialType{{Type: reflect.TypeFor[[1]string](), TSType: "string[]", DocType: "string[]", TSValidate: "(%[1]s as string[])"}, {Type: reflect.TypeFor[[0]string](), TSType: "string[]", DocType: "string[]", TSValidate: "(%[1]s as string[])"}}, Routes: []apispec.Route{{Name: "events", Path: "/events", Resp: typ, IsSSE: true}, {Name: "keys", Path: "/keys", Resp: reflect.TypeFor[testJSONKeys](), IsSSE: true}}}
		root := generate(t, TypeScript, cfg)
		proto := "special"
		keysPayload, err := json.Marshal(testJSONKeys{Proto: &proto, Values: map[string]*string{"__proto__": nil, "constructor": nil}})
		if err != nil {
			t.Fatal(err)
		}
		runTypeScript(t, filepath.Join(root, "ts", "v1"), fmt.Sprintf(`import {validatetestJSONWire, validatetestJSONKeys} from "./validate.gen";
import type {testJSONWire} from "./types.gen";
function rejects(f: () => unknown): boolean { try { f(); return false; } catch { return true; } }
const data: testJSONWire = JSON.parse(%q) as testJSONWire;
const parsed = validatetestJSONWire(data);
const full = validatetestJSONWire(JSON.parse(%q));
if (parsed.required !== null || parsed.list.length !== 0 || parsed.bytes !== "AAH/" || parsed.namedBytes !== "" || parsed.hash !== "AAH/" || parsed.raw !== null || parsed.lookup.nil !== null || "container" in parsed || parsed.pointerZero !== 0 || parsed.zeroList?.length !== 0 || "rawOptional" in parsed || parsed.rawZero !== null || "emptyable" in parsed || parsed.c !== "c" || parsed.tree.children?.[0]?.children?.length !== 1 || "omitted" in parsed) throw new Error("zero values changed");
if (full.omitted !== "o" || full.container?.x !== 2 || full.zeroList?.[0] !== 1 || full.rawOptional !== 1 || (full.rawZero as {a: number}).a !== 1 || full.emptyable?.note !== "n" || full.numbers.i8 !== -8 || full.numbers.u32 !== 4294967295 || full.numbers.f32 !== 1.5 || full.any !== "x" || full.meta.k !== 1 || parsed.any !== null || Object.keys(parsed.meta).length !== 0) throw new Error("values changed");
for (const key of ["omitted", "list", "container", "emptyable"]) if (!rejects(() => validatetestJSONWire({...data, [key]: null}))) throw new Error(key + ": null accepted");
for (const key of ["raw", "required", "list"]) {
  const copy: Record<string, unknown> = {...data};
  delete copy[key];
  if (!rejects(() => validatetestJSONWire(copy))) throw new Error(key + ": missing value accepted");
}
const keys = validatetestJSONKeys(JSON.parse(%q));
if (!Object.prototype.hasOwnProperty.call(keys, "__proto__") || keys.__proto__ !== "special" || Object.prototype.hasOwnProperty.call(keys, "constructor") || !Object.prototype.hasOwnProperty.call(keys.values, "__proto__") || keys.values.__proto__ !== null || keys.values.constructor !== null || keys.fixed[0] !== "" || Object.prototype.hasOwnProperty.call(keys, "empty")) throw new Error("special JSON keys changed");
if (!rejects(() => validatetestJSONKeys({values:{}}))) throw new Error("missing fixed array accepted");
const {required: _required, ...withoutRequired} = data;
// @ts-expect-error required must be present even when every other field is supplied
const missing: testJSONWire = withoutRequired;
void missing;
`, payload, full, keysPayload))
	})
	native := apispec.Config[string]{SDKPackagePaths: []string{typ.PkgPath()}, KotlinPackage: "wirecheck", Routes: []apispec.Route{{Name: "events", Path: "/events", Resp: typ, IsSSE: true}}}
	t.Run("Kotlin", func(t *testing.T) {
		t.Parallel()
		root := generate(t, Kotlin, native)
		dir := filepath.Join(root, "kotlin", "src", "main", "kotlin", "wirecheck")
		writeSource(t, dir, "WireTest.kt", `package wirecheck
import kotlinx.serialization.encodeToString
import kotlinx.serialization.decodeFromString
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonObject
fun main(args: Array<String>) {
 val json = Json { ignoreUnknownKeys = true; encodeDefaults = true }
 val payload = java.io.File(args[0]).readText()
 val decoded = json.decodeFromString<testJSONWire>(payload)
 val full = json.decodeFromString<testJSONWire>(java.io.File(args[1]).readText())
 check(decoded.required == null && decoded.list.isEmpty() && decoded.bytes.contentEquals(byteArrayOf(0,1,-1)) && decoded.namedBytes.isEmpty() && decoded.hash.contentEquals(byteArrayOf(0,1,-1)) && decoded.raw == null && decoded.lookup.containsKey("nil") && decoded.lookup["nil"] == null && decoded.container == null && decoded.pointerZero == 0 && decoded.zeroList?.isEmpty() == true && decoded.rawOptional == null && decoded.rawZero == JSONPresence.Null && decoded.emptyable == null && decoded.c == "c" && decoded.tree.children?.get(0)?.children?.size == 1) { "zero values changed" }
 check(full.omitted == "o" && full.container == mapOf("x" to 2) && full.zeroList == listOf(1) && full.rawOptional != null && full.rawZero is JSONPresence.Value && full.emptyable?.note == "n" && full.numbers.i8 == -8 && full.numbers.u32 == 4294967295L && full.numbers.f32 == 1.5f && full.any == JsonPrimitive("x") && full.meta["k"] == JsonPrimitive(1) && decoded.any == null && decoded.meta.isEmpty()) { "values changed" }
 val encoded = json.parseToJsonElement(json.encodeToString(decoded)).jsonObject
 check(encoded["required"].toString() == "null" && encoded["bytes"].toString() == "\"AAH/\"" && encoded["hash"].toString() == "\"AAH/\"" && encoded["rawZero"].toString() == "null" && !encoded.containsKey("container") && !encoded.containsKey("rawOptional") && !encoded.containsKey("omitted") && !encoded.containsKey("emptyable")) { "encoding changed" }
 check(json.decodeFromString<testJSONWire>(json.encodeToString(full)).container == mapOf("x" to 2)) { "round trip changed" }
 val obj = json.parseToJsonElement(payload).jsonObject
 for (key in listOf("required", "list", "raw")) {
  check(runCatching { json.decodeFromJsonElement<testJSONWire>(JsonObject(obj - key)) }.isFailure) { "missing $key accepted" }
 }
 check(runCatching { json.decodeFromString<testJSONWire>(payload.replace("\"list\":[]", "\"list\":null")) }.isFailure) { "null list accepted" }
}
`)
		runKotlin(t, dir, "wirecheck.WireTestKt", []string{"Types.kt", "WireTest.kt"}, filepath.Join(root, "payload.json"), filepath.Join(root, "full.json"))
	})
	t.Run("Swift", func(t *testing.T) {
		t.Parallel()
		root := generate(t, Swift, native)
		dir := filepath.Join(root, "swift", "Sources", "WireSDKV1")
		writeSource(t, dir, "WireTest.swift", `import Foundation
@main struct WireTest {
 static func main() throws {
  let decoder = JSONDecoder(); let encoder = JSONEncoder()
  let payload = try Data(contentsOf: URL(fileURLWithPath: CommandLine.arguments[1]))
  let decoded = try decoder.decode(testJSONWire.self, from: payload)
  let full = try decoder.decode(testJSONWire.self, from: Data(contentsOf: URL(fileURLWithPath: CommandLine.arguments[2])))
  guard decoded.required == nil && decoded.list.isEmpty && decoded.bytes == Data([0,1,255]) && decoded.namedBytes.isEmpty && decoded.hash == Data([0,1,255]) && decoded.raw == nil && decoded.lookup.keys.contains("nil") && decoded.container == nil && decoded.pointerZero == 0 && decoded.zeroList?.isEmpty == true && decoded.rawOptional == nil && decoded.emptyable == nil && decoded.c == "c" && decoded.decoder == "decoder" && decoded.encoder == "encoder" && decoded.CodingKeys == "keys" && decoded.tree.children?.first?.children?.count == 1, case .null = decoded.rawZero else { fatalError("zero contract") }
  guard full.omitted == "o" && full.container?["x"] == 2 && full.zeroList == [1] && full.rawOptional != nil && full.emptyable?.note == "n" && full.numbers.i8 == -8 && full.numbers.u32 == 4294967295 && full.numbers.f32 == 1.5 && full.any == .string("x") && full.meta["k"] == .number(1) && decoded.any == nil && decoded.meta.isEmpty, case .value = full.rawZero else { fatalError("value contract") }
  let encoded = try JSONSerialization.jsonObject(with: encoder.encode(decoded)) as! [String: Any]
  guard encoded["required"] is NSNull && encoded["rawZero"] is NSNull && encoded["container"] == nil && encoded["rawOptional"] == nil && encoded["omitted"] == nil && encoded["emptyable"] == nil && encoded["bytes"] as? String == "AAH/" && encoded["c"] as? String == "c" else { fatalError("encode contract") }
  for key in ["required", "list", "raw"] {
   var object = try JSONSerialization.jsonObject(with: payload) as! [String: Any]
   object.removeValue(forKey: key)
   do { _ = try decoder.decode(testJSONWire.self, from: JSONSerialization.data(withJSONObject: object)); fatalError("missing \(key) accepted") } catch {}
  }
  let nullList = String(decoding: payload, as: UTF8.self).replacingOccurrences(of: "\"list\":[]", with: "\"list\":null")
  do { _ = try decoder.decode(testJSONWire.self, from: Data(nullList.utf8)); fatalError("null list accepted") } catch {}
 }
}
`)
		runSwift(t, dir, []string{"Types.swift", "WireTest.swift"}, filepath.Join(root, "payload.json"), filepath.Join(root, "full.json"))
	})
}

// testDiscriminatedClients checks that each client rejects a value that lacks
// the payload of its kind. Without enum values every optional field is a
// variant payload; with them, only fields named by a value are, and the rest
// are metadata.
func testDiscriminatedClients(t *testing.T) {
	t.Parallel()
	empty := ""
	text, err := json.Marshal(testDiscriminator{Kind: "text", Text: &empty})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(testEnvelope{Kind: "text", Label: &empty, Source: testEnvelopeSource{Agent: "a"}, Text: &testEnvelopePayload{Text: ""}})
	if err != nil {
		t.Fatal(err)
	}
	generate := func(t *testing.T, lang Language) string {
		discriminator := reflect.TypeFor[testDiscriminator]()
		envelope := reflect.TypeFor[testEnvelope]()
		cfg := apispec.Config[string]{
			SDKPackagePaths: []string{discriminator.PkgPath()}, KotlinPackage: "variants",
			Discriminated: []string{discriminator.Name(), envelope.Name()},
			ExtraSeeds:    []reflect.Type{reflect.TypeFor[testSSEError]()},
			ErrorModel:    apispec.ClientErrorModel{TypeName: "testSSEError", TSCodeExpr: `"UNKNOWN"`, TSMessageExpr: "err.message", TSDetailsExpr: "undefined", KTCodeExpr: `"UNKNOWN"`, KTMessageExpr: "err.message", KTDetailsExpr: "null", SwiftCodeExpr: `"UNKNOWN"`, SwiftMessageExpr: "errResp.message", SwiftDetailsExpr: "nil"},
			Routes: []apispec.Route{
				{Name: "events", Path: "/events", Resp: discriminator, IsSSE: true},
				{Name: "envelopes", Path: "/envelopes", Resp: envelope, IsSSE: true},
			},
		}
		root := t.TempDir()
		api := NewAPI(root, "WireSDK", NewVersion("v1", ".", cfg))
		api.Languages = []Language{lang}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		return root
	}
	t.Run("TypeScript", func(t *testing.T) {
		t.Parallel()
		runTypeScript(t, filepath.Join(generate(t, TypeScript), "ts", "v1"), fmt.Sprintf(`import {validatetestDiscriminator, validatetestEnvelope} from "./validate.gen";
function rejects(f: () => unknown): boolean { try { f(); return false; } catch { return true; } }
const parsed = validatetestDiscriminator(%s);
if (parsed.kind !== "text" || parsed.text !== "") throw new Error("empty payload lost");
if (!rejects(() => validatetestDiscriminator({kind:"text"})) || !rejects(() => validatetestDiscriminator({kind:"text",text:null}))) throw new Error("invalid variant accepted");
if (validatetestDiscriminator({kind:"future"}).kind !== "future") throw new Error("unknown kind rejected");
const valid = validatetestEnvelope(%s);
if (valid.kind !== "text" || valid.text?.text !== "" || valid.label !== "" || valid.source?.agent !== "a") throw new Error("enum metadata lost");
if (!rejects(() => validatetestEnvelope({kind:"text",label:""}))) throw new Error("missing variant accepted");
const unknown = validatetestEnvelope({kind:"future",label:"retained"});
if ((unknown.kind as string) !== "future" || unknown.label !== "retained") throw new Error("unknown metadata lost");
`, text, envelope))
	})
	t.Run("Kotlin", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(generate(t, Kotlin), "kotlin", "src", "main", "kotlin", "variants")
		writeSource(t, dir, "Runtime.kt", `package variants
import kotlinx.serialization.decodeFromString
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
fun rejects(field: String, f: () -> Unit) {
 try { f() } catch (e: kotlinx.serialization.SerializationException) { check(field in e.message!!) { e.message!! }; return }
 error("missing variant accepted")
}
fun main(args: Array<String>) {
 val json = Json { ignoreUnknownKeys = true }
 check(json.decodeFromString<testDiscriminator>(args[0]).text == "")
 rejects("testDiscriminator.text") { json.decodeFromString<testDiscriminator>("""{"kind":"text"}""") }
 check(json.decodeFromString<testDiscriminator>("""{"kind":"future"}""").kind == "future")
 val valid = json.decodeFromString<testEnvelope>(args[1])
 check(valid.text?.text == "" && valid.label == "" && valid.source?.agent == "a")
 check(json.decodeFromString<testEnvelope>(json.encodeToString(valid)) == valid)
 rejects("testEnvelope.text") { json.decodeFromString<testEnvelope>("""{"kind":"text","label":""}""") }
 val unknown = json.decodeFromString<testEnvelope>("""{"kind":"future","label":"retained"}""")
 check(unknown.kind.value == "future" && unknown.label == "retained")
}`)
		runKotlin(t, dir, "variants.RuntimeKt", []string{"ApiClient.kt", "Types.kt", "Runtime.kt"}, string(text), string(envelope))
	})
	t.Run("Swift", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(generate(t, Swift), "swift", "Sources", "WireSDKV1")
		writeSource(t, dir, "Runtime.swift", `import Foundation
@main struct Run {
 static func main() throws {
  let decoder = JSONDecoder()
  func decode<T: Decodable>(_ type: T.Type, _ json: String) throws -> T { try decoder.decode(type, from: Data(json.utf8)) }
  func rejects<T: Decodable>(_ type: T.Type, _ json: String) {
   do { _ = try decode(type, json); fatalError("missing variant accepted") }
   catch DecodingError.keyNotFound(let key, _) { precondition(key.stringValue == "text") }
   catch { fatalError("unexpected error \(error)") }
  }
  let parsed = try decode(testDiscriminator.self, CommandLine.arguments[1])
  precondition(parsed.text == "")
  rejects(testDiscriminator.self, #"{"kind":"text"}"#)
  let future = try decode(testDiscriminator.self, #"{"kind":"future"}"#)
  precondition(future.kind == "future")
  let valid = try decode(testEnvelope.self, CommandLine.arguments[2])
  precondition(valid.text?.text == "" && valid.label == "" && valid.source?.agent == "a")
  let again = try decoder.decode(testEnvelope.self, from: JSONEncoder().encode(valid))
  precondition(again.text?.text == "" && again.source?.agent == "a")
  rejects(testEnvelope.self, #"{"kind":"text","label":""}"#)
  let unknown = try decode(testEnvelope.self, #"{"kind":"future","label":"retained"}"#)
  precondition(unknown.kind.value == "future" && unknown.label == "retained")
 }
}`)
		runSwift(t, dir, []string{"ApiClient.swift", "Types.swift", "Runtime.swift", swiftTransport(t)}, string(text), string(envelope))
	})
}

func testCustomSourceClients(t *testing.T) {
	t.Parallel()
	payload, err := json.Marshal(testMetaEnvelope{Meta: testCustomMeta{Kind: "event", Identity: testMetaIdentity{Name: "client"}, Extra: map[string]any{"future": map[string]any{"enabled": true}}}})
	if err != nil {
		t.Fatal(err)
	}
	sources := make(map[string]string)
	for _, lang := range []string{"ts", "kt", "swift"} {
		data, err := os.ReadFile(filepath.Join("testdata", "CustomMeta."+lang)) //nolint:gosec // lang comes from the fixed fixture list.
		if err != nil {
			t.Fatal(err)
		}
		sources[lang] = string(data)
	}
	generate := func(t *testing.T, lang Language) string {
		root := t.TempDir()
		typ := reflect.TypeFor[testMetaEnvelope]()
		cfg := apispec.Config[string]{SDKPackagePaths: []string{typ.PkgPath()}, KotlinPackage: "customcheck", Discriminated: []string{"testCustomMeta"}, ExtraSeeds: []reflect.Type{reflect.TypeFor[testSSEError]()}, ErrorModel: apispec.ClientErrorModel{TypeName: "testSSEError", TSCodeExpr: `"UNKNOWN"`, TSMessageExpr: "err.message", TSDetailsExpr: "undefined", KTCodeExpr: `"UNKNOWN"`, KTMessageExpr: "err.message", KTDetailsExpr: "null", SwiftCodeExpr: `"UNKNOWN"`, SwiftMessageExpr: "errResp.message", SwiftDetailsExpr: "nil"}, SpecialTypes: []apispec.SpecialType{{
			Type: reflect.TypeFor[testCustomMeta](), TSType: "testCustomMeta", KTType: "testCustomMeta", SwiftType: "testCustomMeta", DocType: "testCustomMeta", TSSource: sources["ts"], KotlinSource: sources["kt"], SwiftSource: sources["swift"], TSValidator: "checkMeta", TSValidate: "checkMeta(%[1]s, %[2]q)", Dependencies: []reflect.Type{reflect.TypeFor[testMetaIdentity]()}, KotlinSymbols: []string{"MetaCodec"}, SwiftSymbols: []string{"MetaKey"},
		}}, Routes: []apispec.Route{{Name: "events", Path: "/events", Resp: typ, IsSSE: true, SSEEvents: []apispec.SSEEvent{{Name: "custom", Handler: "onCustom", Resp: reflect.TypeFor[testCustomMeta]()}}}, {Name: "customEvents", Path: "/custom", Resp: reflect.TypeFor[testCustomMeta](), IsSSE: true}}}
		api := NewAPI(root, "CustomSDK", NewVersion("v1", ".", cfg))
		api.Languages = []Language{lang}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "payload.json"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		return root
	}
	t.Run("TypeScript", func(t *testing.T) {
		t.Parallel()
		root := generate(t, TypeScript)
		// Avoid dependency on Node's ambient type declarations in the temporary package.
		runTypeScript(t, filepath.Join(root, "ts", "v1"), `import { validatetestMetaEnvelope, validatetestCustomMeta } from "./validate.gen";
import { createApiClient } from "./api.gen";
void createApiClient;
declare function require(name: string): { readFileSync(path: string, encoding: string): string }; declare const process: { argv: string[] }; const { readFileSync } = require("fs");
const v = validatetestMetaEnvelope(JSON.parse(readFileSync(process.argv[2], "utf8")));
if (v.meta.identity.name !== "client" || (v.meta.future as {enabled: boolean}).enabled !== true) throw Error("decode");
const root = validatetestCustomMeta(v.meta);
if (root.kind !== "event" || root.identity.name !== "client" || (root.future as {enabled: boolean}).enabled !== true) throw Error("root");
const r = validatetestMetaEnvelope(JSON.parse(JSON.stringify(v)));
if ((r.meta.future as {enabled: boolean}).enabled !== true) throw Error("encode");
try { validatetestMetaEnvelope({meta: {kind: "event", identity: {name: 1}}}); throw Error("accepted invalid"); } catch (e) { if (!(e instanceof TypeError)) throw e; }`, filepath.Join(root, "payload.json"))
	})
	t.Run("Kotlin", func(t *testing.T) {
		t.Parallel()
		root := generate(t, Kotlin)
		dir := filepath.Join(root, "kotlin", "src", "main", "kotlin", "customcheck")
		writeSource(t, dir, "Runtime.kt", `package customcheck
import kotlinx.serialization.decodeFromString
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
fun main(args: Array<String>) {
 val json = Json { ignoreUnknownKeys = true }
 val v = json.decodeFromString<testMetaEnvelope>(java.io.File(args[0]).readText())
 check(v.meta.kind == "event" && v.meta.identity.name == "client" && v.meta.extra.getValue("future").jsonObject.getValue("enabled").jsonPrimitive.boolean)
 val r = json.decodeFromString<testMetaEnvelope>(json.encodeToString(v))
 check(r.meta.extra.getValue("future").jsonObject.getValue("enabled").jsonPrimitive.boolean)
 try { json.decodeFromString<testMetaEnvelope>("""{"meta":{"kind":"event","identity":{"name":[]}}}"""); error("accepted invalid") } catch (_: kotlinx.serialization.SerializationException) {}
 for (kind in listOf("123", "true", "null", "{}", "[]")) {
  try { json.decodeFromString<testMetaEnvelope>("""{"meta":{"kind":$kind,"identity":{"name":"client"}}}"""); error("accepted invalid kind $kind") } catch (_: kotlinx.serialization.SerializationException) {}
 }
}`)
		runKotlin(t, dir, "customcheck.RuntimeKt", []string{"ApiClient.kt", "Types.kt", "CustomtestCustomMeta.kt", "Runtime.kt"}, filepath.Join(root, "payload.json"))
	})
	t.Run("Swift", func(t *testing.T) {
		t.Parallel()
		root := generate(t, Swift)
		dir := filepath.Join(root, "swift", "Sources", "CustomSDKV1")
		writeSource(t, dir, "Runtime.swift", `import Foundation
@main struct Run {
 static func main() throws {
  let decoder = JSONDecoder(); let encoder = JSONEncoder()
  let v = try decoder.decode(testMetaEnvelope.self, from: Data(contentsOf: URL(fileURLWithPath: CommandLine.arguments[1])))
  guard v.meta.kind == "event" && v.meta.identity.name == "client", case .object(let future) = v.meta.extra["future"], case .bool(true) = future["enabled"] else { fatalError("decode") }
  let r = try decoder.decode(testMetaEnvelope.self, from: encoder.encode(v))
  guard case .object(let extra) = r.meta.extra["future"], case .bool(true) = extra["enabled"] else { fatalError("encode") }
  do { _ = try decoder.decode(testMetaEnvelope.self, from: Data(#"{"meta":{"kind":"event","identity":{"name":[]}}}"#.utf8)); fatalError("accepted invalid") } catch {}
 }
}`)
		runSwift(t, dir, []string{"ApiClient.swift", "Types.swift", "CustomtestCustomMeta.swift", "Runtime.swift", swiftTransport(t)}, filepath.Join(root, "payload.json"))
	})
}

// testTimeClients round-trips times and durations between each generated
// client and a Go server: the server checks the request against the values
// the client sends and returns them, and the client checks the response. A
// time decoded as an integer of milliseconds or a Date of another epoch fails
// either check. The Kotlin client sends values with sub-millisecond parts,
// which it rounds half away from zero.
func testTimeClients(t *testing.T) {
	t.Parallel()
	presence := new(apidto.UnixMilli(3))
	want := testTimes{
		At: apidto.UnixMilli(1700000000123), Took: apidto.Milliseconds(1500), Presence: &presence,
		List: []apidto.Time{apidto.UnixMilli(-1500), {}, apidto.UnixMilli(1)}, Maybe: []*apidto.Time{nil, new(apidto.UnixMilli(-1))},
		ByName: map[string]apidto.Time{"a": apidto.UnixMilli(1000)}, Spans: map[string]apidto.Duration{"a": apidto.Milliseconds(-1)},
		Entry: testTimeEntry{At: apidto.UnixMilli(1)}, Entries: []testTimeEntry{{At: apidto.UnixMilli(2)}},
	}
	wantList := testTimeList{apidto.UnixMilli(-1500), apidto.UnixMilli(1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/now":
			var since apidto.Time
			var took apidto.Duration
			if err := since.UnmarshalText([]byte(r.URL.Query().Get("since"))); err != nil || since != apidto.UnixMilli(1700000000123) {
				t.Errorf("since = %d, %v; query %s", since, err, r.URL.RawQuery)
			}
			if err := took.UnmarshalText([]byte(r.URL.Query().Get("took"))); err != nil || took != apidto.Milliseconds(-1500) {
				t.Errorf("took = %d, %v; query %s", took, err, r.URL.RawQuery)
			}
			if err := json.MarshalWrite(w, &since); err != nil {
				t.Errorf("encode time: %v", err)
			}
		case r.URL.Path == "/incomplete":
			_, _ = w.Write([]byte(`{"entry":{}}`))
		case r.URL.Path == "/ticks":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: span\ndata: -1.5\n\ndata: 1.5\n\n"))
		case r.URL.Path == "/list":
			var got testTimeList
			if err := json.UnmarshalRead(r.Body, &got); err != nil || !slices.Equal(got, wantList) {
				t.Errorf("list = %v, %v; want %v", got, err, wantList)
			}
			if err := json.MarshalWrite(w, got); err != nil {
				t.Errorf("encode list: %v", err)
			}
		case r.Method == http.MethodGet:
			if err := json.MarshalWrite(w, []testTimeEntry{{At: apidto.UnixMilli(-1500)}}); err != nil {
				t.Errorf("encode entries: %v", err)
			}
		default:
			var got testTimes
			if err := json.UnmarshalRead(r.Body, &got); err != nil {
				t.Errorf("decode times: %v", err)
				http.Error(w, "invalid", http.StatusBadRequest)
				return
			}
			if diff := cmp.Diff(want, got, cmpopts.EquateComparable(apidto.Time{}, apidto.Duration{})); diff != "" {
				t.Errorf("request (-want +got):\n%s", diff)
				http.Error(w, "unexpected", http.StatusBadRequest)
				return
			}
			if err := json.MarshalWrite(w, got); err != nil {
				t.Errorf("encode times: %v", err)
			}
		}
	}))
	t.Cleanup(server.Close)
	generate := func(t *testing.T, lang Language) string {
		typ := reflect.TypeFor[testTimes]()
		list := reflect.TypeFor[testTimeList]()
		cfg := apispec.Config[string]{
			SDKPackagePaths: []string{typ.PkgPath()},
			KotlinPackage:   "timecheck",
			ExtraSeeds:      []reflect.Type{reflect.TypeFor[testSSEError]()},
			ErrorModel:      apispec.ClientErrorModel{TypeName: "testSSEError", TSCodeExpr: `"UNKNOWN"`, TSMessageExpr: "err.message", TSDetailsExpr: "undefined", KTCodeExpr: `"UNKNOWN"`, KTMessageExpr: "err.message", KTDetailsExpr: "null", SwiftCodeExpr: `"UNKNOWN"`, SwiftMessageExpr: "errResp.message", SwiftDetailsExpr: "nil"},
			Routes: []apispec.Route{
				{Name: "echo", Method: http.MethodPost, Path: "/times", Req: typ, Resp: typ},
				{Name: "entries", Method: http.MethodGet, Path: "/times", Resp: reflect.TypeFor[testTimeEntry](), IsArray: true},
				{Name: "list", Method: http.MethodPost, Path: "/list", Req: list, Resp: list},
				{Name: "incomplete", Method: http.MethodGet, Path: "/incomplete", Resp: reflect.TypeFor[testTimeNested]()},
				{Name: "now", Method: http.MethodGet, Path: "/now", Query: reflect.TypeFor[testTimeQuery](), Resp: reflect.TypeFor[apidto.Time]()},
				{Name: "ticks", Path: "/ticks", Resp: reflect.TypeFor[apidto.Time](), IsSSE: true, SSEEvents: []apispec.SSEEvent{{Name: "span", Handler: "onSpan", Resp: reflect.TypeFor[apidto.Duration]()}}},
			},
		}
		if lang == TypeScript {
			// SSE payloads convert in the validators instead; Kotlin and
			// Swift reject a slice SSE root.
			cfg.Routes = append(cfg.Routes, apispec.Route{Name: "events", Path: "/events", Resp: typ, IsSSE: true}, apispec.Route{Name: "lists", Path: "/lists", Resp: list, IsSSE: true})
		}
		root := t.TempDir()
		api := NewAPI(root, "TimeSDK", NewVersion("v1", ".", cfg))
		api.Languages = []Language{lang}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		return root
	}
	payload, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("TypeScript", func(t *testing.T) {
		t.Parallel()
		root := generate(t, TypeScript)
		runTypeScript(t, filepath.Join(root, "ts", "v1"), fmt.Sprintf(`import { createApiClient } from "./api.gen";
import { validateDuration, validateTime, validatetestTimeList, validatetestTimes } from "./validate.gen";
import type { testTimes } from "./types.gen";
declare const process: { argv: string[] };
const ms = (d: Date | null | undefined) => d instanceof Date ? d.getTime() : d;
function check(v: testTimes, what: string) {
  const got = JSON.stringify([ms(v.at), v.took, v.expires, "optional" in v, ms(v.presence), v.list.map(ms), v.maybe.map(ms), ms(v.byName.a), v.spans.a, ms(v.entry.at), v.entries.map((e) => ms(e.at))]);
  if (got !== '[1700000000123,1.5,null,false,3,[-1500,0,1],[null,-1],1000,-0.001,1,[2]]') throw new Error(what + ": " + got);
}
async function main() {
  const client = createApiClient((url, init) => fetch(process.argv[2] + url, init));
  const sent: testTimes = { at: new Date(1700000000123), took: 1.5, expires: null, presence: new Date(3), list: [new Date(-1500), new Date(0), new Date(1)], maybe: [null, new Date(-1)], byName: { a: new Date(1000) }, spans: { a: -0.001 }, entry: { at: new Date(1) }, entries: [{ at: new Date(2) }] };
  check(await client.echo(sent), "response");
  const entries = await client.entries();
  if (entries.length !== 1 || entries[0].at.getTime() !== -1500) throw new Error("array response");
  const list = await client.list([new Date(-1500), new Date(1)]);
  if (JSON.stringify(list.map(ms)) !== "[-1500,1]") throw new Error("list response");
  if ((await client.now({ since: new Date(1700000000123), took: -1.5 })).getTime() !== 1700000000123) throw new Error("time response");
  const failure = await client.incomplete().then(() => null, (e: unknown) => e);
  if (!(failure instanceof TypeError) || failure.message !== "missing required field: testTimeEntry.at") throw new Error("incomplete response: " + failure);
  check(validatetestTimes(JSON.parse(%[1]q)), "validator");
  if (validatetestTimes({ ...JSON.parse(%[1]q), at: 0.0005 }).at.getTime() !== 1) throw new Error("validator rounding");
  if (JSON.stringify(validatetestTimeList([-1.5, 0.001]).map(ms)) !== "[-1500,1]") throw new Error("list validator");
  if (validateTime(1.5).getTime() !== 1500 || validateDuration(-1.5) !== -1.5) throw new Error("time validators");
}
main().catch((e) => { console.error(e); throw e; });
`, payload), server.URL)
	})
	t.Run("Kotlin", func(t *testing.T) {
		t.Parallel()
		root := generate(t, Kotlin)
		dir := filepath.Join(root, "kotlin", "src", "main", "kotlin", "timecheck")
		writeSource(t, dir, "Runtime.kt", `package timecheck
import kotlin.time.Duration.Companion.microseconds
import kotlin.time.Duration.Companion.milliseconds
import kotlin.time.Instant
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
fun main(args: Array<String>) = runBlocking {
    fun at(ms: Long) = Instant.fromEpochMilliseconds(ms)
    val half = 500.microseconds
    val http = okhttp3.OkHttpClient()
    try {
        val client = ApiClient(baseURL = args[0], httpClient = http)
        val want = testTimes(at = at(1700000000123), took = 1500.milliseconds, expires = null, presence = JSONPresence.Value(at(3)), list = listOf(at(-1500), at(0), at(1)), maybe = listOf(null, at(-1)), byName = mapOf("a" to at(1000)), spans = mapOf("a" to (-1).milliseconds), entry = testTimeEntry(at = at(1)), entries = listOf(testTimeEntry(at = at(2))))
        // Each sub-millisecond part rounds half away from zero.
        val sent = want.copy(at = at(1700000000123) - half, took = 1500.milliseconds - half, list = listOf(at(-1500) + half, at(0) + half - 1.microseconds, at(1) - half), spans = mapOf("a" to -half))
        check(client.echo(sent) == want) { "response" }
        check(client.entries() == listOf(testTimeEntry(at = at(-1500)))) { "array response" }
        check(client.list(listOf(at(-1500), at(1) - half)) == listOf(at(-1500), at(1))) { "list response" }
        check(client.now(testTimeQueryQuery(since = at(1700000000123) - half, took = (-1500).milliseconds - half + 1.microseconds)) == at(1700000000123)) { "time response" }
        var span: kotlin.time.Duration? = null
        check(client.ticks(onSpan = { span = it }).first() == at(1500) && span == (-1500).milliseconds) { "events" }
        check(Json.decodeFromString(testTimeEntry.serializer(), """{"at":0.0005}""").at == at(1)) { "rounding" }
        check(Json.decodeFromString(testTimeEntry.serializer(), """{"at":-0.0005}""").at == at(-1)) { "negative rounding" }
    } finally {
        http.dispatcher.executorService.shutdown()
        http.connectionPool.evictAll()
    }
}
`)
		runKotlin(t, dir, "timecheck.RuntimeKt", []string{"ApiClient.kt", "Types.kt", "Runtime.kt"}, server.URL)
	})
	t.Run("Swift", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS != "linux" {
			t.Skip("the fixture supplies Linux byte transport")
		}
		root := generate(t, Swift)
		dir := filepath.Join(root, "swift", "Sources", "TimeSDKV1")
		writeSource(t, dir, "Runtime.swift", `import Foundation
@main struct Run {
 static func main() async throws {
  func at(_ ms: Double) -> Date { Date(timeIntervalSince1970: ms / 1000) }
  let client = ApiClient(baseURL: CommandLine.arguments[1])
  let sent = testTimes(at: at(1700000000123), took: 1.5, expires: nil, optional: nil, presence: .value(at(3)), list: [at(-1500), at(0), at(1)], maybe: [nil, at(-1)], byName: ["a": at(1000)], spans: ["a": -0.001], entry: testTimeEntry(at: at(1)), entries: [testTimeEntry(at: at(2))])
  let got = try await client.echo(req: sent)
  guard got.at == sent.at, got.took == 1.5, got.expires == nil, got.optional == nil, case .value(let presence) = got.presence, presence == at(3), got.list == sent.list, got.maybe == sent.maybe, got.byName == sent.byName, got.spans == sent.spans, got.entry.at == at(1), got.entries.map(\.at) == [at(2)] else { fatalError("response \(got)") }
  let entries = try await client.entries()
  guard entries.map(\.at) == [at(-1500)] else { fatalError("array response") }
  guard try await client.list(req: [at(-1500), at(1)]) == [at(-1500), at(1)] else { fatalError("list response") }
  guard try await client.now(query: testTimeQueryQuery(since: at(1700000000123), took: -1.5)) == at(1700000000123) else { fatalError("time response") }
  // The fixture transport serves no SSE route of this server; ticks decodes
  // with the decoder of now.
  _ = client.ticks(onSpan: { _ in })
  // Each Date is in seconds since the Unix epoch, whatever the date strategy.
  let decoder = JSONDecoder(); decoder.dateDecodingStrategy = .iso8601
  guard try decoder.decode(testTimeEntry.self, from: Data(#"{"at":0.0005}"#.utf8)).at == at(1) else { fatalError("rounding") }
 }
}
`)
		runSwift(t, dir, []string{"ApiClient.swift", "Types.swift", "Runtime.swift", swiftTransport(t)}, server.URL)
	})
}

// testMCPClients exercises a generic JSON-RPC route whose request and response
// fields are optional (presence) or required.
func testMCPClients(t *testing.T) {
	t.Parallel()
	params, err := json.Marshal(struct {
		Meta mcpschematest.RequestMeta `json:"_meta"`
	}{Meta: mcpschematest.RequestMeta{ProtocolVersion: "2026-07-28", ClientInfo: mcpschematest.Implementation{Name: "client", Version: "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	request, err := json.Marshal(mcpschematest.JSONRPCRequest{JSONRPC: "2.0", ID: jsontext.Value("1"), Method: mcpschematest.MethodDiscovery, Params: params})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		lang     Language
		required bool
	}{{"TypeScript", TypeScript, false}, {"Kotlin presence", Kotlin, false}, {"Kotlin required", Kotlin, true}, {"Swift", Swift, false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			typ := reflect.TypeFor[mcpschematest.JSONRPCRequest]()
			cfg := apispec.Config[string]{SDKPackagePaths: []string{typ.PkgPath()}, KotlinPackage: "mcpcheck", ExtraSeeds: []reflect.Type{reflect.TypeFor[mcpschematest.JSONRPCNotification](), reflect.TypeFor[mcpschematest.RequestMeta](), reflect.TypeFor[mcpschematest.ServerDiscoverResult]()},
				SpecialTypes: []apispec.SpecialType{{Type: reflect.TypeFor[jsontext.Value](), TSType: "unknown", KTType: "JsonElement", SwiftType: "JSONValue", DocType: "JSONValue", TSValidate: "%[1]s"}, {Type: reflect.TypeFor[any](), TSType: "unknown", KTType: "JsonElement", SwiftType: "JSONValue", DocType: "JSONValue", TSValidate: "%[1]s"}},
				ErrorModel:   apispec.ClientErrorModel{TypeName: "JSONRPCResponse", TSCodeExpr: `String(err.error?.code ?? "UNKNOWN")`, TSMessageExpr: `err.error?.message ?? ""`, TSDetailsExpr: "undefined", KTCodeExpr: `err.error?.code?.toString() ?: "UNKNOWN"`, KTMessageExpr: `err.error?.message ?: ""`, KTDetailsExpr: "null", SwiftCodeExpr: `String(errResp.error?.code ?? 0)`, SwiftMessageExpr: `errResp.error?.message ?? ""`, SwiftDetailsExpr: "nil"},
				Routes:       []apispec.Route{{Name: "mcp", Method: "POST", Path: "", Req: typ, Resp: reflect.TypeFor[mcpschematest.JSONRPCResponse](), HeadersArg: true}},
			}
			if tc.required {
				cfg.Routes[0].Req = reflect.TypeFor[mcpschematest.RequiredRequest]()
				cfg.Routes[0].Resp = reflect.TypeFor[mcpschematest.RequiredResponse]()
				cfg.ErrorModel.TypeName = "RequiredResponse"
			}
			api := NewAPI(root, "MCPSDK", NewVersion("v1", filepath.Join("testdata", "mcpschematest"), cfg))
			api.Languages = []Language{tc.lang}
			if err := api.Generate(); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/empty-stream" {
					body, err := io.ReadAll(r.Body)
					if err != nil || r.Method != http.MethodPost || len(body) != 0 {
						t.Errorf("empty stream request: method %s, body %q, err %v", r.Method, body, err)
						http.Error(w, "invalid request", http.StatusBadRequest)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					if _, err := fmt.Fprint(w, "data: empty-ok\n\n"); err != nil {
						t.Error(err)
						return
					}
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Error(err)
						return
					}
					<-r.Context().Done()
					return
				}
				if r.Header.Get("Mcp-Method") != "server/discover" || r.Header.Get("Mcp-Protocol-Version") != "2026-07-28" {
					t.Errorf("invalid headers: %v", r.Header)
					http.Error(w, "headers", http.StatusBadRequest)
					return
				}
				var request mcpschematest.JSONRPCRequest
				if err := json.UnmarshalRead(r.Body, &request); err != nil {
					t.Errorf("decode request: %v", err)
					http.Error(w, "invalid", http.StatusBadRequest)
					return
				}
				var params struct {
					Meta mcpschematest.RequestMeta `json:"_meta"`
				}
				if err := json.Unmarshal(request.Params, &params); err != nil || request.JSONRPC != "2.0" || request.Method != mcpschematest.MethodDiscovery || len(request.ID) == 0 || string(request.ID) == "null" || params.Meta.ProtocolVersion != "2026-07-28" || params.Meta.ClientInfo.Name == "" {
					t.Errorf("invalid request: %#v, params %#v, err %v", request, params, err)
					http.Error(w, "request", http.StatusBadRequest)
					return
				}
				if r.Header.Get("Accept") == "text/event-stream" {
					w.Header().Set("Content-Type", "text/event-stream")
					payload, err := json.Marshal(mcpschematest.JSONRPCNotification{JSONRPC: "2.0", Method: "notification"})
					if err != nil {
						t.Error(err)
						return
					}
					if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
						t.Error(err)
						return
					}
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Error(err)
						return
					}
					<-r.Context().Done()
					return
				}
				if err := json.MarshalWrite(w, mcpschematest.JSONRPCResponse{JSONRPC: "2.0", ID: request.ID, Result: mcpschematest.ServerDiscoverResult{Instructions: "ready"}}); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(server.Close)
			requestFile := filepath.Join(root, "request.json")
			if err := os.WriteFile(requestFile, request, 0o600); err != nil {
				t.Fatal(err)
			}
			switch tc.lang {
			case TypeScript:
				source, err := os.ReadFile(filepath.Join("testdata", "MCPClient.ts"))
				if err != nil {
					t.Fatal(err)
				}
				runTypeScript(t, filepath.Join(root, "ts", "v1"), string(source), server.URL, requestFile)
			case Kotlin:
				dir := filepath.Join(root, "kotlin", "src", "main", "kotlin", "mcpcheck")
				data, err := os.ReadFile(filepath.Join("testdata", "MCPClient.kt"))
				if err != nil {
					t.Fatal(err)
				}
				source := string(data)
				if tc.required {
					source = strings.ReplaceAll(source, "JSONRPCRequest", "RequiredRequest")
				}
				writeSource(t, dir, "MCPClient.kt", source)
				runKotlin(t, dir, "mcpcheck.MCPClientKt", []string{"ApiClient.kt", "Types.kt", "MCPClient.kt"}, server.URL, requestFile)
			case Swift:
				if runtime.GOOS != "linux" {
					t.Skip("fixture transport targets Linux")
				}
				fixture, err := filepath.Abs(filepath.Join("testdata", "MCPClient.swift"))
				if err != nil {
					t.Fatal(err)
				}
				runSwift(t, filepath.Join(root, "swift", "Sources", "MCPSDKV1"), []string{"ApiClient.swift", "Types.swift", fixture, swiftTransport(t)}, server.URL, requestFile)
			}
		})
	}
}

// testSSEClients covers named and plain event dispatch, framing, reconnection,
// and cancellation of generated streams.
func testSSEClients(t *testing.T) {
	t.Parallel()
	event := reflect.TypeFor[testSDKEvent]()
	named := []apispec.SSEEvent{
		{Name: "checkpoint", Handler: "onCheckpoint", Resp: reflect.TypeFor[testSSECheckpoint]()},
		{Name: "stats", Handler: "onStats", Resp: event},
		{Name: "reset", Handler: "onReset", Resp: reflect.TypeFor[testSSEReset]()},
		{Name: "error", Handler: "onHistoryError", Resp: reflect.TypeFor[testSSEError]()},
		{Name: "ready", Handler: "onReady"},
	}
	t.Run("TypeScript", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		cfg := apispec.Config[string]{
			SDKPackagePaths: []string{event.PkgPath()},
			ExtraSeeds:      []reflect.Type{reflect.TypeFor[testGeneratedErrorResponse]()},
			ErrorModel:      apispec.ClientErrorModel{TypeName: "testGeneratedErrorResponse", TSDetailsExpr: "undefined"},
			ClientScopes:    []apispec.ClientScope{{Name: "workspace", PathPrefix: "/workspaces/{wsID}", Parameter: "wsID"}},
			Routes: []apispec.Route{
				{Name: "events", Path: "/workspaces/{wsID}/items/{id}/events", Resp: event, IsSSE: true, QueryParams: []string{"cursor", "filter"}, SSEEvents: []apispec.SSEEvent{
					named[0], named[1], named[2], named[4],
					{Name: "error", Handler: "onControlError"},
					{Name: "failure", Handler: "onFailure", Resp: reflect.TypeFor[testSSEError]()},
				}},
				{Name: "rootEvents", Path: "/events", Resp: event, IsSSE: true, QueryParams: []string{"cursor"}},
				{Name: "rawEvents", Path: "/raw-events", Resp: event, IsSSE: true},
			},
		}
		api := NewAPI(root, "FixtureSDK", NewVersion("v1", ".", cfg))
		api.Languages = []Language{TypeScript}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		runTypeScript(t, filepath.Join(root, "ts", "v1"), `import { createApiClient } from "./api.gen";
class Source extends EventTarget {
  constructor(readonly url: string) { super(); }
}

globalThis.EventSource = Source as unknown as typeof EventSource;
function check(ok: boolean): void { if (!ok) throw new Error("SSE contract failed"); }
const client = createApiClient(async () => { throw new Error("unexpected JSON request"); });
const value = "a +&=/#?%雪";
let messages = 0, ready = 0, failures = 0, errors = 0, controlErrors = 0;
const controls: string[] = [];
const handlers = {
  onMessage: (event: { kind: string }) => { check(event.kind === "update"); messages++; controls.push("message"); },
  onCheckpoint: (event: { cursor: string }) => { check(event.cursor === "next"); controls.push("checkpoint"); },
  onStats: (event: { kind: string }) => { check(event.kind === "stats"); controls.push("stats"); },
  onReset: (event: { bootstrapURL: string }) => { check(event.bootstrapURL === "/bootstrap"); controls.push("reset"); },
  onReady: () => { ready++; },
  onControlError: () => { controlErrors++; },
  onFailure: (event: { message: string }) => { check(event.message === "expired"); failures++; },
  onError: (_error: unknown) => { errors++; },
};
const source = client.workspace(value).events(value, value, "", handlers);
check(source instanceof Source);
const url = new URL(source.url, "https://example.test");
check(url.pathname === "/workspaces/" + encodeURIComponent(value) + "/items/" + encodeURIComponent(value) + "/events");
check(url.searchParams.get("cursor") === value && url.searchParams.get("filter") === "");
check(url.searchParams.size === 2 && url.hash === "");
source.dispatchEvent(new MessageEvent("checkpoint", { data: JSON.stringify({cursor: "next"}), lastEventId: "next" }));
source.dispatchEvent(new MessageEvent("message", { data: JSON.stringify({kind: "update"}) }));
source.dispatchEvent(new MessageEvent("stats", { data: JSON.stringify({kind: "stats"}) }));
source.dispatchEvent(new MessageEvent("reset", { data: JSON.stringify({bootstrapURL: "/bootstrap"}) }));
source.dispatchEvent(new MessageEvent("ready", { data: "" }));
source.dispatchEvent(new MessageEvent("failure", { data: JSON.stringify({message: "expired"}) }));
source.dispatchEvent(new MessageEvent("message", { data: "not JSON" }));
check(messages === 1 && ready === 1 && failures === 1 && errors === 1);
check(controls.join(",") === "checkpoint,message,stats,reset");
source.dispatchEvent(new Event("error"));
check(controlErrors === 0 && errors === 1);
source.dispatchEvent(new MessageEvent("error", { data: "" }));
check(controlErrors === 1 && errors === 1);
source.dispatchEvent(new MessageEvent("error", { data: 42 }));
check(controlErrors === 1);
const callbackFailure = new Error("callback failure");
const callbackErrors: unknown[] = [];
const callbacks = client.workspace(value).events(value, value, "", {
  ...handlers,
  onMessage: () => { throw callbackFailure; },
  onCheckpoint: () => { throw callbackFailure; },
  onReady: () => { throw callbackFailure; },
  onControlError: () => { throw callbackFailure; },
  onError: (error: unknown) => { callbackErrors.push(error); },
});
callbacks.dispatchEvent(new MessageEvent("message", { data: JSON.stringify({kind: "update"}) }));
callbacks.dispatchEvent(new MessageEvent("checkpoint", { data: JSON.stringify({cursor: "next"}) }));
callbacks.dispatchEvent(new MessageEvent("ready", { data: "" }));
callbacks.dispatchEvent(new Event("error"));
check(callbackErrors.length === 3);
callbacks.dispatchEvent(new MessageEvent("error", { data: "" }));
check(callbackErrors.length === 4 && callbackErrors.every(error => error === callbackFailure));
check(new URL(client.rootEvents(value, handlers).url, "https://example.test").searchParams.get("cursor") === value);
check(client.rootEvents("", handlers).url === "/events?cursor=");
check(client.rawEvents(handlers).url === "/raw-events");
// @ts-expect-error A configured scalar query argument is required.
if (false) client.rootEvents(handlers);
// @ts-expect-error Queries do not add arguments to routes without QueryParams.
if (false) client.rawEvents("", handlers);
`)
	})
	t.Run("Kotlin", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		cfg := apispec.Config[string]{
			SDKPackagePaths: []string{event.PkgPath()},
			KotlinPackage:   "nativecheck",
			ErrorModel:      apispec.ClientErrorModel{TypeName: "testSSEError", KTCodeExpr: `"UNKNOWN"`, KTMessageExpr: "err.message", KTDetailsExpr: "null"},
			Routes: []apispec.Route{
				{Name: "events", Path: "/events", Resp: event, IsSSE: true, QueryParams: []string{"cursor"}, SSEEvents: named},
				{Name: "plainEvents", Path: "/events/plain", Resp: event, IsSSE: true, QueryParams: []string{"cursor"}},
				{Name: "getEvent", Method: "GET", Path: "/event", Resp: event},
			},
		}
		api := NewAPI(root, "FixtureSDK", NewVersion("v1", ".", cfg))
		api.Languages = []Language{Kotlin}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		fixture, err := filepath.Abs(filepath.Join("testdata", "SSEStreamTest.kt"))
		if err != nil {
			t.Fatal(err)
		}
		runKotlin(t, filepath.Join(root, "kotlin", "src", "main", "kotlin", "nativecheck"), "nativecheck.SSEStreamTestKt", []string{"ApiClient.kt", "Types.kt", fixture})
	})
	t.Run("Swift", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS != "linux" {
			t.Skip("fixture supplies the Linux FoundationNetworking byte transport")
		}
		root := t.TempDir()
		cfg := apispec.Config[string]{
			SDKPackagePaths: []string{event.PkgPath()},
			ExtraSeeds:      []reflect.Type{reflect.TypeFor[Task](), reflect.TypeFor[Error]()},
			ErrorModel:      apispec.ClientErrorModel{TypeName: "testSSEError", SwiftCodeExpr: `"UNKNOWN"`, SwiftMessageExpr: "errResp.message", SwiftDetailsExpr: "nil"},
			Routes: []apispec.Route{
				{Name: "events", Path: "/events", Resp: event, IsSSE: true, QueryParams: []string{"cursor"}, SSEEvents: named},
				{Name: "plainEvents", Path: "/events/plain", Resp: event, IsSSE: true, QueryParams: []string{"cursor"}},
			},
		}
		api := NewAPI(root, "FixtureSDK", NewVersion("v1", ".", cfg))
		api.Languages = []Language{Swift}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(root, "swift", "Sources", "FixtureSDKV1")
		// Compile the fixture in the client's source scope to verify private policy
		// without widening the generated SDK's visibility for tests.
		client, err := os.ReadFile(filepath.Join(dir, "ApiClient.swift")) //nolint:gosec // The path is inside this test's temporary directory.
		if err != nil {
			t.Fatal(err)
		}
		fixture, err := os.ReadFile(filepath.Join("testdata", "SSEStreamTest.swift"))
		if err != nil {
			t.Fatal(err)
		}
		writeSource(t, dir, "Runtime.swift", string(client)+"\n"+string(fixture))
		runSwift(t, dir, []string{"Runtime.swift", "Types.swift", swiftTransport(t)})
	})
}

// requestIDRE and requestKeyRE match 16 random bytes in unpadded base64url, the key quoted.
var (
	requestIDRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)
	requestKeyRE = regexp.MustCompile(`^"[A-Za-z0-9_-]{22}"$`)
)

// testTypedQueryClients sends typed queries, container roots, and byte roots
// from each generated client to a server that checks request encoding and headers.
func testTypedQueryClients(t *testing.T) {
	t.Parallel()
	for _, lang := range []Language{Kotlin, Swift, TypeScript} {
		t.Run(string(lang), func(t *testing.T) {
			t.Parallel()
			// The clients decode errors with the default model, apidto's format
			// with typed codes.
			cfg := apispec.Config[testGeneratedErrorCode]{
				SDKPackagePaths: []string{reflect.TypeFor[testQueryInput]().PkgPath()},
				KotlinPackage:   "querycheck",
				APIDocTitle:     "Typed query fixture",
				ErrorCodes:      []apispec.ErrorCodeSpec[testGeneratedErrorCode]{{Code: testGeneratedCodeBadRequest, Status: 400}, {Code: testGeneratedCodeUnknown, Status: 500}},
				SpecialTypes:    []apispec.SpecialType{{Type: reflect.TypeFor[testQueryIDs](), TSType: "string", KTType: "String", SwiftType: "String", DocType: "string", JSONSchema: `{"type": "string", "pattern": "^[a-z]+(,[a-z]+)*$"}`}, {Type: reflect.TypeFor[testQueryScalar](), TSType: "string", KTType: "String", SwiftType: "String", DocType: "string"}},
				Routes: []apispec.Route{
					{Name: "list", Method: "GET", Path: "/items/{queryPath}", Query: reflect.TypeFor[testQueryInput](), Resp: reflect.TypeFor[testSDKEvent]()},
					{Name: "update", Method: "POST", Path: "/items", Query: reflect.TypeFor[testQueryInput](), Req: reflect.TypeFor[testSDKEvent](), Resp: reflect.TypeFor[testSDKEvent](), HeadersArg: true},
					{Name: "emptyPost", Method: "POST", Path: "/empty", Resp: reflect.TypeFor[testSDKEvent]()},
					{Name: "overrideHeaders", Method: "POST", Path: "/override", Req: reflect.TypeFor[testSDKEvent](), Resp: reflect.TypeFor[testSDKEvent](), HeadersArg: true},
					{Name: "reuse", Method: "POST", Path: "/reuse", Query: reflect.TypeFor[testQueryInput](), Req: reflect.TypeFor[testQueryInput](), Resp: reflect.TypeFor[testSDKEvent]()},
					{Name: "rootList", Method: "POST", Path: "/root-list", Req: reflect.TypeFor[testRootList](), Resp: reflect.TypeFor[testRootList]()},
					{Name: "rootMap", Method: "POST", Path: "/root-map", Req: reflect.TypeFor[testRootMap](), Resp: reflect.TypeFor[testRootMap]()},
					{Name: "rootBytes", Method: "POST", Path: "/root-bytes", Req: reflect.TypeFor[testRootBytes](), Resp: reflect.TypeFor[testRootBytes]()},
					{Name: "rootBytesHeaders", Method: "GET", Path: "/root-bytes-headers", Resp: reflect.TypeFor[testRootBytes](), HeadersArg: true},
					{Name: "queryOnlyEmpty", Method: "GET", Path: "/query-only-empty", Query: reflect.TypeFor[testStructOnlyQuery](), Resp: reflect.TypeFor[testSDKEvent]()},
					{Name: "queryOnlyValue", Method: "GET", Path: "/query-only-value", Query: reflect.TypeFor[testStructOnlyQuery](), Resp: reflect.TypeFor[testSDKEvent]()},
					{Name: "rootNestedBytes", Method: "POST", Path: "/root-nested", Req: reflect.TypeFor[testRootNestedBytes](), Resp: reflect.TypeFor[testRootNestedBytes]()},
					{Name: "rootBytesMap", Method: "POST", Path: "/root-bytes-map", Req: reflect.TypeFor[testRootBytesMap](), Resp: reflect.TypeFor[testRootBytesMap]()},
					{Name: "rootArray", Method: "GET", Path: "/root-array", Resp: reflect.TypeFor[testSDKEvent](), IsArray: true},
					{Name: "rateLimited", Method: "GET", Path: "/rate-limited", Resp: reflect.TypeFor[testSDKEvent]()},
					{Name: "failed", Method: "GET", Path: "/failed", Resp: reflect.TypeFor[testSDKEvent](), HeadersArg: true},
					{Name: "events", Path: "/events", Query: reflect.TypeFor[testQueryInput](), Resp: reflect.TypeFor[testSDKEvent](), IsSSE: true},
					{Name: "namedEvents", Path: "/events/named", Query: reflect.TypeFor[testQueryInput](), Resp: reflect.TypeFor[testSDKEvent](), IsSSE: true, SSEEvents: []apispec.SSEEvent{{Name: "ready", Handler: "onReady"}}},
				},
			}
			// DTO names that shadow platform declarations must still compile.
			if lang == Kotlin {
				type Pair struct{}
				cfg.ExtraSeeds = append(cfg.ExtraSeeds, reflect.TypeFor[Pair]())
			}
			if lang == Swift {
				type NSNumber struct{}
				type JSONSerialization struct{}
				type NSNull struct{}
				type CharacterSet struct{}
				type CFGetTypeID struct{}
				type CFBooleanGetTypeID struct{}
				type Encodable struct{}
				cfg.ExtraSeeds = append(cfg.ExtraSeeds, reflect.TypeFor[NSNumber](), reflect.TypeFor[JSONSerialization](), reflect.TypeFor[NSNull](), reflect.TypeFor[CharacterSet](), reflect.TypeFor[CFGetTypeID](), reflect.TypeFor[CFBooleanGetTypeID](), reflect.TypeFor[Encodable]())
			}
			root := t.TempDir()
			api := NewAPI(root, "QuerySDK", NewVersion("v1", ".", cfg))
			api.Languages = []Language{lang}
			if err := api.Generate(); err != nil {
				t.Fatal(err)
			}
			var idsMu sync.Mutex
			ids := map[string]struct{}{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wantAccept := []string{"application/json"}
				var wantContentType []string
				if r.Method == http.MethodPost && r.URL.Path != "/empty" && r.URL.Path != "/events/empty" {
					wantContentType = []string{"application/json"}
				}
				if strings.HasPrefix(r.URL.Path, "/events") {
					wantAccept = []string{"text/event-stream"}
				}
				if r.URL.Path == "/override" {
					wantAccept = []string{"application/vnd.fixture.response+json"}
				}
				if r.URL.Path == "/override" || r.URL.Path == "/events/write" {
					wantContentType = []string{"application/vnd.fixture.request+json"}
				}
				for name, want := range (http.Header{
					"Accept":        wantAccept,
					"Content-Type":  wantContentType,
					"Authorization": {"Bearer fixture"},
				}) {
					if got := r.Header.Values(name); !slices.Equal(want, got) {
						t.Errorf("%s %s: %s = %q; want %q", r.Method, r.URL.Path, name, got, want)
					}
				}
				// Each call carries a new X-Request-ID, and a write also a new quoted Idempotency-Key.
				// The caller of /failed overrides the X-Request-ID with one that the server replaces.
				switch r.URL.Path {
				case "/failed", "/override":
					if got := r.Header.Values("X-Request-ID"); !slices.Equal(got, []string{"caller id"}) {
						t.Errorf("%s: X-Request-ID %q; want the caller's", r.URL.Path, got)
					}
					if r.URL.Path == "/override" {
						if got := r.Header.Values("Idempotency-Key"); !slices.Equal(got, []string{`"caller key"`}) {
							t.Errorf("%s: Idempotency-Key %q; want the caller's", r.URL.Path, got)
						}
					}
				default:
					if strings.HasPrefix(r.URL.Path, "/events") {
						if got := r.Header.Values("X-Request-ID"); len(got) != 1 || !requestIDRE.MatchString(got[0]) {
							t.Errorf("%s: X-Request-ID %q; want a 22-character base64url ID", r.URL.Path, got)
						}
						break
					}
					id, key := r.Header.Get("X-Request-ID"), r.Header.Get("Idempotency-Key")
					write := r.Method != http.MethodGet
					idsMu.Lock()
					wantKey := regexp.MustCompile(`^$`)
					if write {
						wantKey = requestKeyRE
					}
					_, seenID := ids[id]
					_, seenKey := ids[key]
					if len(r.Header.Values("X-Request-ID")) != 1 || !requestIDRE.MatchString(id) || seenID || !wantKey.MatchString(key) || len(r.Header.Values("Idempotency-Key")) > 1 || (write && seenKey) {
						t.Errorf("%s %s: X-Request-ID %q, Idempotency-Key %q; want new 22-character base64url IDs, the key quoted and on writes only", r.Method, r.URL.Path, id, key)
					}
					ids[id], ids[key] = struct{}{}, struct{}{}
					idsMu.Unlock()
				}
				switch r.URL.Path {
				case "/empty", "/events/empty", "/events/json", "/events/write", "/override":
					want := ""
					if r.URL.Path != "/empty" && r.URL.Path != "/events/empty" {
						want = `{"kind":"request"}`
					}
					if got, err := io.ReadAll(io.LimitReader(r.Body, int64(len(want)+1))); r.Method != http.MethodPost || err != nil || string(got) != want {
						t.Errorf("%s %s: body %q, %v; want POST with %q", r.Method, r.URL.Path, got, err, want)
					}
					if strings.HasPrefix(r.URL.Path, "/events") {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = w.Write([]byte("data: listed\n\n"))
					} else {
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"kind":"listed"}`))
					}
					return
				}
				if r.URL.Path == "/failed" {
					apidto.RequestIDHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						e := apidto.Error[testGeneratedErrorCode]{Status: http.StatusBadRequest, Code: testGeneratedCodeBadRequest, Message: "bad item", Details: map[string]any{"id": "x"}, Cause: errors.New("internal")}
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(e.Status)
						if err := json.MarshalWrite(w, e.Response(r.Header.Get("X-Request-ID"))); err != nil {
							t.Errorf("encode error: %v", err)
						}
					})).ServeHTTP(w, r)
					return
				}
				if r.URL.Path == "/rate-limited" {
					// A plain-text body, not the error model, as a proxy or rate limiter sends.
					w.Header().Set("Retry-After", "7")
					http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
					return
				}
				if strings.HasPrefix(r.URL.Path, "/root-") {
					if r.URL.Path == "/root-bytes-headers" {
						if r.Header.Get("X-Test") != "expected" {
							t.Error("missing header")
							http.Error(w, "bad header", http.StatusBadRequest)
							return
						}
						if err := json.MarshalWrite(w, testRootBytes{0, 1, 255}); err != nil {
							t.Errorf("encode bytes: %v", err)
						}
						return
					}
					var value any
					switch r.URL.Path {
					case "/root-list":
						value = new(testRootList)
					case "/root-map":
						value = new(testRootMap)
					case "/root-bytes":
						value = new(testRootBytes)
					case "/root-nested":
						value = new(testRootNestedBytes)
					case "/root-bytes-map":
						value = new(testRootBytesMap)
					case "/root-array":
						value = new([]testSDKEvent)
					}
					if r.Method == http.MethodPost {
						if err := json.UnmarshalRead(r.Body, value); err != nil {
							t.Errorf("root body: %v", err)
							http.Error(w, "invalid", http.StatusBadRequest)
							return
						}
					}
					if err := json.MarshalWrite(w, value); err != nil {
						t.Errorf("encode root: %v", err)
					}
					return
				}
				want := url.Values{"limit": {"0"}, "unread_only": {"false"}, "q": {"a +&雪"}, "ids": {"a,b"}}
				switch r.URL.Path {
				case "/query-only-empty":
					want = url.Values{}
				case "/query-only-value":
					want = url.Values{"since": {"x"}}
				case "/items/blank":
					want.Set("q", "")
				case "/items/empty":
					want = url.Values{}
				}
				if diff := cmp.Diff(want, r.URL.Query()); diff != "" || r.URL.ForceQuery {
					t.Errorf("%s query (-want +got): %s; trailing query delimiter: %v", r.URL.Path, diff, r.URL.ForceQuery)
					http.Error(w, "bad query", http.StatusBadRequest)
					return
				}
				switch {
				case r.URL.Path == "/reuse":
					var body map[string]any
					if err := json.UnmarshalRead(r.Body, &body); err != nil {
						t.Errorf("decode reuse body: %v", err)
						http.Error(w, "bad body", http.StatusBadRequest)
						return
					}
					for _, key := range []string{"limit", "unread", "text", "ids"} {
						value, present := body[key]
						if !present || value != nil {
							t.Errorf("body field %s = %v, present %v", key, value, present)
							http.Error(w, "bad body", http.StatusBadRequest)
							return
						}
					}
					if body["extra"] != "body" {
						t.Errorf("bad reuse body: %v", body)
						http.Error(w, "bad body", http.StatusBadRequest)
						return
					}
				case r.Method == http.MethodPost:
					var body testSDKEvent
					if err := json.UnmarshalRead(r.Body, &body); err != nil || body.Kind != "request" || r.Header.Get("X-Test") != "expected" {
						t.Errorf("body/headers: %v, %+v, %v", err, body, r.Header)
						http.Error(w, "bad body", http.StatusBadRequest)
						return
					}
				case r.ContentLength > 0:
					t.Error("GET query sent a JSON body")
				}
				if strings.HasPrefix(r.URL.Path, "/events") {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("data: {\"kind\":\"listed\"}\n\n"))
				} else {
					_, _ = w.Write([]byte(`{"kind":"listed"}`))
				}
			}))
			t.Cleanup(server.Close)
			switch lang {
			case TypeScript:
				source, err := os.ReadFile(filepath.Join("testdata", "QueryClient.ts"))
				if err != nil {
					t.Fatal(err)
				}
				runTypeScript(t, filepath.Join(root, "ts", "v1"), string(source), server.URL)
			case Kotlin:
				fixture, err := filepath.Abs(filepath.Join("testdata", "QueryClient.kt"))
				if err != nil {
					t.Fatal(err)
				}
				runKotlin(t, filepath.Join(root, "kotlin", "src", "main", "kotlin", "querycheck"), "querycheck.QueryClientKt", []string{"ApiClient.kt", "Types.kt", fixture}, server.URL)
			case Swift:
				if runtime.GOOS != "linux" {
					t.Skip("query fixture supplies Linux byte transport")
				}
				fixture, err := filepath.Abs(filepath.Join("testdata", "QueryClient.swift"))
				if err != nil {
					t.Fatal(err)
				}
				runSwift(t, filepath.Join(root, "swift", "Sources", "QuerySDKV1"), []string{"ApiClient.swift", "Types.swift", fixture, filepath.Join(filepath.Dir(fixture), "HTTPTransport.swift")}, server.URL)
			}
		})
	}
}

func writeSource(t *testing.T, dir, name, source string) {
	// #nosec G703 -- Sources are written only under the test's private generated output.
	if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runTypeScript compiles source as a consumer of the generated client in dir
// and runs it with node, returning its output.
func runTypeScript(t *testing.T, dir, source string, args ...string) string {
	writeSource(t, dir, "consumer.ts", source)
	out := t.TempDir()
	runCommands(t, dir, sdkCommand(t, "tsc", "--ignoreConfig", "--strict", "--target", "ES2022", "--module", "commonjs", "--outDir", out, "consumer.ts"))
	cmd := sdkCommand(t, "node", append([]string{filepath.Join(out, "consumer.js")}, args...)...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, output)
	}
	return string(output)
}

// runKotlin compiles sources in dir with the generated client and runs class.
func runKotlin(t *testing.T, dir, class string, sources []string, args ...string) {
	cp, plugin := kotlinToolchain(t)
	jar := filepath.Join(t.TempDir(), "runtime.jar")
	runCommands(t, dir,
		sdkCommand(t, "kotlinc", append(append([]string{"-cp", cp, "-Xplugin=" + plugin}, sources...), "-include-runtime", "-d", jar)...),
		sdkCommand(t, "java", append([]string{"-cp", jar + string(os.PathListSeparator) + cp, class}, args...)...))
}

// runSwift compiles sources in dir into an executable and runs it.
func runSwift(t *testing.T, dir string, sources []string, args ...string) {
	skipWithoutSwift(t)
	binary := filepath.Join(t.TempDir(), "runtime")
	runCommands(t, dir,
		sdkCommand(t, "swiftc", append(append([]string{"-swift-version", "5", "-parse-as-library"}, sources...), "-o", binary)...),
		exec.CommandContext(t.Context(), binary, args...))
}
