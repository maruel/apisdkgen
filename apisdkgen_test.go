// Tests for package generation, validation, verification, and release compatibility.

package apisdkgen

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/google/go-cmp/cmp"
	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/apisdkgen/apispec"
	"github.com/maruel/apisdkgen/testdata/mcpschematest"
)

// testOpenAPIState reports an item's lifecycle.
type testOpenAPIState string

const (
	// testOpenAPIStateReady means the item accepts changes.
	testOpenAPIStateReady testOpenAPIState = "ready" //nolint:unused // The generator reads the enum from source.
	// testOpenAPIStateDone means the item is
	// read-only.
	testOpenAPIStateDone testOpenAPIState = "done" //nolint:unused // The generator reads the enum from source.
)

// testOpenAPIBase holds metadata promoted into each item.
type testOpenAPIBase struct {
	// ID identifies the item.
	ID string `json:"id"`
}

// testOpenAPIItem is one stored item.
type testOpenAPIItem struct {
	testOpenAPIBase

	// State selects the lifecycle
	// stage, a | b.
	//
	// # Stages
	//
	// Values:
	//   - ready
	//   - done
	//
	// See [RFC 9110].
	//
	//	stage := a | b
	//		if <x>
	//
	// Empty means ready.
	//
	// [RFC 9110]: https://www.rfc-editor.org/rfc/rfc9110
	State   testOpenAPIState  `json:"state"`
	Count   int32             `json:"count"`
	Size    uint64            `json:"size,omitzero"`
	Ratio   float64           `json:"ratio"`
	Tags    []string          `json:"tags"`
	Labels  map[string]string `json:"labels,omitempty"`
	Origin  *testOpenAPIBase  `json:"origin,omitempty"`
	Blob    []byte            `json:"blob,omitempty"`
	Meta    jsontext.Value    `json:"meta,omitzero"`
	Updated apidto.Time       `json:"updated"`
	// Expires is null without an expiry.
	Expires *apidto.Time    `json:"expires"`
	Took    apidto.Duration `json:"took,omitzero"`
	History []apidto.Time   `json:"history"`
	// Note is null until set.
	Note     *string           `json:"note"`
	Clear    *[]string         `json:"clear,omitempty"`
	Children testOpenAPIItems  `json:"children"`
	Ranks    []*int            `json:"ranks"`
	Levels   testOpenAPILevels `json:"levels"`
	Revision int
}

// testOpenAPIEmpty has no fields.
type testOpenAPIEmpty struct{}

// testOpenAPIItems lists items.
type testOpenAPIItems []testOpenAPIItem

// testOpenAPILevels lists optional levels.
type testOpenAPILevels []*int

type testNonScalarQuery struct {
	Values []string `query:"values"`
}

type testDuplicateQuery struct {
	First  string `query:"same"`
	Second string `query:"same"`
}

type testDollarQueryName struct {
	Value string `query:"$filter"`
}

type testNativePropertyCollision struct {
	Limit int `json:"限度" query:"limit"`
	Other int `json:"limit" query:"other"`
}

type testQueryInputQuery struct{}

type testMapKey string

type testIntKeyMap struct {
	Values map[int]string `json:"values"`
}

type testNamedKeyMap struct {
	Values map[testMapKey]int `json:"values"`
}

type testJSONStringOption struct {
	Value int `json:"value,string"`
}

type testJSONPointerEmbed struct {
	*ClientScope
}

type testJSONForeignEmbed struct {
	apispec.ClientScope
}

type testOmitEmptyBool struct {
	Flag bool `json:"flag,omitempty"`
}

type testOmitEmptyStruct struct {
	V testOpenAPIBase `json:"v,omitempty"` // Exercise the rejected tag.
}

type testOmitValue struct {
	Value string `json:"value"`
}

type testOmitEmptyQuery struct {
	V testOmitValue `json:"v,omitempty" query:"v"` // Query-only fields retain omitempty.
}

type testEmptyVariant struct {
	Kind string  `json:"kind"`
	Text *string `json:"text,omitempty"`
}

type testDuration struct {
	Timeout time.Duration `json:"timeout"`
}

type testTime struct {
	At *time.Time `json:"at"`
}

type testTimeKey struct {
	M map[apidto.Time]int `json:"m"`
}

// Time shares its name with apidto.Time.
type Time struct {
	At string `json:"at"`
}

type testDurationKey struct {
	M map[apidto.Duration]int `json:"m"`
}

type testCustomMarshaler struct {
	Value string `json:"value"`
}

func (testCustomMarshaler) MarshalJSON() ([]byte, error) { return []byte(`"different shape"`), nil }

type testRecursiveSlice []testRecursiveSlice
type testRecursiveMap map[string]testRecursiveMap
type testRecursiveNode struct {
	Next *testRecursiveNode `json:"next,omitempty"`
}
type testRecursivePointer *testRecursivePointer
type testRecursivePointerRoot struct {
	Node *testRecursiveNode `json:"node"`
}
type testRecursiveTree struct {
	Children []testRecursiveTree          `json:"children,omitempty"`
	ByName   map[string]testRecursiveTree `json:"byName,omitempty"`
}
type testRecursiveSliceRoot struct {
	Trees []testRecursiveTree `json:"trees"`
}
type testRecursiveMapRoot struct {
	Trees map[string]testRecursiveTree `json:"trees"`
}
type testTreeChildren []testTree
type testTree struct {
	Children testTreeChildren `json:"children"`
}
type testNamedMap map[string]string
type testContainerRoot struct {
	Values []testNamedMap `json:"values"`
}
type testIgnoredCycle struct {
	Name    string             `json:"name"`
	Ignored testRecursiveSlice `json:"-"`
	hidden  testRecursiveMap
}
type testSpecialCycle struct {
	Value testRecursiveSlice `json:"value"`
}

// ClientScope deliberately shares a generated name with apispec.ClientScope.
type ClientScope struct {
	Value string `json:"value"`
}

// APIClient deliberately shares the TypeScript client type's name.
type APIClient struct {
	Value string `json:"value"`
}

// JSONValue deliberately shares the Swift runtime type's name.
type JSONValue struct {
	Value string `json:"value"`
}

// ValidatorInput deliberately shares a validator helper's name.
type ValidatorInput struct {
	Value string `json:"value"`
}

type testDocAuthKind string

type testDocAuthKindSerializer struct {
	Value string `json:"value"`
}

type Date string

func TestGenerate(t *testing.T) {
	t.Parallel()
	type record struct {
		Name string `json:"name"`
	}
	storage := apispec.Storage{Format: apispec.JSON, Types: []reflect.Type{reflect.TypeFor[record]()}}
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "data", "v1", "schema.json")
		writeStorageSource(t, path, "package v1\n")
		apis := []API{NewAPI(filepath.Join(dir, "sdk"), "FixtureSDK", emptyVersion())}
		schemas := []StorageSchema{NewStorageSchema(path, storage)}
		if err := Generate(apis, schemas); err != nil {
			t.Fatal(err)
		}
		if err := Verify(apis, schemas); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		// Each failure is reported; none stops the others.
		dir := t.TempDir()
		path := filepath.Join(dir, "data", "v1", "schema.json")
		writeStorageSource(t, path, "package v1\n")
		apis := []API{NewAPI(".", "FixtureSDK", emptyVersion()), NewAPI(filepath.Join(dir, "sdk"), "FixtureSDK")}
		schemas := []StorageSchema{NewStorageSchema(path, apispec.Storage{Format: apispec.JSON})}
		want := func(prefix string) string {
			return "API .: " + prefix + "output directory must be a non-root package directory\n" +
				"API " + filepath.Join(dir, "sdk") + ": " + prefix + "at least one API version is required\n" +
				prefix + "storage schema " + path + ": invalid storage specification: at least one storage type is required"
		}
		if err := Generate(apis, schemas); err == nil || err.Error() != want("") {
			t.Fatalf("Generate: %v; want %s", err, want(""))
		}
		if err := Verify(apis, schemas); err == nil || err.Error() != want("generate for verification: ") {
			t.Fatalf("Verify: %v; want %s", err, want("generate for verification: "))
		}
	})
}

