// Tests for storage schema generation, verification, and release compatibility.

package apisdkgen

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/apisdkgen/apispec"
	"github.com/pelletier/go-toml/v2"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

type testStoredState string

// testStoredTime encodes as JSON with its own methods.
type testStoredTime int64

func (v testStoredTime) MarshalJSON() ([]byte, error) {
	return strconv.AppendInt(nil, int64(v), 10), nil
}

func (v *testStoredTime) UnmarshalJSON(b []byte) error {
	n, err := strconv.ParseInt(string(b), 10, 64)
	*v = testStoredTime(n)
	return err
}

// testStoredRecord decodes with its own method only.
type testStoredRecord struct{}

func (*testStoredRecord) UnmarshalJSON([]byte) error { return nil }

// testStoredValue is an interface persisted through an explicit schema.
type testStoredValue interface{ storedValue() }

type testStoredText string

func (testStoredText) storedValue() {}

// testStoredCode has a text codec. encoding/json/v2 reads null into it as
// zero without calling UnmarshalText.
type testStoredCode int

func (c testStoredCode) MarshalText() ([]byte, error) {
	return strconv.AppendInt(nil, int64(c), 10), nil
}

func (c *testStoredCode) UnmarshalText(b []byte) error {
	n, err := strconv.ParseInt(string(b), 10, 64)
	*c = testStoredCode(n)
	return err
}

// testStoredOctet is a named byte, which encoding/json/v2 encodes as a number.
type testStoredOctet uint8

type testStoredBase struct {
	ID   int64 `json:"id"`
	Kind string
	Rev  int64 `json:"rev"`
}

// TestStoredMeta is exported so that encoding/json/v2 can allocate it when
// embedded by pointer.
type TestStoredMeta struct {
	Name  string `json:"name"` // Shadowed by the shallower testStoredRow.Name.
	Class string `json:"Kind"` // Shadows the untagged testStoredBase.Kind.
	Rev   int64  `json:"rev"`  // Conflicts with testStoredBase.Rev.
	Owner string `json:"owner"`
}

type testStoredAudit struct {
	By string `json:"by"`
}

type testStoredItem struct {
	Count int `json:"count"`
}

type testStoredItems []testStoredItem

type testStoredRow struct {
	testStoredBase
	*TestStoredMeta

	Audit  testStoredAudit   `json:",embed"`
	Name   string            `json:"name"`
	Note   string            `json:"note,omitempty"`
	Parent *testStoredRow    `json:"parent,omitempty"`
	State  testStoredState   `json:"state"`
	Tags   []string          `json:"tags"`
	Labels map[string]string `json:"labels,omitzero"`
	Blob   []byte            `json:"blob,omitempty"`
	At     testStoredTime    `json:"at"`
	Items  testStoredItems   `json:"items"`
	Extra  any               `json:"extra,omitempty"`
	Cache  string            `json:"-"`

	Index   uint32                  `json:"index"`
	Small   int8                    `json:"small"`
	Ratio   float32                 `json:"ratio"`
	Hash    [2]byte                 `json:"hash"`
	ByState map[testStoredState]int `json:"byState"`
	ByID    map[int64]string        `json:"byID"`
	Value   testStoredValue         `json:"value"`
	Seen    apidto.Time             `json:"seen"`
	Spent   *apidto.Duration        `json:"spent"`
	Raw     jsontext.Value          `json:"raw"`
	Code    testStoredCode          `json:"code"`
	Octets  []testStoredOctet       `json:"octets"`
}

type testTOMLLog struct {
	Level string `toml:"level"`
	Debug bool   `toml:"debug"`
}

type testTOMLPath struct {
	Path string `toml:"path"`
}

type testTOMLServer struct {
	HTTP string `toml:"http"`
}

type testTOMLFile struct {
	testTOMLLog
	testTOMLPath `toml:"named"`

	Level   int              `toml:"level"`
	Server  testTOMLServer   `toml:"server"`
	Backup  *testTOMLServer  `toml:"backup,omitempty"`
	Mirror  testTOMLServer   `toml:"mirror,inline"`
	Mode    testStoredState  `toml:"mode"`
	Hosts   []string         `toml:"hosts"`
	Limits  map[string]int64 `toml:"limits"`
	Timeout testStoredTime   `toml:"timeout"`
	Secret  string           `toml:"-"`
	Verbose bool
	Ports   map[uint16]string `toml:"ports"`
	Weight  float32           `toml:"weight"`
	Seen    apidto.Time       `toml:"seen"`
	Spent   *apidto.Duration  `toml:"spent"`
}

// testStorageSource documents the fixtures like a consumer's data package.
const testStorageSource = `package v1

// testStoredRow is one persisted row.
type testStoredRow struct {
	// Name identifies the row.
	Name string
}

// testStoredState is a row's lifecycle.
type testStoredState string

const (
	// testStoredStateActive accepts changes.
	testStoredStateActive testStoredState = "active"
	testStoredStateDone   testStoredState = "done"
)
`

func TestStorageSchema(t *testing.T) {
	t.Parallel()
	timeSchema := apispec.SpecialType{Type: reflect.TypeFor[testStoredTime](), JSONSchema: `{"type": "integer", "minimum": 0}`}
	codeSchema := apispec.SpecialType{Type: reflect.TypeFor[testStoredCode](), JSONSchema: `{"type": "string", "pattern": "^-?[0-9]+$"}`}
	asJSON := func(types ...reflect.Type) apispec.Storage {
		return apispec.Storage{Format: apispec.JSON, Types: types}
	}
	asTOML := func(types ...reflect.Type) apispec.Storage {
		return apispec.Storage{Format: apispec.TOML, Types: types}
	}
	// schemaPath returns the schema path of a data package holding source.
	schemaPath := func(t *testing.T, dir, source string) string {
		path := filepath.Join(dir, "data", "v1", "schema.json")
		writeStorageSource(t, path, source)
		return path
	}
	t.Run("Generate", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			t.Run("JSON", func(t *testing.T) {
				t.Parallel()
				spec := asJSON(reflect.TypeFor[testStoredRow]())
				spec.SpecialTypes = []apispec.SpecialType{timeSchema, codeSchema, {Type: reflect.TypeFor[any](), JSONSchema: `{}`}, {Type: reflect.TypeFor[testStoredValue](), JSONSchema: `{"type": "string"}`}}
				row := testStoredRow{
					testStoredBase: testStoredBase{ID: 1, Kind: "shadowed", Rev: 2},
					TestStoredMeta: &TestStoredMeta{Name: "shadowed", Class: "i", Rev: 3, Owner: "j"},
					Audit:          testStoredAudit{By: "k"}, Name: "a", Note: "b", State: "done", Tags: []string{"c"},
					Labels: map[string]string{"d": "e"}, Blob: []byte("f"), At: 2, Items: testStoredItems{{Count: 3}}, Extra: []any{nil},
					Index: 4, Small: -5, Ratio: 0.5, Hash: [2]byte{6, 7}, ByState: map[testStoredState]int{"done": 8}, ByID: map[int64]string{-9: "g"}, Value: testStoredText("h"),
					Raw: jsontext.Value(`{"m":[null]}`), Code: -10, Octets: []testStoredOctet{11},
					Seen: apidto.UnixMilli(1700000000123), Spent: new(apidto.Milliseconds(-1500)),
				}
				row.Parent = &testStoredRow{Name: "parent", State: "active"}
				schema := generateStorage(t, schemaPath(t, t.TempDir(), testStorageSource), spec)
				validate := storedValidator(t, schema, "testStoredRow")
				data, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
				if err := validate(value); err != nil {
					t.Fatal(err)
				}
				// Every key may be absent.
				if err := validate(map[string]any{}); err != nil {
					t.Fatal(err)
				}
				// The schema admits null exactly where encoding/json/v2 reads it.
				raw, err := json.Marshal(schema)
				if err != nil {
					t.Fatal(err)
				}
				var doc jsonSchemaDocument[struct {
					Properties map[string]any `json:"properties"`
				}]
				if err := json.Unmarshal(raw, &doc); err != nil {
					t.Fatal(err)
				}
				for name := range doc.Defs["testStoredRow"].Properties {
					schemaErr := validate(map[string]any{name: nil})
					readErr := json.Unmarshal([]byte(`{"`+name+`":null}`), &testStoredRow{})
					if (schemaErr == nil) != (readErr == nil) {
						t.Errorf("%s: null: schema: %v; encoding/json/v2: %v", name, schemaErr, readErr)
					}
				}
			})
			t.Run("TOML", func(t *testing.T) {
				t.Parallel()
				file := testTOMLFile{
					testTOMLLog: testTOMLLog{Level: "shadowed", Debug: true}, Path: "a",
					Level: 1, Server: testTOMLServer{HTTP: "b"}, Backup: &testTOMLServer{HTTP: "c"}, Mirror: testTOMLServer{HTTP: "d"},
					Mode: "active", Hosts: []string{"e"}, Limits: map[string]int64{"f": 2}, Timeout: 3, Secret: "g", Verbose: true,
					Ports: map[uint16]string{80: "h"}, Weight: 0.5, Seen: apidto.UnixMilli(1700000000123), Spent: new(apidto.Milliseconds(-1500)),
				}
				schema := generateStorage(t, schemaPath(t, t.TempDir(), testStorageSource), asTOML(reflect.TypeFor[testTOMLFile]()))
				// The marshaler interface writes each apidto time as a number.
				var b strings.Builder
				if err := toml.NewEncoder(&b).EnableMarshalerInterface().Encode(file); err != nil {
					t.Fatal(err)
				}
				data := []byte(b.String())
				var read testTOMLFile
				if err := toml.Unmarshal(data, &read); err != nil || read.Seen != file.Seen || read.Spent == nil || *read.Spent != *file.Spent {
					t.Fatalf("Unmarshal(%s) = %v, %v; want seen and spent of %v", data, read, err, file)
				}
				var value map[string]any
				if err := toml.Unmarshal(data, &value); err != nil {
					t.Fatal(err)
				}
				validate := storedValidator(t, schema, "testTOMLFile")
				if err := validate(value); err != nil {
					t.Fatal(err)
				}
				// Every key may be absent.
				if err := validate(map[string]any{}); err != nil {
					t.Fatal(err)
				}
				// An integer is seconds; a string is not a schema number.
				if err := validate(map[string]any{"seen": int64(30)}); err != nil {
					t.Fatal(err)
				}
				if err := toml.Unmarshal([]byte("seen = 30"), &read); err != nil || read.Seen != apidto.UnixMilli(30000) {
					t.Fatalf("Unmarshal(seen = 30) = %d, %v; want 30 s", read.Seen.UnixMilli(), err)
				}
				if err := validate(map[string]any{"seen": "30"}); err == nil {
					t.Fatal("a string validated as seconds")
				}
			})
			t.Run("outside a Git work tree", func(t *testing.T) {
				t.Parallel()
				// Without a release, time.Time is not checked.
				s := NewStorageSchema(schemaPath(t, t.TempDir(), "package v1\n"), asJSON(reflect.TypeFor[testStoredItem](), reflect.TypeFor[testStoredTimes]()))
				if err := s.Generate(); err != nil {
					t.Fatal(err)
				}
				if err := s.Verify(); err != nil {
					t.Fatal(err)
				}
			})
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name string
				spec apispec.Storage
				want string
			}{
				{"invalid specification", apispec.Storage{Format: apispec.JSON}, "invalid storage specification: at least one storage type is required"},
				{"marshaler without schema", asJSON(reflect.TypeFor[testStoredRow]()),
					"testStoredRow.At: apisdkgen.testStoredTime has a custom marshaler or unmarshaler; give it a JSONSchema in SpecialTypes"},
				{"unmarshaler without schema", asJSON(reflect.TypeFor[testStoredRecord]()),
					"apisdkgen.testStoredRecord has a custom marshaler or unmarshaler; give it a JSONSchema in SpecialTypes"},
				{"root with its own schema", apispec.Storage{Format: apispec.JSON, Types: []reflect.Type{reflect.TypeFor[testStoredCode]()}, SpecialTypes: []apispec.SpecialType{codeSchema}},
					"types[0]: apisdkgen.testStoredCode has its own schema; list the types that hold it"},
				{"string option", asJSON(func() reflect.Type {
					type T struct {
						N int64 `json:"n,string"`
					}
					return reflect.TypeFor[T]()
				}()), "apisdkgen.T.N: json option string is not supported; use an explicit wire field or a SpecialTypes entry"},
				{"format option", asJSON(func() reflect.Type {
					type T struct {
						B []byte `json:"b,format:hex"`
					}
					return reflect.TypeFor[T]()
				}()), "apisdkgen.T.B: json option format:hex is not supported; use an explicit wire field or a SpecialTypes entry"},
				{"name shared within a struct", asJSON(func() reflect.Type {
					type T struct {
						A string `json:"x"`
						B string `json:"x"` //nolint:govet // Deliberately tests a conflict that encoding/json/v2 rejects.
					}
					return reflect.TypeFor[T]()
				}()), `apisdkgen.T: fields A and B share the JSON name "x"`},
				{"duration", asJSON(func() reflect.Type {
					type T struct {
						D time.Duration `json:"d"`
					}
					return reflect.TypeFor[T]()
				}()), "T.D: time.Duration has no storage form; store apidto.Duration"},
				{"TOML duration", asTOML(func() reflect.Type {
					type T struct {
						D time.Duration `toml:"d"`
					}
					return reflect.TypeFor[T]()
				}()), "T.D: time.Duration has no storage form; store apidto.Duration"},
				{"unexported embedded pointer", asJSON(reflect.TypeFor[testStoredRef]()),
					"apisdkgen.testStoredRef.testStoredBase: encoding/json/v2 cannot allocate an unexported embedded pointer to read its fields; embed it by value or export it"},
				{"embedded fallback", asJSON(func() reflect.Type {
					type T struct {
						Unknown map[string]any `json:",embed"`
					}
					return reflect.TypeFor[T]()
				}()), "apisdkgen.T.Unknown: embedded map[string]interface {} holds unknown members; embed only structs"},
				{"interface without schema", apispec.Storage{Format: apispec.JSON, Types: []reflect.Type{reflect.TypeFor[testStoredRow]()}, SpecialTypes: []apispec.SpecialType{timeSchema}},
					"testStoredRow.Extra: interface type interface {} needs a JSONSchema in SpecialTypes"},
				{"TOML byte slice", asTOML(reflect.TypeFor[testStoredItemBytes]()), "testStoredItemBytes.Data: byte slice []uint8 has no TOML form; give it a JSONSchema in SpecialTypes"},
				{"time map key", asJSON(func() reflect.Type {
					type T struct {
						M map[apidto.Time]int `json:"m"`
					}
					return reflect.TypeFor[T]()
				}()), "T.M: map[apidto.Time]int: apidto.Time is not a map key"},
				{"TOML duration map key", asTOML(func() reflect.Type {
					type T struct {
						M map[apidto.Duration]int `toml:"m"`
					}
					return reflect.TypeFor[T]()
				}()), "T.M: map[apidto.Duration]int: apidto.Duration is not a map key"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					path := schemaPath(t, t.TempDir(), "package v1\n")
					want := "storage schema " + path + ": " + tc.want
					s := NewStorageSchema(path, tc.spec)
					if err := s.Generate(); err == nil || err.Error() != want {
						t.Fatalf("Generate: %v; want %s", err, want)
					}
				})
			}
		})
	})
	t.Run("Verify", func(t *testing.T) {
		t.Parallel()
		path := schemaPath(t, t.TempDir(), "package v1\n")
		s := NewStorageSchema(path, asJSON(reflect.TypeFor[testStoredItem]()))
		if err := s.Verify(); err == nil || err.Error() != "storage schema is stale:\nmissing: "+path {
			t.Fatalf("Verify: %v", err)
		}
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.Verify(); err == nil || err.Error() != "storage schema is stale:\nchanged: "+path {
			t.Fatalf("Verify: %v", err)
		}
	})
	t.Run("compatibility", func(t *testing.T) {
		t.Parallel()
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git is not installed")
		}
		const enumAB = "package v1\ntype E string\nconst (EA E = \"a\"; EB E = \"b\")\n"
		const enumA = "package v1\ntype E string\nconst EA E = \"a\"\n"
		withTime := func(s apispec.Storage, schema string) apispec.Storage {
			s.SpecialTypes = []apispec.SpecialType{{Type: reflect.TypeFor[testStoredTime](), JSONSchema: schema}}
			return s
		}
		// release returns the schema path of a work tree whose tag v1.0.0
		// releases the schema of old, generated beside source.
		release := func(t *testing.T, old apispec.Storage, source string) string {
			dir := t.TempDir()
			runGit(t, dir, "init", "-q")
			runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "initial")
			runGit(t, dir, "tag", "v0.1.0")
			// The release predates the rule that new storage stores
			// apidto.Time instead of time.Time.
			path := schemaPath(t, dir, source)
			s := NewStorageSchema(path, old)
			content, _, err := s.render()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			runGit(t, dir, "add", "-A")
			runGit(t, dir, "commit", "-q", "-m", "release")
			runGit(t, dir, "tag", "v1.0.0")
			return path
		}
		type change struct {
			name                 string
			old, cur             apispec.Storage
			oldSource, curSource string
		}
		// regenerate replaces the source of tc's released schema and generates
		// its current schema.
		regenerate := func(t *testing.T, tc *change) (string, error) {
			oldSource := cmp.Or(tc.oldSource, "package v1\n")
			path := release(t, tc.old, oldSource)
			writeStorageSource(t, path, cmp.Or(tc.curSource, oldSource))
			s := NewStorageSchema(path, tc.cur)
			return path, s.Generate()
		}
		t.Run("new version", func(t *testing.T) {
			t.Parallel()
			item := asJSON(reflect.TypeFor[testStoredItem]())
			// bump releases data/v1, optionally with data/v2, then removes
			// data/v1 unless keep is set and generates data/v2 with spec.
			bump := func(t *testing.T, spec apispec.Storage, keep, releaseNext bool) (string, error) {
				dir := t.TempDir()
				runGit(t, dir, "init", "-q")
				runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "initial")
				runGit(t, dir, "tag", "v0.1.0")
				v1 := schemaPath(t, dir, "package v1\n")
				generatePath(t, v1, item)
				v2 := filepath.Join(dir, "data", "v2", "schema.json")
				writeStorageSource(t, v2, "package v2\n")
				if releaseNext {
					generatePath(t, v2, item)
				}
				runGit(t, dir, "add", "-A")
				runGit(t, dir, "commit", "-q", "-m", "release")
				runGit(t, dir, "tag", "v1.0.0")
				if !keep {
					if err := os.RemoveAll(filepath.Dir(v1)); err != nil {
						t.Fatal(err)
					}
				}
				s := NewStorageSchema(v2, spec)
				return v2, s.Generate()
			}
			t.Run("valid", func(t *testing.T) {
				t.Parallel()
				cache := item
				cache.Cache = true
				for _, tc := range []struct {
					name        string
					spec        apispec.Storage
					keep, ready bool
				}{
					{name: "copy beside the released version", spec: item, keep: true},
					{name: "released successor retires the old version", spec: item, ready: true},
					{name: "cache replaces its released version", spec: cache},
				} {
					t.Run(tc.name, func(t *testing.T) {
						t.Parallel()
						if _, err := bump(t, tc.spec, tc.keep, tc.ready); err != nil {
							t.Fatal(err)
						}
					})
				}
			})
			t.Run("error", func(t *testing.T) {
				t.Parallel()
				path, err := bump(t, item, false, false)
				want := "storage schema " + path + ": unreleased, while " + filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(path))), "data", "v1", "schema.json") + " released in v1.0.0 is gone; copy the released version instead of renaming it, and remove it only after a release ships its successor"
				if err == nil || err.Error() != want {
					t.Fatalf("Generate: %v; want %s", err, want)
				}
			})
		})
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []change{
				{name: "field without omitempty added", old: asJSON(func() reflect.Type {
					type T struct {
						A string `json:"a"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T struct {
						A string `json:"a"`
						B string `json:"b"`
					}
					return reflect.TypeFor[T]()
				}())},
				{name: "omitempty added and pointer becomes a value", old: asJSON(func() reflect.Type {
					type T struct {
						Tags []string `json:"tags"`
						N    *int     `json:"n"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T struct {
						Tags []string `json:"tags,omitempty"`
						N    int      `json:"n"`
					}
					return reflect.TypeFor[T]()
				}())},
				{name: "enum value added", old: asJSON(func() reflect.Type {
					type E string
					type T struct {
						E E `json:"e"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type E string
					type T struct {
						E E `json:"e"`
					}
					return reflect.TypeFor[T]()
				}()), oldSource: enumA, curSource: enumAB},
				{name: "field moves into a named type", old: asJSON(func() reflect.Type {
					type T struct {
						A string `json:"a"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type K string
					type T struct {
						A K `json:"a"`
					}
					return reflect.TypeFor[T]()
				}())},
				{name: "field moves into a named enum", old: asJSON(func() reflect.Type {
					type T struct {
						E string `json:"e"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type E string
					type T struct {
						E E `json:"e"`
					}
					return reflect.TypeFor[T]()
				}()), curSource: enumA},
				{name: "map key size narrowed", old: asJSON(func() reflect.Type {
					type T struct {
						M map[int64]string `json:"m"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T struct {
						M map[int8]string `json:"m"`
					}
					return reflect.TypeFor[T]()
				}())},
				{name: "map key size widened", old: asJSON(func() reflect.Type {
					type T struct {
						M map[int8]string `json:"m"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T struct {
						M map[int64]string `json:"m"`
					}
					return reflect.TypeFor[T]()
				}())},
				{name: "sized integer widened", old: asJSON(func() reflect.Type {
					type T struct {
						A uint16 `json:"a"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T struct {
						A uint32 `json:"a"`
					}
					return reflect.TypeFor[T]()
				}())},
				{name: "explicit schema changed", old: withTime(asJSON(reflect.TypeFor[testStoredTimeRow]()), `{"type": "integer", "minimum": 0}`),
					cur: withTime(asJSON(reflect.TypeFor[testStoredTimeRow]()), `{"type": "integer"}`)},
				{name: "sized integer narrowed", old: asJSON(func() reflect.Type {
					type T struct {
						A int64 `json:"a"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T struct {
						A uint16 `json:"a"`
					}
					return reflect.TypeFor[T]()
				}())},
				{name: "explicit schema default changed", old: withTime(asJSON(reflect.TypeFor[testStoredTimeRow]()), `{"type": "integer", "default": 0}`),
					cur: withTime(asJSON(reflect.TypeFor[testStoredTimeRow]()), `{"type": "integer", "default": 1}`)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					if _, err := regenerate(t, &tc); err != nil {
						t.Fatal(err)
					}
				})
			}
			t.Run("unreleased schema", func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				runGit(t, dir, "init", "-q")
				runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "initial")
				runGit(t, dir, "tag", "v1.0.0")
				generatePath(t, schemaPath(t, dir, "package v1\n"), asJSON(reflect.TypeFor[testStoredItem]()))
			})
			t.Run("time.Time below a released version", func(t *testing.T) {
				t.Parallel()
				v1 := release(t, asJSON(reflect.TypeFor[testStoredItem]()), "package v1\n")
				data := filepath.Dir(filepath.Dir(v1))
				if err := os.Rename(filepath.Dir(v1), filepath.Join(data, "v2")); err != nil {
					t.Fatal(err)
				}
				runGit(t, data, "add", "-A")
				runGit(t, data, "commit", "-q", "-m", "v2 only")
				runGit(t, data, "tag", "v2.0.0")
				writeStorageSource(t, v1, "package v1\n")
				generatePath(t, v1, asJSON(reflect.TypeFor[testStoredTimes]()))
			})
			t.Run("released time.Time kept", func(t *testing.T) {
				t.Parallel()
				type testStoredTimes struct {
					At    time.Time          `json:"at"`
					List  testStoredTimeList `json:"list"`
					Since apidto.Time        `json:"since"`
				}
				path, err := regenerate(t, &change{old: asJSON(reflect.TypeFor[testStoredTimes]()), cur: asJSON(reflect.TypeFor[testStoredTimes]())})
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(path) //nolint:gosec // The path is in the test's temporary directory.
				if err != nil {
					t.Fatal(err)
				}
				schema, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
				at := time.Date(2026, 11, 27, 12, 34, 56, 789, time.FixedZone("", -7*3600))
				row, err := json.Marshal(testStoredTimes{At: at, List: testStoredTimeList{at}, Since: apidto.FromTime(at)})
				if err != nil {
					t.Fatal(err)
				}
				value, err := jsonschema.UnmarshalJSON(bytes.NewReader(row))
				if err != nil {
					t.Fatal(err)
				}
				if err := storedValidator(t, schema, "testStoredTimes")(value); err != nil {
					t.Fatalf("%s: %v", row, err)
				}
			})
		})
		t.Run("new time.Time", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				change

				want string
			}{
				{change{name: "field", old: asJSON(reflect.TypeFor[testStoredTimes]()), cur: asJSON(func() reflect.Type {
					type testStoredTimes struct {
						At    time.Time          `json:"at"`
						List  testStoredTimeList `json:"list"`
						Since time.Time          `json:"since"`
					}
					return reflect.TypeFor[testStoredTimes]()
				}())}, "testStoredTimes.since"},
				{change{name: "definition", old: asJSON(reflect.TypeFor[testStoredTimes]()), cur: asJSON(func() reflect.Type {
					type U struct {
						At time.Time `json:"at"`
					}
					type testStoredTimes struct {
						At   time.Time          `json:"at"`
						List testStoredTimeList `json:"list"`
						U    U                  `json:"u"`
					}
					return reflect.TypeFor[testStoredTimes]()
				}())}, "U.at"},
				{change{name: "named slice", old: asJSON(reflect.TypeFor[testStoredTimes]()), cur: asJSON(func() reflect.Type {
					type testTimes []time.Time
					type testStoredTimes struct {
						At   time.Time          `json:"at"`
						List testStoredTimeList `json:"list"`
						More testTimes          `json:"more"`
					}
					return reflect.TypeFor[testStoredTimes]()
				}())}, "testTimes"},
				{change{name: "TOML field with a SpecialTypes entry", old: asTOML(func() reflect.Type {
					type T struct {
						A string `toml:"a"`
					}
					return reflect.TypeFor[T]()
				}()), cur: func() apispec.Storage {
					type T struct {
						A  string    `toml:"a"`
						At time.Time `toml:"at"`
					}
					s := asTOML(reflect.TypeFor[T]())
					s.SpecialTypes = []apispec.SpecialType{{Type: reflect.TypeFor[time.Time](), JSONSchema: `{"type": "string"}`}}
					return s
				}()}, "T.at"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					path, err := regenerate(t, &tc.change)
					want := "storage schema " + path + ": " + tc.want + ": time.Time is only for released storage versions; store apidto.Time"
					if err == nil || err.Error() != want {
						t.Fatalf("Generate: %v; want %s", err, want)
					}
				})
			}
			t.Run("unreleased schema", func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				runGit(t, dir, "init", "-q")
				runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "initial")
				runGit(t, dir, "tag", "v1.0.0")
				path := schemaPath(t, dir, "package v1\n")
				want := "storage schema " + path + ": testStoredTimes.at: time.Time is only for released storage versions; store apidto.Time"
				s := NewStorageSchema(path, asJSON(reflect.TypeFor[testStoredTimes]()))
				if err := s.Generate(); err == nil || err.Error() != want {
					t.Fatalf("Generate: %v; want %s", err, want)
				}
			})
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				change

				want string
			}{
				{change{name: "type removed", old: asJSON(reflect.TypeFor[testStoredItem](), reflect.TypeFor[testStoredBase]()), cur: asJSON(reflect.TypeFor[testStoredItem]())},
					"type testStoredBase: removed"},
				{change{name: "kind changed", old: asJSON(func() reflect.Type {
					type T struct {
						A string `json:"a"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T string
					return reflect.TypeFor[T]()
				}())}, `type T: kind changed from "object" to "other"`},
				{change{name: "enum value removed", old: asJSON(func() reflect.Type {
					type E string
					type T struct {
						E E `json:"e"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type E string
					type T struct {
						E E `json:"e"`
					}
					return reflect.TypeFor[T]()
				}()), oldSource: enumAB, curSource: enumA}, `type E: value "b" removed`},
				{change{name: "definition changed", old: asJSON(func() reflect.Type {
					type L []string
					return reflect.TypeFor[L]()
				}()), cur: asJSON(func() reflect.Type {
					type L []int64
					return reflect.TypeFor[L]()
				}())}, `type L: type changed from "(string | null)[]" to "(integer(int64) | null)[]"`},
				{change{name: "field removed", old: asJSON(func() reflect.Type {
					type T struct {
						A string `json:"a"`
						B string `json:"b"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T struct {
						A string `json:"a"`
					}
					return reflect.TypeFor[T]()
				}())}, `type T: field "b" removed`},
				{change{name: "field type changed", old: asJSON(func() reflect.Type {
					type T struct {
						A string `json:"a"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T struct {
						A int64 `json:"a"`
					}
					return reflect.TypeFor[T]()
				}())}, `type T: field "a" type changed from "string | null" to "integer(int64) | null"`},
				{change{name: "custom codec pointer becomes a value", old: withTime(asJSON(func() reflect.Type {
					type T struct {
						At *testStoredTime `json:"at"`
					}
					return reflect.TypeFor[T]()
				}()), `{"type": "integer"}`), cur: withTime(asJSON(func() reflect.Type {
					type T struct {
						At testStoredTime `json:"at"`
					}
					return reflect.TypeFor[T]()
				}()), `{"type": "integer"}`)}, `type T: field "at" no longer accepts null`},
				{change{name: "byte array length changed", old: asJSON(func() reflect.Type {
					type T struct {
						H [2]byte `json:"h"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T struct {
						H [3]byte `json:"h"`
					}
					return reflect.TypeFor[T]()
				}())}, `type T: field "h" type changed from {"contentEncoding":"base64","pattern":"^([A-Za-z0-9+/]{4}){0}[A-Za-z0-9+/]{3}=$","type":"string"} | null to {"contentEncoding":"base64","pattern":"^([A-Za-z0-9+/]{4}){1}$","type":"string"} | null`},
				{change{name: "map key type changed", old: asJSON(func() reflect.Type {
					type T struct {
						M map[string]int64 `json:"m"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type T struct {
						M map[int64]int64 `json:"m"`
					}
					return reflect.TypeFor[T]()
				}())}, `type T: field "m" type changed from "Record<string, integer(int64) | null> | null" to {"additionalProperties":{"anyOf":[{"format":"int64","type":"integer"},{"type":"null"}]},"propertyNames":{"format":"int64","pattern":"^-?[0-9]+$","type":"string"},"type":"object"} | null`},
				{change{name: "map key enum value removed", old: asJSON(func() reflect.Type {
					type E string
					type T struct {
						M map[E]string `json:"m"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asJSON(func() reflect.Type {
					type E string
					type T struct {
						M map[E]string `json:"m"`
					}
					return reflect.TypeFor[T]()
				}()), oldSource: enumAB, curSource: enumA}, `type E: value "b" removed`},
				{change{name: "TOML tag renames a field", old: asTOML(func() reflect.Type {
					type T struct {
						A string `toml:"a"`
					}
					return reflect.TypeFor[T]()
				}()), cur: asTOML(func() reflect.Type {
					type T struct {
						A string `toml:"b"`
					}
					return reflect.TypeFor[T]()
				}())}, `type T: field "a" removed`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					path, err := regenerate(t, &tc.change)
					want := "breaking changes to " + path + " released in v1.0.0; ship them as a new storage version:\n" + tc.want
					if err == nil || err.Error() != want {
						t.Fatalf("Generate: %v; want %s", err, want)
					}
				})
			}
			t.Run("unsupported released dialect", func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				path := schemaPath(t, dir, "package v1\n")
				if err := os.WriteFile(path, []byte(`{"$schema": "http://json-schema.org/draft-07/schema#"}`), 0o600); err != nil {
					t.Fatal(err)
				}
				runGit(t, dir, "init", "-q")
				runGit(t, dir, "add", "-A")
				runGit(t, dir, "commit", "-q", "-m", "release")
				runGit(t, dir, "tag", "v1.0.0")
				s := NewStorageSchema(path, asJSON(reflect.TypeFor[testStoredItem]()))
				const want = `v1.0.0:schema.json: unsupported JSON Schema dialect "http://json-schema.org/draft-07/schema#"; want https://json-schema.org/draft/2020-12/schema`
				if err := s.Generate(); err == nil || err.Error() != want {
					t.Fatalf("Generate: %v; want %s", err, want)
				}
			})
			t.Run("no tag", func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				runGit(t, dir, "init", "-q")
				runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "initial")
				s := NewStorageSchema(schemaPath(t, dir, "package v1\n"), asJSON(reflect.TypeFor[testStoredItem]()))
				const want = "compare with the previous release tag: git describe --tags --abbrev=0 HEAD: exit status 128: fatal: No names found, cannot describe anything.; fetch tags with git fetch --tags"
				if err := s.Generate(); err == nil || err.Error() != want {
					t.Fatalf("Generate: %v; want %s", err, want)
				}
			})
			t.Run("shallow clone", func(t *testing.T) {
				t.Parallel()
				path := release(t, asJSON(reflect.TypeFor[testStoredItem]()), "package v1\n")
				clone := filepath.Join(t.TempDir(), "clone")
				runGit(t, t.TempDir(), "clone", "-q", "--depth", "1", "file://"+filepath.Dir(filepath.Dir(filepath.Dir(path))), clone)
				s := NewStorageSchema(filepath.Join(clone, "data", "v1", "schema.json"), asJSON(reflect.TypeFor[testStoredItem]()))
				const want = "generate for verification: compare with the previous release tag: the clone is shallow; fetch the full history and tags (git fetch --unshallow --tags, or actions/checkout fetch-depth: 0)"
				if err := s.Verify(); err == nil || err.Error() != want {
					t.Fatalf("Verify: %v; want %s", err, want)
				}
			})
		})
	})
}