func TestAPI(t *testing.T) {
	t.Parallel()
	t.Run("Generate", func(t *testing.T) {
		t.Parallel()
		requireSDKTools(t)
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			t.Run("package", testGeneratePackage)
			t.Run("clients", testGeneratedClients)
			t.Run("OpenAPINegotiation", func(t *testing.T) {
				t.Parallel()
				item := reflect.TypeFor[testOpenAPIBase]()
				v := NewVersion("v1", ".", apispec.Config[string]{
					SDKPackagePaths: []string{item.PkgPath()},
					Routes: []apispec.Route{
						{Name: "write", Method: http.MethodPost, Path: "/write", Req: item, Resp: item},
						{Name: "read", Method: http.MethodGet, Path: "/read", Resp: item},
						{Name: "events", Path: "/events", IsSSE: true, Resp: item},
						{Name: "legacy", Method: http.MethodPost, Path: "/legacy", Req: item, Resp: item, SkipContentNegotiation: true},
					},
				})
				root := filepath.Join(t.TempDir(), "sdk")
				api := NewAPI(root, "Negotiation", v)
				api.Languages = []Language{TypeScript}
				if err := api.Generate(); err != nil {
					t.Fatal(err)
				}
				var doc openAPIObject
				data := readTree(t, root)["API.v1.openapi.json"]
				if err := json.Unmarshal([]byte(data), &doc); err != nil {
					t.Fatal(err)
				}
				for _, tc := range []struct {
					operation *openAPIOperation
					statuses  []string
				}{
					{doc.Paths["/write"].Post, []string{"406", "415"}},
					{doc.Paths["/read"].Get, []string{"406"}},
					{doc.Paths["/events"].Get, []string{"406"}},
					{doc.Paths["/legacy"].Post, nil},
				} {
					var got []string
					for _, status := range []string{"406", "415"} {
						if res := tc.operation.Responses[status]; res != nil {
							got = append(got, status)
							media := res.Content["application/json"]
							if media == nil || media.Schema == nil || media.Schema.Ref != "#/components/schemas/ErrorResponse" {
								t.Errorf("%s status %s does not describe the standard error envelope", tc.operation.OperationID, status)
							}
						}
					}
					if !slices.Equal(got, tc.statuses) {
						t.Errorf("%s negotiation statuses = %v, want %v", tc.operation.OperationID, got, tc.statuses)
					}
				}
			})
			t.Run("type discovery", func(t *testing.T) {
				t.Parallel()
				// Each target accepts every recursive or colliding layout listed for it.
				for _, tc := range []struct {
					target  Language
					seeds   []reflect.Type
					special bool
				}{
					{TypeScript, []reflect.Type{reflect.TypeFor[testRecursiveNode](), reflect.TypeFor[testRecursiveSlice](), reflect.TypeFor[testRecursiveMap](), reflect.TypeFor[testRecursivePointerRoot](), reflect.TypeFor[testRecursiveSliceRoot](), reflect.TypeFor[testRecursiveMapRoot](), reflect.TypeFor[testContainerRoot](), reflect.TypeFor[JSONValue]()}, false},
					{Kotlin, []reflect.Type{reflect.TypeFor[testRecursiveNode](), reflect.TypeFor[testRecursivePointerRoot](), reflect.TypeFor[testRecursiveSliceRoot](), reflect.TypeFor[testRecursiveMapRoot](), reflect.TypeFor[testTree](), reflect.TypeFor[testContainerRoot](), reflect.TypeFor[APIClient]()}, false},
					{Swift, []reflect.Type{reflect.TypeFor[testRecursiveSliceRoot](), reflect.TypeFor[testRecursiveMapRoot](), reflect.TypeFor[testTree](), reflect.TypeFor[testContainerRoot](), reflect.TypeFor[testIgnoredCycle](), reflect.TypeFor[testSpecialCycle]()}, true},
				} {
					t.Run(string(tc.target), func(t *testing.T) {
						t.Parallel()
						dir := filepath.Join(t.TempDir(), "sdk")
						cfg := discoveryConfig(tc.seeds[0])
						cfg.ExtraSeeds = append(cfg.ExtraSeeds, tc.seeds[1:]...)
						if tc.special {
							cfg.SpecialTypes = []apispec.SpecialType{{Type: reflect.TypeFor[testRecursiveSlice](), TSType: "string", KTType: "String", SwiftType: "String", DocType: "string"}}
						}
						api := NewAPI(dir, "FixtureSDK", NewVersion("v1", ".", cfg))
						api.Languages = []Language{tc.target}
						if err := api.Generate(); err != nil {
							t.Fatal(err)
						}
						compileTypes(t, tc.target, dir)
					})
				}
			})
			t.Run("reachable aliases", func(t *testing.T) {
				t.Parallel()
				// Unreachable aliases are neither emitted nor evaluated.
				source := t.TempDir()
				if err := os.WriteFile(filepath.Join(source, "types.go"), []byte(`package fixture
type State string
const StateReady State = "ready"
type testAuthKind string
const testAuthKindToken testAuthKind = "token"
type Unused string
const UnusedBroken Unused = external.Value
type É string
`), 0o600); err != nil {
					t.Fatal(err)
				}
				for _, lang := range []Language{Kotlin, Swift, TypeScript} {
					t.Run(string(lang), func(t *testing.T) {
						t.Parallel()
						cfg := discoveryConfig(reflect.TypeFor[State]())
						cfg.ExtraSeeds = append(cfg.ExtraSeeds, reflect.TypeFor[testAuthKind]())
						root := filepath.Join(t.TempDir(), "sdk")
						api := NewAPI(root, "FixtureSDK", NewVersion("v1", source, cfg))
						api.Languages = []Language{lang}
						if err := api.Generate(); err != nil {
							t.Fatal(err)
						}
						if lang == TypeScript {
							assertGolden(t, "types.gen.ts", readTree(t, root)["ts/v1/types.gen.ts"])
						}
						compileTypes(t, lang, root)
					})
				}
			})
			t.Run("source file names do not order output", func(t *testing.T) {
				t.Parallel()
				var outputs [2]string
				for i, name := range []string{"events.go", "types.go"} {
					dir := t.TempDir()
					if err := os.WriteFile(filepath.Join(dir, name), []byte("package fixture\ntype testEnvelope struct{}\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					cfg := apispec.Config[string]{SDKPackagePaths: []string{reflect.TypeFor[testEnvelope]().PkgPath()}, ExtraSeeds: []reflect.Type{reflect.TypeFor[testEnvelope]()}}
					api := NewAPI(filepath.Join(dir, "sdk"), "FixtureSDK", NewVersion("v1", dir, cfg))
					api.Languages = []Language{TypeScript}
					if err := api.Generate(); err != nil {
						t.Fatal(err)
					}
					outputs[i] = readTree(t, filepath.Join(dir, "sdk"))["ts/v1/types.gen.ts"]
				}
				if diff := cmp.Diff(outputs[0], outputs[1]); diff != "" {
					t.Fatalf("source filename changed TypeScript output (-events.go +types.go):\n%s", diff)
				}
			})
			t.Run("custom sources end with one newline", func(t *testing.T) {
				t.Parallel()
				for name, suffix := range map[string]string{"none": "", "repeated CRLF": "\r\n\r\n"} {
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						root := t.TempDir()
						typ := reflect.TypeFor[testCustomMeta]()
						cfg := apispec.Config[string]{KotlinPackage: "customcheck", SpecialTypes: []apispec.SpecialType{{
							Type: typ, TSType: typ.Name(), KTType: typ.Name(), SwiftType: typ.Name(),
							TSSource:     "export type testCustomMeta = string;" + suffix,
							KotlinSource: "typealias testCustomMeta = String" + suffix,
							SwiftSource:  "typealias testCustomMeta = String" + suffix,
						}}}
						api := NewAPI(root, "CustomSDK", NewVersion("v1", ".", cfg))
						if err := api.Generate(); err != nil {
							t.Fatal(err)
						}
						files := readTree(t, root)
						for path, want := range map[string]string{
							"ts/v1/custom.testCustomMeta.gen.ts":                         "// Code generated by apisdkgen. DO NOT EDIT.\nexport type testCustomMeta = string;\n",
							"kotlin/src/main/kotlin/customcheck/CustomtestCustomMeta.kt": "// Code generated by apisdkgen. DO NOT EDIT.\npackage customcheck\n\ntypealias testCustomMeta = String\n",
							"swift/Sources/CustomSDKV1/CustomtestCustomMeta.swift":       "// Code generated by apisdkgen. DO NOT EDIT.\ntypealias testCustomMeta = String\n",
						} {
							if files[path] != want {
								t.Errorf("%s = %q; want %q", path, files[path], want)
							}
						}
					})
				}
			})
			t.Run("query-only value structs keep omitempty", func(t *testing.T) {
				t.Parallel()
				for _, lang := range []Language{TypeScript, Kotlin, Swift} {
					api := NewAPI(filepath.Join(t.TempDir(), "sdk"), "FixtureSDK", specVersion(func(c *apispec.Config[string]) {
						c.SpecialTypes = []apispec.SpecialType{{Type: reflect.TypeFor[testOmitValue](), TSType: "string", KTType: "String", SwiftType: "String", DocType: "string"}}
						c.Routes[0].Query = reflect.TypeFor[testOmitEmptyQuery]()
					}))
					api.Languages = []Language{lang}
					if err := api.Generate(); err != nil {
						t.Fatalf("%s: %v", lang, err)
					}
				}
			})
			t.Run("scoped operations and undeclared types", func(t *testing.T) {
				t.Parallel()
				// Scoped TypeScript factories may repeat a route name, so OpenAPI
				// qualifies the operationId; a struct outside SDK packages has no
				// component schema.
				root := filepath.Join(t.TempDir(), "sdk")
				errorType := reflect.TypeFor[mcpschematest.JSONRPCResponse]()
				api := NewAPI(root, "FixtureSDK", specVersion(func(c *apispec.Config[string]) {
					c.SDKPackagePaths = []string{errorType.PkgPath()}
					c.ExtraSeeds = []reflect.Type{errorType}
					c.ErrorModel = apispec.ClientErrorModel{TypeName: errorType.Name()}
					c.ClientScopes = []apispec.ClientScope{{Name: "ws", PathPrefix: "/ws/{wsID}", Parameter: "wsID"}}
					c.Routes = append(c.Routes, apispec.Route{Name: "getEvent", Method: "GET", Path: "/ws/{wsID}/event", Resp: reflect.TypeFor[testSDKEvent]()})
				}))
				api.Languages = []Language{TypeScript}
				if err := api.Generate(); err != nil {
					t.Fatal(err)
				}
				var doc struct {
					Paths map[string]struct {
						Get struct {
							OperationID string `json:"operationId"`
							Responses   struct {
								OK struct {
									Content struct {
										JSON struct {
											Schema struct {
												Description string `json:"description"`
											} `json:"schema"`
										} `json:"application/json"`
									} `json:"content"`
								} `json:"200"`
							} `json:"responses"`
						} `json:"get"`
					} `json:"paths"`
				}
				if err := json.Unmarshal([]byte(readTree(t, root)["API.v1.openapi.json"]), &doc); err != nil {
					t.Fatal(err)
				}
				got := map[string][2]string{}
				for path, item := range doc.Paths {
					got[path] = [2]string{item.Get.OperationID, item.Get.Responses.OK.Content.JSON.Schema.Description}
				}
				const undeclared = "Undeclared Go type apisdkgen.testSDKEvent."
				if diff := cmp.Diff(map[string][2]string{"/event": {"getEvent", undeclared}, "/ws/{wsID}/event": {"ws.getEvent", undeclared}}, got); diff != "" {
					t.Fatalf("operations (-want +got):\n%s", diff)
				}
			})
			t.Run("unchanged files keep identity and modification time", func(t *testing.T) {
				t.Parallel()
				root := filepath.Join(t.TempDir(), "sdk")
				api := NewAPI(root, "FixtureSDK", emptyVersion())
				api.Languages = []Language{TypeScript}
				if err := api.Generate(); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(root, "ts", "v2", "api.gen.ts")
				stamp := time.Unix(1_700_000_000, 0)
				if err := os.Chtimes(path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
				before, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := api.Generate(); err != nil {
					t.Fatal(err)
				}
				after, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
					t.Fatal("unchanged generation rewrote the file")
				}
			})
			t.Run("removed languages remove their caches", func(t *testing.T) {
				t.Parallel()
				root := filepath.Join(t.TempDir(), "sdk")
				api := NewAPI(root, "FixtureSDK", emptyVersion())
				if err := api.Generate(); err != nil {
					t.Fatal(err)
				}
				cache := filepath.Join(root, "kotlin", ".gradle")
				if err := os.MkdirAll(cache, 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(cache, "keep"), []byte("cached build"), 0o600); err != nil {
					t.Fatal(err)
				}
				api.Languages = []Language{TypeScript}
				if err := api.Generate(); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(root, "kotlin")); !os.IsNotExist(err) {
					t.Fatalf("obsolete Kotlin package survived: %v", err)
				}
				if err := api.Verify(); err != nil {
					t.Fatal(err)
				}
			})
			t.Run("expected file and cache symlinks do not touch targets", func(t *testing.T) {
				t.Parallel()
				root := filepath.Join(t.TempDir(), "sdk")
				api := NewAPI(root, "FixtureSDK", emptyVersion())
				api.Languages = []Language{TypeScript}
				if err := api.Generate(); err != nil {
					t.Fatal(err)
				}
				external := t.TempDir()
				target := filepath.Join(external, "keep")
				if err := os.WriteFile(target, []byte("external"), 0o600); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(root, "ts", "v2", "api.gen.ts")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
				cache := filepath.Join(root, "ts", "node_modules")
				if err := os.Symlink(external, cache); err != nil {
					t.Fatal(err)
				}
				if err := api.Generate(); err != nil {
					t.Fatal(err)
				}
				if data, err := fs.ReadFile(os.DirFS(external), "keep"); err != nil || string(data) != "external" {
					t.Fatalf("external target changed: %q, %v", data, err)
				}
				if _, err := os.Lstat(cache); !os.IsNotExist(err) {
					t.Fatalf("cache symlink survived: %v", err)
				}
				if err := api.Verify(); err != nil {
					t.Fatal(err)
				}
			})
			t.Run("output directory symlinks are replaced", func(t *testing.T) {
				t.Parallel()
				// A trailing separator must not make Lstat follow the root symlink.
				for name, suffix := range map[string]string{"clean": "", "trailing separator": string(os.PathSeparator)} {
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						base := t.TempDir()
						external := filepath.Join(base, "external")
						original := NewAPI(external, "FixtureSDK", emptyVersion())
						original.Languages = []Language{TypeScript}
						if err := original.Generate(); err != nil {
							t.Fatal(err)
						}
						files := readTree(t, external)
						root := filepath.Join(base, "sdk")
						if err := os.Symlink(external, root); err != nil {
							t.Fatal(err)
						}
						api := NewAPI(root+suffix, "FixtureSDK", emptyVersion())
						api.Languages = []Language{TypeScript}
						if err := api.Verify(); err == nil || err.Error() != "SDK output is stale:\nchanged: "+root {
							t.Fatalf("root symlink Verify = %v", err)
						}
						if err := api.Generate(); err != nil {
							t.Fatal(err)
						}
						if info, err := os.Lstat(root); err != nil || !info.IsDir() {
							t.Fatalf("generated root = %v, %v", info, err)
						}
						if got := readTree(t, external); !reflect.DeepEqual(files, got) {
							t.Fatal("generation changed external root")
						}
						child := filepath.Join(root, "ts")
						moved := filepath.Join(base, "external-ts")
						if err := os.Rename(child, moved); err != nil {
							t.Fatal(err)
						}
						subtree := readTree(t, moved)
						if err := os.Symlink(moved, child); err != nil {
							t.Fatal(err)
						}
						if err := api.Verify(); err == nil || err.Error() != "SDK output is stale:\nchanged: "+child {
							t.Fatalf("expected directory symlink Verify = %v", err)
						}
						if err := api.Generate(); err != nil {
							t.Fatal(err)
						}
						if got := readTree(t, moved); !reflect.DeepEqual(subtree, got) {
							t.Fatal("generation changed external subtree")
						}
						if err := api.Verify(); err != nil {
							t.Fatal(err)
						}
					})
				}
			})
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			t.Run("invalid specification", testGenerateInvalidSpecification)
			t.Run("invalid input preserves output", func(t *testing.T) {
				t.Parallel()
				source := t.TempDir()
				if err := os.WriteFile(filepath.Join(source, "types.go"), []byte("package fixture\ntype State string\nconst StateFirst State = external.Value\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				constant := NewVersion("v1", source, apispec.Config[string]{
					SDKPackagePaths: []string{reflect.TypeFor[State]().PkgPath()},
					ExtraSeeds:      []reflect.Type{reflect.TypeFor[State]()},
				})
				first := emptyVersion()
				for _, tc := range []struct {
					name      string
					versions  []Version
					languages []Language
					want      string
				}{
					{name: "no versions", want: "at least one API version is required"},
					{name: "duplicate version", versions: []Version{first, first}, want: `duplicate API version "v2"`},
					{name: "invalid version", versions: []Version{NewVersion("../v1", ".", apispec.Config[string]{})}, want: `invalid API version "../v1"`},
					{name: "zero version", versions: []Version{NewVersion("v0", ".", apispec.Config[string]{})}, want: `invalid API version "v0"`},
					{name: "unconstructed version", versions: []Version{{}}, want: `invalid API version ""`},
					{name: "duplicate Kotlin namespace", versions: []Version{first, NewVersion("v1", ".", apispec.Config[string]{KotlinPackage: "fixture.v2"})}, want: `duplicate Kotlin package "fixture.v2"`},
					{name: "unknown language", versions: []Version{first}, languages: []Language{"Rust"}, want: `unknown language "Rust"`},
					{name: "duplicate language", versions: []Version{first}, languages: []Language{TypeScript, TypeScript}, want: `duplicate language "TypeScript"`},
					{name: "invalid later specification", versions: []Version{first, NewVersion("v3", ".", apispec.Config[string]{Routes: []apispec.Route{{Name: "broken", Method: "GET", Path: "/"}}})}, want: `version v3: invalid API specification: routes[0] ("broken"): response type is required`},
					{name: "unsupported constant", versions: []Version{constant}, languages: []Language{TypeScript}, want: "version v1: loading docs: string constant StateFirst: unsupported expression *ast.SelectorExpr"},
				} {
					t.Run(tc.name, func(t *testing.T) {
						t.Parallel()
						root := t.TempDir()
						if err := os.WriteFile(filepath.Join(root, "previous"), []byte("existing output"), 0o600); err != nil {
							t.Fatal(err)
						}
						api := NewAPI(root, "FixtureSDK", tc.versions...)
						api.Languages = tc.languages
						if err := api.Generate(); err == nil || err.Error() != tc.want {
							t.Fatalf("Generate = %v; want %s", err, tc.want)
						}
						if got := readTree(t, root); !reflect.DeepEqual(got, map[string]string{"previous": "existing output"}) {
							t.Fatalf("invalid input changed output: %v", got)
						}
					})
				}
			})
			t.Run("invalid output roots", func(t *testing.T) {
				t.Parallel()
				for _, root := range []string{"", ".", "." + string(os.PathSeparator), filepath.Join("nested", ".."), string(os.PathSeparator)} {
					// No versions keeps this test non-destructive if root validation regresses.
					api := NewAPI(root, "FixtureSDK")
					if err := api.Generate(); err == nil || err.Error() != "output directory must be a non-root package directory" {
						t.Errorf("Generate(%q) = %v", root, err)
					}
				}
			})
			t.Run("publication", func(t *testing.T) {
				t.Parallel()
				if os.Geteuid() == 0 {
					t.Skip("root bypasses permission checks")
				}
				root := filepath.Join(t.TempDir(), "sdk")
				api := NewAPI(root, "FixtureSDK", emptyVersion())
				api.Languages = []Language{TypeScript}
				if err := api.Generate(); err != nil {
					t.Fatal(err)
				}
				dir := filepath.Join(root, "ts")
				if err := os.Chmod(dir, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					// #nosec G302 -- This is a directory under the test's private output root.
					if err := os.Chmod(dir, 0o750); err != nil {
						t.Error(err)
					}
				})
				if err := api.Generate(); !errors.Is(err, os.ErrPermission) {
					t.Fatalf("publication error = %v; want permission failure", err)
				}
			})
		})
		t.Run("compatibility", testGenerateCompatibility)
	})
	t.Run("Verify", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		out := filepath.Join(root, "sdk")
		api := NewAPI(out, "FixtureSDK", emptyVersion())
		api.Languages = []Language{TypeScript}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		if err := api.Verify(); err != nil {
			t.Fatal(err)
		}
		changed := filepath.Join(out, "ts", "v2", "api.gen.ts")
		missing := filepath.Join(out, "ts", "v2", "types.gen.ts")
		obsolete := filepath.Join(out, "old.ts")
		if err := os.WriteFile(changed, []byte("user edit"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(missing); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(obsolete, []byte("no generated header"), 0o600); err != nil {
			t.Fatal(err)
		}
		staleDir := filepath.Join(out, "old-package")
		if err := os.Mkdir(staleDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staleDir, "old.ts"), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		external := filepath.Join(root, "external")
		if err := os.Mkdir(external, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(external, "keep"), []byte("outside output"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(out, "linked")
		if err := os.Symlink(external, link); err != nil {
			t.Fatal(err)
		}
		stale := readTree(t, root)
		want := "SDK output is stale:\nchanged: " + changed + "\nmissing: " + missing + "\nobsolete: " + link + "\nobsolete: " + staleDir + "\nobsolete: " + obsolete
		if err := api.Verify(); err == nil || err.Error() != want {
			t.Fatalf("Verify() = %v; want %s", err, want)
		}
		bad := NewAPI(out, "FixtureSDK", NewVersion("v1", filepath.Join(root, "absent"), apispec.Config[string]{}))
		bad.Languages = []Language{TypeScript}
		if err := bad.Verify(); err == nil || !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Verify() = %v; want generation failure", err)
		}
		if got := readTree(t, root); !reflect.DeepEqual(stale, got) {
			t.Fatal("Verify changed the output")
		}
		if err := os.Remove(changed); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(changed, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := api.Verify(); err == nil {
			t.Fatal("expected comparison failure")
		}
		if info, err := os.Stat(changed); err != nil || !info.IsDir() {
			t.Fatalf("comparison changed directory: %v", err)
		}
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		if err := api.Verify(); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{link, staleDir, obsolete} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("stale entry %s survived generation: %v", path, err)
			}
		}
		//nolint:gosec // The path is inside this test's temporary directory.
		if data, err := os.ReadFile(filepath.Join(external, "keep")); err != nil || string(data) != "outside output" {
			t.Fatalf("external file = %q, %v", data, err)
		}
	})
}