type testStoredTimeRow struct {
	At testStoredTime `json:"at"`
}

// testStoredTimes holds time.Time in a field and in a named slice, as storage
// released before apidto does.
type testStoredTimes struct {
	At   time.Time          `json:"at"`
	List testStoredTimeList `json:"list"`
}

type testStoredTimeList []time.Time

type testStoredRef struct {
	*testStoredBase
}

type testStoredItemBytes struct {
	Data []byte `toml:"data"`
}

// writeStorageSource writes the Go source of the data package holding path.
func writeStorageSource(t *testing.T, path, source string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "types.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
}

// generatePath generates the schema of spec at path.
func generatePath(t *testing.T, path string, spec apispec.Storage) { //nolint:gocritic // Keep the value API during the storage schema migration.
	s := NewStorageSchema(path, spec)
	if err := s.Generate(); err != nil {
		t.Fatal(err)
	}
}

// generateStorage generates the schema of spec at path, compares it with the
// test's golden, and returns it decoded.
func generateStorage(t *testing.T, path string, spec apispec.Storage) any { //nolint:gocritic // Keep the value API during the storage schema migration.
	generatePath(t, path, spec)
	data, err := os.ReadFile(path) //nolint:gosec // The path is in the test's temporary directory.
	if err != nil {
		t.Fatal(err)
	}
	assertGolden(t, "schema.json", string(data))
	schema, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// storedValidator returns a function that validates a value against
// definition name of schema with an independent implementation that asserts
// formats and rejects properties that the schema omits.
func storedValidator(t *testing.T, schema any, name string) func(any) error {
	var closeObjects func(any)
	closeObjects = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if _, ok := v["properties"]; ok {
				if _, ok := v["additionalProperties"]; !ok {
					v["additionalProperties"] = false
				}
			}
			for _, c := range v {
				closeObjects(c)
			}
		case []any:
			for _, c := range v {
				closeObjects(c)
			}
		}
	}
	closeObjects(schema)
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource("schema.json", schema); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("schema.json#/$defs/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return s.Validate
}