// testGeneratePackage generates one package with a full-featured and an empty
// version, compares every file with its golden, and compiles each language.
func testGeneratePackage(t *testing.T) {
	t.Parallel()
	item := reflect.TypeFor[testOpenAPIItem]()
	full := NewVersion("v1", ".", apispec.Config[testGeneratedErrorCode]{
		KotlinPackage:      "fixture.v1",
		APIDocTitle:        "OpenAPI fixture",
		DocumentExtraSeeds: true,
		APIDocIntro:        "Fixture <intro> & details.",
		ErrorDoc:           "Errors carry a code.",
		SDKPackagePaths:    []string{item.PkgPath()},
		ExtraSeeds:         []reflect.Type{reflect.TypeFor[testGeneratedErrorResponse]()},
		ErrorModel:         apispec.ClientErrorModel{TypeName: "testGeneratedErrorResponse", TSDetailsExpr: "undefined", KTDetailsExpr: "null"},
		ErrorCodes: []apispec.ErrorCodeSpec[testGeneratedErrorCode]{
			{Code: testGeneratedCodeUnknown, Status: 500},
			{Code: testGeneratedCodeBadRequest, Status: 400},
		},
		SpecialTypes: []apispec.SpecialType{
			{Type: reflect.TypeFor[jsontext.Value](), TSType: "unknown", KTType: "JsonElement", SwiftType: "JSONValue", DocType: "JSONValue", TSValidate: "%[1]s", JSONSchema: `{"type": "object", "description": "Free-form <metadata>."}`},
		},
		ClientScopes: []apispec.ClientScope{{Name: "workspace", PathPrefix: "/workspaces/{ws}", Parameter: "ws"}},
		Routes: []apispec.Route{
			{Name: "listItems", Doc: "listItems returns the workspace's items.", Method: http.MethodGet, Path: "/workspaces/{ws}/items", Category: "Items", Resp: item, IsArray: true, QueryParams: []string{"cursor", "filter"}},
			{Name: "putItems", Method: http.MethodPut, Path: "/workspaces/{ws}/items", Category: "Items", Req: reflect.TypeFor[testOpenAPIItems](), Resp: reflect.TypeFor[testOpenAPIItems]()},
			{Name: "getItem", Method: http.MethodGet, Path: "/workspaces/{ws}/item", Query: reflect.TypeFor[testEmbeddedQueryRequest](), Resp: item},
			{Name: "getRootItem", Doc: "getRootItem returns the item\noutside any workspace.", Method: http.MethodGet, Path: "/item", Resp: item},
			{Name: "tunnel", Method: http.MethodConnect, Path: "/tunnel", Resp: item},
			{Name: "call", Method: http.MethodPost, Req: reflect.TypeFor[testOpenAPIBase](), Resp: item},
			{Name: "clear", Method: http.MethodPost, Path: "/clear", Req: reflect.TypeFor[testOpenAPIEmpty](), Resp: reflect.TypeFor[testOpenAPIEmpty]()},
			{Name: "watch", Path: "/workspaces/{ws}/events", IsSSE: true, Resp: item, SSEEvents: []apispec.SSEEvent{
				{Name: "base", Handler: "onBase", Resp: reflect.TypeFor[testOpenAPIBase]()},
				{Name: "ping", Handler: "onPing"},
			}},
		},
	})
	root := filepath.Join(t.TempDir(), "sdk")
	// Registration order must not affect the output.
	api := NewAPI(root, "FixtureSDK", emptyVersion(), full)
	if err := api.Generate(); err != nil {
		t.Fatal(err)
	}
	files := readTree(t, root)
	assertGoldenTree(t, files)
	for _, path := range []string{"API.v1.openapi.json", "API.v2.openapi.json"} {
		validateOpenAPI(t, path, files[path])
	}
	reversed := NewAPI(root, "FixtureSDK", full, emptyVersion())
	if err := reversed.Generate(); err != nil {
		t.Fatal(err)
	}
	if err := reversed.Verify(); err != nil {
		t.Fatal(err)
	}
	t.Run("TypeScript", func(t *testing.T) {
		consumer := filepath.Join(root, "ts", "v1", "consumer.ts")
		if err := os.WriteFile(consumer, []byte(`import { createApiClient as v1 } from "fixturesdk/v1/api.gen";
import { createApiClient as v2 } from "fixturesdk/v2/api.gen";
export const clients = [v1(), v2()];
`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Remove(consumer); err != nil {
				t.Error(err)
			}
		})
		runCommands(t, root, sdkCommand(t, "tsc", "--project", "ts"),
			// Neither the validators nor an empty client leave unused declarations.
			sdkCommand(t, "tsc", "--ignoreConfig", "--noEmit", "--strict", "--noUnusedLocals", "--noUnusedParameters", "--target", "ES2022", "--module", "ESNext", "--moduleResolution", "bundler", "--lib", "ES2022,DOM", "ts/v1/api.gen.ts", "ts/v2/api.gen.ts"))
	})
	t.Run("Kotlin", func(t *testing.T) {
		cp, plugin := kotlinToolchain(t)
		runCommands(t, root, sdkCommand(t, "kotlinc", "-cp", cp, "-Xplugin="+plugin, filepath.Join("kotlin", "src"), "-d", filepath.Join(t.TempDir(), "sdk.jar")))
	})
	t.Run("Swift", func(t *testing.T) {
		skipWithoutSwift(t)
		for _, target := range []string{"FixtureSDKV1", "FixtureSDKV2"} {
			dir := filepath.Join(root, "swift", "Sources", target)
			args := []string{"-swift-version", "5", "-parse-as-library", "-emit-library", "-o", filepath.Join(t.TempDir(), "lib.so"), "ApiClient.swift", "Types.swift"}
			if runtime.GOOS == "linux" {
				args = append(args, swiftTransport(t))
			}
			runCommands(t, dir, sdkCommand(t, "swiftc", args...))
		}
		cmd := sdkCommand(t, "swift", "package", "--package-path", filepath.Join(root, "swift"), "dump-package")
		data, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var pkg struct {
			Name    string `json:"name"`
			Targets []struct {
				Name string `json:"name"`
			} `json:"targets"`
			Products []struct {
				Name string `json:"name"`
			} `json:"products"`
		}
		if err := json.Unmarshal(data, &pkg); err != nil {
			t.Fatal(err)
		}
		if pkg.Name != "FixtureSDK" || len(pkg.Targets) != 2 || pkg.Targets[0].Name != "FixtureSDKV1" || pkg.Targets[1].Name != "FixtureSDKV2" || len(pkg.Products) != 2 || pkg.Products[0].Name != "FixtureSDKV1" || pkg.Products[1].Name != "FixtureSDKV2" {
			t.Fatalf("Swift package = %+v", pkg)
		}
	})
	// Building a package may populate these standard tool caches.
	for _, path := range []string{"kotlin/.gradle", "kotlin/.kotlin", "kotlin/build", "swift/.build", "swift/.swiftpm", "ts/node_modules"} {
		dir := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cache"), []byte("tool output"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := api.Verify(); err != nil {
		t.Fatal(err)
	}
	cached := readTree(t, root)
	if err := api.Generate(); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, root); !reflect.DeepEqual(cached, got) {
		t.Fatal("generation changed expected files or caches")
	}
}

// testGenerateInvalidSpecification proves each specification, output, and type
// rule rejects the specification before any output exists.
func testGenerateInvalidSpecification(t *testing.T) {
	t.Parallel()
	type part struct {
		Token string `query:"token"`
	}
	type ignored struct {
		Visible string `query:"visible"`
		Token   string `query:"token" json:"-"`
	}
	type private struct {
		Visible string `query:"visible"`
		token   string `query:"token"` //nolint:unused // Reflection-only field verifies hidden query metadata is rejected.
	}
	type ignoredEmbedding struct {
		part `json:"-"`

		Visible string `query:"visible"`
	}
	type taggedEmbedding struct {
		part `query:"nested"`
	}
	type shadowed struct {
		part

		Visible string `query:"visible"`
		Token   string
	}
	type Foundation struct{}
	type ProtobufReader struct{}
	type ProtobufResponseReader struct{}
	type ErrorDetails struct{}
	type É string //nolint:asciicheck // The reflected name exercises ASCII validation.
	aliasSource := t.TempDir()
	if err := os.WriteFile(filepath.Join(aliasSource, "types.go"), []byte("package fixture\ntype É string\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	event := reflect.TypeFor[testSDKEvent]()
	meta := reflect.TypeFor[testCustomMeta]()
	custom := func(change func(*apispec.SpecialType), routes ...apispec.Route) Version {
		mapping := apispec.SpecialType{Type: meta, TSType: meta.Name(), KTType: meta.Name(), SwiftType: meta.Name(), TSSource: "export interface testCustomMeta {}", KotlinSource: "class testCustomMeta", SwiftSource: "struct testCustomMeta {}"}
		change(&mapping)
		return NewVersion("v1", ".", apispec.Config[string]{KotlinPackage: "fixture.api", SDKPackagePaths: []string{meta.PkgPath()}, SpecialTypes: []apispec.SpecialType{mapping}, Routes: routes})
	}
	discovery := func(seed reflect.Type, change func(*apispec.Config[testGeneratedErrorCode])) Version {
		cfg := discoveryConfig(seed)
		change(&cfg)
		return NewVersion("v1", ".", cfg)
	}
	query := func(q reflect.Type) func(*apispec.Config[string]) {
		return func(c *apispec.Config[string]) { c.Routes[0].Query = q }
	}
	sse := func(resp, eventResp reflect.Type) func(*apispec.Config[string]) {
		return func(c *apispec.Config[string]) {
			c.Routes[0] = apispec.Route{Name: "events", Path: "/events", Resp: resp, IsSSE: true}
			if eventResp != nil {
				c.Routes[0].SSEEvents = []apispec.SSEEvent{{Name: "data", Handler: "onData", Resp: eventResp}}
			}
		}
	}
	protoReader := func(t reflect.Type) Version {
		return specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].Resp = t
			c.Routes[0].ProtobufResponse = true
			c.ProtobufRoots = []reflect.Type{t}
		})
	}
	for _, tc := range []*struct {
		name    string
		lang    Language
		version Version
		want    string
	}{
		// Config.Validate runs before output rules, which run before type rules.
		{"specification before output rules", Kotlin, specVersion(func(c *apispec.Config[string]) { c.KotlinPackage = ""; c.Routes[0].Resp = nil }), `invalid API specification: routes[0] ("getEvent"): response type is required`},
		{"malformed Kotlin package", Kotlin, specVersion(func(c *apispec.Config[string]) { c.KotlinPackage = "api..sdk" }), `invalid API specification: KotlinPackage "api..sdk" must be a nonempty dotted package name`},
		{"duplicate route", TypeScript, specVersion(func(c *apispec.Config[string]) { c.Routes = append(c.Routes, c.Routes[0]) }), `invalid API specification: routes[1] ("getEvent"): duplicate route name in client scope ""`},
		{"scope factory collides with route", TypeScript, specVersion(func(c *apispec.Config[string]) {
			c.ClientScopes = []apispec.ClientScope{{Name: "getEvent", PathPrefix: "/ws/{wsID}", Parameter: "wsID"}}
		}), `invalid API specification: routes[0] ("getEvent"): duplicate route name in client scope ""`},
		{"native methods ignore client scopes", Kotlin, specVersion(func(c *apispec.Config[string]) {
			c.ClientScopes = []apispec.ClientScope{{Name: "ws", PathPrefix: "/ws/{wsID}", Parameter: "wsID"}}
			c.Routes = append(c.Routes, apispec.Route{Name: "getEvent", Method: "GET", Path: "/ws/{wsID}/event", Resp: event})
		}), `invalid API specification: routes[1] ("getEvent"): duplicate native method "getEvent"`},
		{"SSE handler type collision", TypeScript, specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].IsSSE = true
			other := c.Routes[0]
			other.Name = "GetEvent"
			c.Routes = append(c.Routes, other)
		}), `invalid API specification: routes[1] ("GetEvent"): duplicate SSE handler type "GetEventHandlers"`},
		{"native reconnecting method collision", Swift, specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].IsSSE = true
			c.Routes = append(c.Routes, apispec.Route{Name: "getEventReconnecting", Method: "GET", Path: "/other", Resp: event})
		}), `invalid API specification: routes[1] ("getEventReconnecting"): duplicate native method "getEventReconnecting"`},
		{"Kotlin stream helper collision", Kotlin, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Name = "stream" }), `invalid API specification: routes[0] ("stream"): duplicate native method "stream"`},
		{"native query helper collision", Swift, specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].Query = reflect.TypeFor[testEmbeddedQueryFields]()
			c.Routes[0].Name = "queryPath"
		}), `invalid API specification: routes[0] ("queryPath"): duplicate native method "queryPath"`},
		{"TypeScript cancellation argument", TypeScript, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Path = "/{signal}" }), `invalid API specification: routes[0] ("getEvent"): parameter "signal" conflicts with a generated argument`},
		{"native SSE cursor argument", Kotlin, specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].IsSSE = true
			c.Routes[0].QueryParams = []string{"lastEventID"}
			c.Routes[0].SSEEvents = []apispec.SSEEvent{{Name: "ready", Handler: "onReady"}}
		}), `invalid API specification: routes[0] ("getEvent"): parameter "lastEventID" conflicts with a generated argument`},
		{"native SSE handler collides with parameter", Swift, specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].IsSSE = true
			c.Routes[0].Path = "/{id}"
			c.Routes[0].SSEEvents = []apispec.SSEEvent{{Name: "ready", Handler: "id"}}
		}), `invalid API specification: routes[0] ("getEvent"): SSE handler "id" conflicts with a route parameter`},
		{"native SSE handler collides with argument", Kotlin, specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].IsSSE = true
			c.Routes[0].SSEEvents = []apispec.SSEEvent{{Name: "ready", Handler: "onEventID"}}
		}), `invalid API specification: routes[0] ("getEvent"): SSE handler "onEventID" conflicts with a generated argument`},
		{"reserved SSE handler", TypeScript, specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].IsSSE = true
			c.Routes[0].SSEEvents = []apispec.SSEEvent{{Name: "ready", Handler: "onError"}}
		}), `invalid API specification: routes[0] ("getEvent"): SSEEvents[0]: handler "onError" is invalid or duplicated`},
		{"query without query fields", TypeScript, specVersion(query(event)), `invalid API specification: routes[0] ("getEvent"): query type apisdkgen.testSDKEvent has no query-tagged JSON fields`},
		{"invalid query field name", TypeScript, specVersion(query(reflect.TypeFor[testDollarQueryName]())), `invalid API specification: routes[0] ("getEvent"): invalid or duplicate query field "$filter"`},
		{"duplicate query field", TypeScript, specVersion(query(reflect.TypeFor[testDuplicateQuery]())), `invalid API specification: routes[0] ("getEvent"): invalid or duplicate query field "same"`},
		{"nonscalar query field", TypeScript, specVersion(query(reflect.TypeFor[testNonScalarQuery]())), `invalid API specification: routes[0] ("getEvent"): query field "values" has nonscalar type []string`},
		{"nonscalar query mapping", Swift, specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].Query = reflect.TypeFor[testNonScalarQuery]()
			c.SpecialTypes = []apispec.SpecialType{{Type: reflect.TypeFor[[]string](), TSType: "string[]", KTType: "List<String>", SwiftType: "[String]"}}
		}), `invalid API specification: routes[0] ("getEvent"): query field "values" must map to a scalar in each selected language`},
		{"query field ignored by JSON", TypeScript, specVersion(query(reflect.TypeFor[ignored]())), `invalid API specification: routes[0] ("getEvent"): apisdkgen.ignored.Token: query field "token" is not visible in JSON`},
		{"unexported query field", TypeScript, specVersion(query(reflect.TypeFor[private]())), `invalid API specification: routes[0] ("getEvent"): apisdkgen.private.token: query field "token" is not visible in JSON`},
		{"query field in ignored embedding", TypeScript, specVersion(query(reflect.TypeFor[ignoredEmbedding]())), `invalid API specification: routes[0] ("getEvent"): apisdkgen.part.Token: query field "token" is not visible in JSON`},
		{"query tag on embedding", TypeScript, specVersion(query(reflect.TypeFor[taggedEmbedding]())), `invalid API specification: routes[0] ("getEvent"): apisdkgen.taggedEmbedding.part: query field "nested" is not visible in JSON`},
		{"shadowed query field", TypeScript, specVersion(query(reflect.TypeFor[shadowed]())), `invalid API specification: routes[0] ("getEvent"): apisdkgen.part.Token: query field "token" is not visible in JSON`},
		{"native property collision", Kotlin, specVersion(query(reflect.TypeFor[testNativePropertyCollision]())), `duplicate generated Kotlin property name "limit" in apisdkgen.testNativePropertyCollision`},
		{"Swift native property collision", Swift, specVersion(query(reflect.TypeFor[testNativePropertyCollision]())), `duplicate generated Swift property name "limit" in apisdkgen.testNativePropertyCollision`},
		{"Swift integer map key", Swift, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testIntKeyMap]() }), `testIntKeyMap.values: generated Swift JSON maps require string keys: map[int]string`},
		{"native query type collision", Swift, specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].Query = reflect.TypeFor[testQueryInput]()
			c.SpecialTypes = []apispec.SpecialType{{Type: reflect.TypeFor[testQueryIDs](), TSType: "string", KTType: "String", SwiftType: "String", DocType: "string"}}
			c.ExtraSeeds = append(c.ExtraSeeds, reflect.TypeFor[testQueryInputQuery]())
		}), `invalid SDK types: generated query type name "testQueryInputQuery" for apisdkgen.testQueryInput conflicts with apisdkgen.testQueryInputQuery`},
		{"Kotlin protobuf reader", Kotlin, protoReader(reflect.TypeFor[ProtobufResponseReader]()), `invalid SDK types: generated Kotlin type name "ProtobufResponseReader" conflicts with a generated declaration`},
		{"Swift protobuf reader", Swift, protoReader(reflect.TypeFor[ProtobufReader]()), `invalid SDK types: generated Swift type name "ProtobufReader" conflicts with a generated declaration`},
		{"Swift module name", Swift, specVersion(func(c *apispec.Config[string]) {
			c.Routes[0].Query = reflect.TypeFor[testEmbeddedQueryFields]()
			c.ExtraSeeds = append(c.ExtraSeeds, reflect.TypeFor[Foundation]())
		}), `invalid SDK types: generated Swift type name "Foundation" conflicts with a generated declaration`},
		{"non-ASCII alias name", TypeScript, NewVersion("v1", aliasSource, apispec.Config[string]{SDKPackagePaths: []string{event.PkgPath()}, ExtraSeeds: []reflect.Type{reflect.TypeFor[É]()}}), `invalid SDK types: invalid generated alias name "É"`},
		{"Swift named map key", Swift, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testNamedKeyMap]() }), `testNamedKeyMap.values: generated Swift JSON maps require string keys: map[apisdkgen.testMapKey]int maps to testMapKey`},
		{"JSON string option", TypeScript, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testJSONStringOption]() }), `loading docs: apisdkgen.testJSONStringOption.Value: json option string is not supported; use an explicit wire field or a SpecialTypes entry`},
		{"embedded pointer", TypeScript, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testJSONPointerEmbed]() }), `loading docs: apisdkgen.testJSONPointerEmbed.ClientScope: embedded pointer fields may be absent from JSON; embed by value or give the field a JSON name`},
		{"embedded foreign struct", TypeScript, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testJSONForeignEmbed]() }), `loading docs: apisdkgen.testJSONForeignEmbed.ClientScope: embedded struct package "github.com/maruel/apisdkgen/apispec" is not an SDK package; add it to SDKPackagePaths or give the field a JSON name`},
		{"custom marshaler without mapping", TypeScript, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testCustomMarshaler]() }), `loading docs: apisdkgen.testCustomMarshaler has a custom JSON or text marshaler; configure SpecialTypes`},
		{"recursive response container", TypeScript, specVersion(sse(reflect.TypeFor[testSpecialCycle](), nil)), `validatetestSpecialCycle: testSpecialCycle.value: recursive response container apisdkgen.testRecursiveSlice is unsupported`},
		{"slice SSE root", Kotlin, specVersion(sse(reflect.TypeFor[testRootList](), nil)), `invalid SDK types: pointer, slice, or map SSE root apisdkgen.testRootList is unsupported in Kotlin and Swift`},
		{"byte-container SSE event", Swift, specVersion(sse(event, reflect.TypeFor[testRootBytes]())), `invalid SDK types: pointer, slice, or map SSE root apisdkgen.testRootBytes is unsupported in Kotlin and Swift`},
		{"omitempty bool", TypeScript, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testOmitEmptyBool]() }), `invalid SDK types: apisdkgen.testOmitEmptyBool.Flag: encoding/json/v2 never omits bool with omitempty; use omitzero or drop the option`},
		{"omitempty value struct in query and body", TypeScript, specVersion(func(c *apispec.Config[string]) {
			c.SpecialTypes = []apispec.SpecialType{{Type: reflect.TypeFor[testOmitValue](), TSType: "string", KTType: "String", SwiftType: "String", DocType: "string"}}
			c.Routes[0] = apispec.Route{Name: "put", Method: "POST", Path: "/", Req: reflect.TypeFor[testOmitEmptyQuery](), Query: reflect.TypeFor[testOmitEmptyQuery](), Resp: event}
		}), `invalid SDK types: apisdkgen.testOmitEmptyQuery.V: encoding/json/v2 never omits apisdkgen.testOmitValue with omitempty; use omitzero or drop the option`},
		{"omitempty struct with a required field", Kotlin, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testOmitEmptyStruct]() }), `invalid SDK types: apisdkgen.testOmitEmptyStruct.V: encoding/json/v2 never omits apisdkgen.testOpenAPIBase with omitempty; use omitzero or drop the option`},
		{"omitempty variant that may be empty", TypeScript, specVersion(func(c *apispec.Config[string]) {
			sse(reflect.TypeFor[testEmptyVariant](), nil)(c)
			c.Discriminated = []string{"testEmptyVariant"}
		}), `validatetestEmptyVariant: apisdkgen.testEmptyVariant.Text: omitempty omits the variant payload when it encodes as an empty value; use omitzero`},
		{"default error model name collision", TypeScript, specVersion(func(c *apispec.Config[string]) { c.ExtraSeeds = []reflect.Type{reflect.TypeFor[ErrorDetails]()} }), `invalid SDK types: generated type name "ErrorDetails" is shared by apisdkgen.ErrorDetails and apidto.ErrorDetails[string]`},
		{"missing custom error model", TypeScript, specVersion(func(c *apispec.Config[string]) { c.ErrorModel.TypeName = "testMissingError" }), `invalid SDK types: error model type "testMissingError" is not a generated type; seed it with ExtraSeeds or set ErrorModel.TypeName`},
		{"duration", TypeScript, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testDuration]() }), `loading docs: time.Duration has no SDK form; use apidto.Duration`},
		{"time", TypeScript, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testTime]() }), `loading docs: time.Time has no SDK form; use apidto.Time`},
		{"time map key", TypeScript, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testTimeKey]() }), `loading docs: map[apidto.Time]int: apidto.Time is not a map key`},
		{"validator of a special type", TypeScript, specVersion(func(c *apispec.Config[string]) {
			c.ExtraSeeds = append(c.ExtraSeeds, reflect.TypeFor[Time]())
			c.Routes = append(c.Routes, apispec.Route{Name: "ticks", Path: "/ticks", Resp: reflect.TypeFor[apidto.Time](), IsSSE: true})
		}), `invalid SDK types: TypeScript validator "validateTime" of apidto.Time conflicts with another declaration`},
		{"duration map key", Kotlin, specVersion(func(c *apispec.Config[string]) { c.Routes[0].Resp = reflect.TypeFor[testDurationKey]() }), `loading docs: map[apidto.Duration]int: apidto.Duration is not a map key`},
		{"recursive slice in Kotlin", Kotlin, discovery(reflect.TypeFor[testRecursiveSlice](), func(*apispec.Config[testGeneratedErrorCode]) {}), "invalid SDK types: Kotlin does not support recursive container alias apisdkgen.testRecursiveSlice"},
		{"recursive map in Swift", Swift, discovery(reflect.TypeFor[testRecursiveMap](), func(*apispec.Config[testGeneratedErrorCode]) {}), "invalid SDK types: Swift does not support recursive container alias apisdkgen.testRecursiveMap"},
		{"recursive pointer", TypeScript, discovery(reflect.TypeFor[testRecursivePointer](), func(*apispec.Config[testGeneratedErrorCode]) {}), "loading docs: recursive pointer type apisdkgen.testRecursivePointer is unsupported"},
		{"inline recursive struct in Swift", Swift, discovery(reflect.TypeFor[testRecursiveNode](), func(*apispec.Config[testGeneratedErrorCode]) {}), "invalid SDK types: unsupported Swift inline recursive struct apisdkgen.testRecursiveNode"},
		{"recursive container outside SDK packages", TypeScript, discovery(reflect.TypeFor[testRecursiveMap](), func(c *apispec.Config[testGeneratedErrorCode]) { c.SDKPackagePaths = nil }), "loading docs: recursive container apisdkgen.testRecursiveMap must belong to an SDK package or have a SpecialType mapping"},
		{"reflected name collision", TypeScript, discovery(reflect.TypeFor[ClientScope](), func(c *apispec.Config[testGeneratedErrorCode]) {
			c.ExtraSeeds = append(c.ExtraSeeds, reflect.TypeFor[apispec.ClientScope]())
			c.SDKPackagePaths = append(c.SDKPackagePaths, reflect.TypeFor[apispec.ClientScope]().PkgPath())
		}), `invalid SDK types: generated type name "ClientScope" is shared by apisdkgen.ClientScope and apispec.ClientScope`},
		{"TypeScript runtime name", TypeScript, discovery(reflect.TypeFor[APIClient](), func(*apispec.Config[testGeneratedErrorCode]) {}), `invalid SDK types: TypeScript type name "APIClient" conflicts with a generated declaration`},
		{"TypeScript validator helper name", TypeScript, discovery(reflect.TypeFor[ValidatorInput](), func(c *apispec.Config[testGeneratedErrorCode]) { c.Routes[0].IsSSE = true }), `invalid SDK types: TypeScript type name "ValidatorInput" conflicts with a generated declaration`},
		{"Swift runtime name", Swift, discovery(reflect.TypeFor[JSONValue](), func(*apispec.Config[testGeneratedErrorCode]) {}), `invalid SDK types: generated Swift type name "JSONValue" conflicts with a generated declaration`},
		{"Kotlin serializer name", Kotlin, discovery(reflect.TypeFor[testDocAuthKindSerializer](), func(c *apispec.Config[testGeneratedErrorCode]) {
			c.ExtraSeeds = append(c.ExtraSeeds, reflect.TypeFor[testDocAuthKind]())
		}), `invalid SDK types: generated Kotlin type name "testDocAuthKindSerializer" conflicts with a generated declaration`},
		{"non-ASCII error code", TypeScript, discovery(event, func(c *apispec.Config[testGeneratedErrorCode]) {
			c.ErrorCodes = []apispec.ErrorCodeSpec[testGeneratedErrorCode]{{Code: "AÉ", Status: 400}}
		}), `invalid SDK types: invalid TypeScript value name "testGeneratedErrorCodeAé"`},
		{"Kotlin error code catchall", Kotlin, discovery(event, func(c *apispec.Config[testGeneratedErrorCode]) {
			c.ErrorCodes = []apispec.ErrorCodeSpec[testGeneratedErrorCode]{{Code: "OTHER", Status: 400}}
		}), `invalid SDK types: generated Kotlin enum member "testGeneratedErrorCode.Other" conflicts with a generated declaration`},
		{"TypeScript error code constant", TypeScript, discovery(event, func(c *apispec.Config[testGeneratedErrorCode]) {
			c.ErrorCodes = []apispec.ErrorCodeSpec[testGeneratedErrorCode]{{Code: "A_B", Status: 400}, {Code: "A__B", Status: 401}}
		}), `invalid SDK types: TypeScript value name "testGeneratedErrorCodeAB" is duplicated`},
		{"custom source missing for a target", Swift, custom(func(s *apispec.SpecialType) { s.SwiftSource = "" }), `invalid SDK types: custom source for apisdkgen.testCustomMeta is missing for a selected target`},
		{"Kotlin custom symbol collision", Kotlin, custom(func(s *apispec.SpecialType) { s.KotlinSymbols = []string{"JSONPresence"} }), `invalid SDK types: Kotlin custom symbol "JSONPresence" conflicts with a generated declaration`},
		{"Swift custom symbol collision", Swift, custom(func(s *apispec.SpecialType) { s.SwiftSymbols = []string{"JSONValue"} }), `invalid SDK types: Swift custom symbol "JSONValue" conflicts with a generated declaration`},
		{"custom validator collides with helper", TypeScript, custom(func(s *apispec.SpecialType) { s.TSValidator = "asString"; s.TSValidate = "asString(%[1]s,%[2]q)" }), `invalid SDK types: TypeScript custom validator "asString" conflicts with a generated declaration`},
		{"custom validator collides with global", TypeScript, custom(func(s *apispec.SpecialType) { s.TSValidator = "JSON"; s.TSValidate = "JSON(%[1]s)" }), `invalid SDK types: TypeScript custom validator "JSON" conflicts with a generated declaration`},
		{"custom scalar collides with a global", TypeScript, NewVersion("v1", ".", apispec.Config[string]{SpecialTypes: []apispec.SpecialType{{Type: reflect.TypeFor[Date](), TSType: "Date", TSSource: "export type Date = string"}}}), `invalid SDK types: TypeScript type name "Date" conflicts with a generated declaration`},
		{"custom SSE root collides with validator namespace", TypeScript, NewVersion("v1", ".", apispec.Config[string]{SDKPackagePaths: []string{reflect.TypeFor[ValidatorInput]().PkgPath()}, SpecialTypes: []apispec.SpecialType{{Type: reflect.TypeFor[ValidatorInput](), TSType: "ValidatorInput", TSSource: "export interface ValidatorInput {}", TSValidate: "(%[1]s as ValidatorInput)"}}, Routes: []apispec.Route{{Name: "events", Path: "/events", Resp: reflect.TypeFor[ValidatorInput](), IsSSE: true}}}), `invalid SDK types: TypeScript type name "ValidatorInput" conflicts with a generated declaration`},
		{"custom SSE field without validator", TypeScript, custom(func(*apispec.SpecialType) {}, apispec.Route{Name: "events", Path: "/events", Resp: reflect.TypeFor[testMetaEnvelope](), IsSSE: true}), `validatetestMetaEnvelope: testMetaEnvelope.meta: response type apisdkgen.testCustomMeta requires TSValidate`},
		{"custom SSE event without validator", TypeScript, custom(func(*apispec.SpecialType) {}, apispec.Route{Name: "events", Path: "/events", Resp: event, IsSSE: true, SSEEvents: []apispec.SSEEvent{{Name: "custom", Handler: "onCustom", Resp: meta}}}), `invalid SDK types: response type apisdkgen.testCustomMeta requires TSValidate`},
		{"OpenAPI path parameter spelling", TypeScript, specVersion(func(c *apispec.Config[string]) {
			c.Routes = []apispec.Route{{Name: "get", Method: http.MethodGet, Path: "/items/{id}", Resp: event}, {Name: "remove", Method: http.MethodDelete, Path: "/items/{itemID}", Resp: event}}
		}), `OpenAPI document: routes[1] ("remove"): path /items/{itemID} renames the parameters of /items/{id} in routes[0] ("get"); OpenAPI requires one spelling per path`},
		{"OpenAPI duplicate operation", TypeScript, specVersion(func(c *apispec.Config[string]) {
			c.Routes = []apispec.Route{{Name: "get", Method: http.MethodGet, Path: "/items/{id}", Resp: event}, {Name: "events", Path: "/items/{id}", IsSSE: true, Resp: event}}
		}), `OpenAPI document: routes[1] ("events"): GET /items/{id} duplicates routes[0] ("get"); OpenAPI holds one operation per method and path`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "sdk")
			api := NewAPI(root, "FixtureSDK", tc.version)
			api.Languages = []Language{tc.lang}
			if err := api.Generate(); err == nil || err.Error() != "version v1: "+tc.want {
				t.Fatalf("Generate() = %v; want %q", err, "version v1: "+tc.want)
			}
			if _, err := os.Lstat(root); !os.IsNotExist(err) {
				t.Fatalf("invalid specification created output: %v", err)
			}
		})
	}
}

// testGenerateCompatibility compares generated OpenAPI documents with the most
// recent tag in a real Git work tree.
func testGenerateCompatibility(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	seed := reflect.TypeFor[testSDKEvent]()
	released := discoveryConfig(seed)
	released.Routes = append(released.Routes, apispec.Route{Name: "list", Method: "GET", Path: "/list", Resp: seed, IsArray: true})
	added := discoveryConfig(seed)
	added.Routes = append(slices.Clone(released.Routes), apispec.Route{Name: "stream", Method: "GET", Path: "/stream", Resp: seed, IsSSE: true})
	const removedList = "route GET /list list: removed"
	removed := discoveryConfig(seed)
	removed.AcceptBreaks = apispec.AcceptedBreaks{Tag: "v0.2.0", Breaks: []string{removedList}}
	newAPI := func(dir string, versions ...Version) API {
		api := NewAPI(filepath.Join(dir, "sdk"), "FixtureSDK", versions...)
		api.Languages = []Language{TypeScript}
		return api
	}
	// repo returns a work tree with one commit and, when tags is set, tag
	// v0.1.0 on it followed by tag v0.2.0 on a release of v1.
	repo := func(t *testing.T, tags bool) string {
		dir := t.TempDir()
		runGit(t, dir, "init", "-q")
		runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "initial")
		if tags {
			runGit(t, dir, "tag", "v0.1.0")
			api := newAPI(dir, NewVersion("v1", ".", released))
			if err := api.Generate(); err != nil {
				t.Fatal(err)
			}
			runGit(t, dir, "add", "-A")
			runGit(t, dir, "commit", "-q", "-m", "release")
			runGit(t, dir, "tag", "v0.2.0")
		}
		return dir
	}
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			tags     bool
			versions []Version
		}{
			{"unreleased version", false, []Version{NewVersion("v1", ".", released)}},
			{"additive change", true, []Version{NewVersion("v1", ".", added)}},
			{"retired version", true, []Version{NewVersion("v2", ".", discoveryConfig(seed))}},
			{"listed break", true, []Version{NewVersion("v1", ".", removed)}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dir := repo(t, tc.tags)
				if !tc.tags {
					runGit(t, dir, "tag", "v0.1.0")
				}
				api := newAPI(dir, tc.versions...)
				if err := api.Generate(); err != nil {
					t.Fatal(err)
				}
			})
		}
		t.Run("newer baseline", func(t *testing.T) {
			t.Parallel()
			dir := repo(t, true)
			api := newAPI(dir, NewVersion("v1", ".", removed))
			if err := api.Generate(); err != nil {
				t.Fatal(err)
			}
			runGit(t, dir, "add", "-A")
			runGit(t, dir, "commit", "-q", "-m", "break")
			runGit(t, dir, "tag", "v0.3.0")
			if err := api.Verify(); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		t.Run("no tag", func(t *testing.T) {
			t.Parallel()
			api := newAPI(repo(t, false), NewVersion("v1", ".", released))
			const want = "compare with the previous release tag: git describe --tags --abbrev=0 HEAD: exit status 128: fatal: No names found, cannot describe anything.; fetch tags with git fetch --tags"
			if err := api.Generate(); err == nil || err.Error() != want {
				t.Fatalf("Generate: %v", err)
			}
		})
		t.Run("breaking change", func(t *testing.T) {
			t.Parallel()
			api := newAPI(repo(t, true), NewVersion("v1", ".", discoveryConfig(seed)))
			const want = "breaking changes to versions released in v0.2.0; ship them as a new API version or accept them in AcceptBreaks:\nv1: " + removedList
			if err := api.Generate(); err == nil || err.Error() != want {
				t.Fatalf("Generate: %v", err)
			}
			if err := api.Verify(); err == nil || err.Error() != "generate for verification: "+want {
				t.Fatalf("Verify: %v", err)
			}
		})
		for _, tc := range []struct {
			name   string
			change func(*apispec.Config[testGeneratedErrorCode])
			want   string
		}{
			{
				"unlisted break",
				func(c *apispec.Config[testGeneratedErrorCode]) { c.Routes = nil },
				"breaking changes to versions released in v0.2.0; ship them as a new API version or accept them in AcceptBreaks:\nv1: route GET / get: removed\nv1: type testSDKEvent: removed",
			},
			{
				"stale entry",
				func(c *apispec.Config[testGeneratedErrorCode]) { c.Routes = released.Routes },
				"accepted breaks that no longer occur against v0.2.0; remove them from AcceptBreaks:\nv1: " + removedList,
			},
			{
				"older baseline",
				func(c *apispec.Config[testGeneratedErrorCode]) { c.AcceptBreaks.Tag = "v0.1.0" },
				"breaking changes to versions released in v0.2.0; ship them as a new API version or accept them in AcceptBreaks:\nv1: " + removedList,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				cfg := removed
				tc.change(&cfg)
				api := newAPI(repo(t, true), NewVersion("v1", ".", cfg))
				if err := api.Generate(); err == nil || err.Error() != tc.want {
					t.Fatalf("Generate: %v", err)
				}
			})
		}
		t.Run("shallow clone", func(t *testing.T) {
			t.Parallel()
			clone := filepath.Join(t.TempDir(), "clone")
			runGit(t, t.TempDir(), "clone", "-q", "--depth", "1", "file://"+repo(t, true), clone)
			api := newAPI(clone, NewVersion("v1", ".", released))
			const want = "generate for verification: compare with the previous release tag: the clone is shallow; fetch the full history and tags (git fetch --unshallow --tags, or actions/checkout fetch-depth: 0)"
			if err := api.Verify(); err == nil || err.Error() != want {
				t.Fatalf("Verify: %v", err)
			}
		})
	})
}

// runGit runs a Git command in dir with a fixed identity and no user
// configuration.
func runGit(t *testing.T, dir string, args ...string) {
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
}

// specVersion returns a one-route version after applying change.
func specVersion(change func(*apispec.Config[string])) Version {
	cfg := apispec.Config[string]{
		KotlinPackage:   "fixture.api",
		SDKPackagePaths: []string{reflect.TypeFor[testSDKEvent]().PkgPath()},
		Routes:          []apispec.Route{{Name: "getEvent", Method: "GET", Path: "/event", Resp: reflect.TypeFor[testSDKEvent]()}},
	}
	change(&cfg)
	return NewVersion("v1", ".", cfg)
}

// emptyVersion returns a v2 without routes and with string error codes.
func emptyVersion() Version {
	return NewVersion("v2", ".", apispec.Config[string]{
		KotlinPackage: "fixture.v2", APIDocTitle: "Empty API",
		SDKPackagePaths: []string{reflect.TypeFor[testSSEError]().PkgPath()},
		ExtraSeeds:      []reflect.Type{reflect.TypeFor[testSSEError]()},
		ErrorModel:      apispec.ClientErrorModel{TypeName: "testSSEError", TSCodeExpr: `"UNKNOWN"`, TSDetailsExpr: "undefined", KTCodeExpr: `"UNKNOWN"`, KTMessageExpr: "err.message", KTDetailsExpr: "null", SwiftCodeExpr: `"UNKNOWN"`, SwiftMessageExpr: "errResp.message", SwiftDetailsExpr: "nil"},
	})
}

func discoveryConfig(seed reflect.Type) apispec.Config[testGeneratedErrorCode] {
	return apispec.Config[testGeneratedErrorCode]{
		SDKPackagePaths: []string{seed.PkgPath()},
		Routes:          []apispec.Route{{Name: "get", Method: "GET", Path: "/", Resp: seed}},
		ExtraSeeds:      []reflect.Type{reflect.TypeFor[testGeneratedErrorResponse]()},
		ErrorModel:      apispec.ClientErrorModel{TypeName: "testGeneratedErrorResponse", TSDetailsExpr: "undefined", KTDetailsExpr: "null"},
		ErrorCodes:      []apispec.ErrorCodeSpec[testGeneratedErrorCode]{{Code: testGeneratedCodeBadRequest, Status: 400}, {Code: testGeneratedCodeUnknown, Status: 500}},
		KotlinPackage:   "fixture",
	}
}

// compileTypes compiles the generated v1 types and client of one language,
// rejecting unused TypeScript declarations.
func compileTypes(t *testing.T, lang Language, root string) {
	switch lang {
	case TypeScript:
		runCommands(t, filepath.Join(root, "ts", "v1"), sdkCommand(t, "tsc", "--ignoreConfig", "--strict", "--noUnusedLocals", "--noUnusedParameters", "--noEmit", "--target", "ES2022", "types.gen.ts", "api.gen.ts"))
	case Kotlin:
		cp, plugin := kotlinToolchain(t)
		runCommands(t, filepath.Join(root, "kotlin", "src", "main", "kotlin", "fixture"), sdkCommand(t, "kotlinc", "-cp", cp, "-Xplugin="+plugin, "Types.kt", "-d", filepath.Join(t.TempDir(), "types.jar")))
	case Swift:
		skipWithoutSwift(t)
		runCommands(t, filepath.Join(root, "swift", "Sources", "FixtureSDKV1"), sdkCommand(t, "swiftc", "-swift-version", "5", "-parse-as-library", "-emit-library", "Types.swift", "-o", filepath.Join(t.TempDir(), "types.so")))
	}
}

// testDeps is where make test-deps installs the pinned SDK toolchains.
const testDeps = ".test-deps"

// sdkTool returns the path of the named toolchain command: the copy that make
// test-deps pins, else the one in PATH, else "".
func sdkTool(name string) string {
	for _, d := range []string{filepath.Join(testDeps, "node_modules", ".bin"), filepath.Join(testDeps, "bin")} {
		if st, err := os.Stat(filepath.Join(d, name)); err == nil && !st.IsDir() {
			p, err := filepath.Abs(filepath.Join(d, name))
			if err == nil {
				return p
			}
		}
	}
	p, _ := exec.LookPath(name)
	return p
}

// sdkCommand returns the command that runs the named toolchain command with
// args; see [sdkTool]. It fails the test when the command is missing.
func sdkCommand(t *testing.T, name string, args ...string) *exec.Cmd {
	p := sdkTool(name)
	if p == "" {
		t.Fatalf("%s is missing; run make test-deps", name)
	}
	return exec.CommandContext(t.Context(), p, args...)
}

// skipWithoutSwift skips the test where swiftc is missing: make test-deps
// installs Swift on Linux only.
func skipWithoutSwift(t *testing.T) {
	if sdkTool("swiftc") == "" {
		t.Skip("swiftc is missing; run make test-deps to install it")
	}
}

// kotlinJars returns the classpath and serialization plugin that make test-deps
// pins for the Kotlin tests. A missing one is "".
func kotlinJars() (classpath, plugin string) {
	if b, err := os.ReadFile(filepath.Join(testDeps, "kotlin-jars")); err == nil {
		var jars []string
		for j := range strings.FieldsSeq(string(b)) {
			if p, err := filepath.Abs(filepath.Join(testDeps, j)); err == nil {
				jars = append(jars, p)
			}
		}
		classpath = strings.Join(jars, string(os.PathListSeparator))
	}
	p := filepath.Join(testDeps, "kotlin", "lib", "kotlinx-serialization-compiler-plugin.jar")
	if _, err := os.Stat(p); err == nil {
		plugin, _ = filepath.Abs(p)
	}
	return classpath, plugin
}

// kotlinToolchain returns the Kotlin classpath and serialization plugin; see
// [kotlinJars]. It fails the test when either is missing.
func kotlinToolchain(t *testing.T) (classpath, plugin string) {
	classpath, plugin = kotlinJars()
	if classpath == "" || plugin == "" {
		t.Fatal("the Kotlin jars are missing; run make test-deps")
	}
	return classpath, plugin
}

// requireSDKTools fails the test at once, naming everything missing, unless
// the TypeScript and Kotlin toolchains that compile the generated SDKs are
// available. Swift stays optional; see [skipWithoutSwift].
func requireSDKTools(t *testing.T) {
	var missing []string
	for _, n := range []string{"tsc", "node", "kotlinc", "java"} {
		if sdkTool(n) == "" {
			missing = append(missing, n)
		}
	}
	if cp, p := kotlinJars(); cp == "" || p == "" {
		missing = append(missing, "Kotlin jars")
	}
	if len(missing) != 0 {
		t.Fatalf("missing %s; run make test-deps", strings.Join(missing, ", "))
	}
}

// runCommands runs each command in dir and fails with its combined output.
func runCommands(t *testing.T, dir string, cmds ...*exec.Cmd) {
	for _, cmd := range cmds {
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", cmd.Args, err, out)
		}
	}
}

// swiftTransport returns the Linux URLSession byte transport fixture.
func swiftTransport(t *testing.T) string {
	path, err := filepath.Abs(filepath.Join("testdata", "SSETransport.swift"))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// readTree returns every regular file below dir by slash-separated path.
func readTree(t *testing.T, dir string) map[string]string {
	files := map[string]string{}
	if err := fs.WalkDir(os.DirFS(dir), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		data, err := fs.ReadFile(os.DirFS(dir), path)
		if err != nil {
			return err
		}
		files[path] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

var updateGolden = flag.Bool("update", false, "update generated-output golden expectations")

// assertGoldenTree compares files with the golden directory of the test,
// including the set of paths.
func assertGoldenTree(t *testing.T, files map[string]string) {
	dir := filepath.Join("testdata", "golden", t.Name())
	if *updateGolden {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range files {
		assertGolden(t, path, content)
	}
	for path := range readTree(t, dir) {
		if _, ok := files[strings.TrimSuffix(path, ".golden")]; !ok {
			t.Errorf("obsolete golden %s", path)
		}
	}
}

func assertGolden(t *testing.T, name, got string) {
	path := filepath.Join("testdata", "golden", t.Name(), filepath.FromSlash(name)+".golden")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		// #nosec G703 -- The path uses only repository-defined test and fixture names; -update explicitly authorizes writing expectations.
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := fs.ReadFile(os.DirFS("."), filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(string(want), got); diff != "" {
		t.Errorf("%s mismatch (-want +got):\n%s", path, diff)
	}
}

// validateOpenAPI validates a generated document with an independent
// implementation.
func validateOpenAPI(t *testing.T, name, got string) {
	doc, err := openapi3.NewLoader().LoadFromData([]byte(got))
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	// OpenAPI 3.2 has no connect field, so CONNECT belongs in
	// additionalOperations; kin-openapi models it as a fixed field instead.
	for _, item := range doc.Paths.Map() {
		if op := item.AdditionalOperations[http.MethodConnect]; op != nil {
			item.Connect = op
			delete(item.AdditionalOperations, http.MethodConnect)
		}
	}
	if err := doc.Validate(t.Context()); err != nil {
		t.Errorf("validate %s: %v", name, err)
	}
}
