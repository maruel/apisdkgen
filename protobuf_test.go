// Tests for protobuf field coverage, generated schemas and release baselines.

package apisdkgen

import (
	"encoding/json/v2"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/maruel/protobuf"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/apisdkgen/apispec"
)

type protoSample struct {
	Time  apidto.Time `json:"time" protobuf:"1,message,name=time"`
	Count uint64      `json:"count" protobuf:"2,name=count"`
	Token protoToken  `json:"token" protobuf:"3,int64,name=token"`
}

type protoToken int64

func (p *protoToken) MarshalProtoInt64() int64 { return int64(*p) }

func (p *protoToken) UnmarshalProtoInt64(v int64) error {
	*p = protoToken(v)
	return nil
}

// protoID represents a decimal identifier beyond the SDK integer ranges.
type protoID uint64

func (id protoID) IsZero() bool { return id == 0 }

func (id protoID) MarshalText() ([]byte, error) {
	return strconv.AppendUint(nil, uint64(id), 10), nil
}

func (id *protoID) UnmarshalText(b []byte) error {
	if len(b) == 0 {
		*id = 0
		return nil
	}
	n, err := strconv.ParseUint(string(b), 10, 64)
	if err != nil {
		return err
	}
	*id = protoID(n)
	return nil
}

type writeOnlyID uint64

func (id writeOnlyID) MarshalText() ([]byte, error) { return protoID(id).MarshalText() }

type numericID uint64

func (id numericID) MarshalText() ([]byte, error)  { return protoID(id).MarshalText() }
func (id *numericID) UnmarshalText(b []byte) error { return (*protoID)(id).UnmarshalText(b) }

func (numericID) MarshalJSON() ([]byte, error) { return []byte("0"), nil }

const stringIDPrefix = "$id\"\\\x01"

type stringID string

func (id stringID) MarshalText() ([]byte, error) { return []byte(stringIDPrefix + string(id)), nil }
func (id *stringID) UnmarshalText(b []byte) error {
	*id = stringID(strings.TrimPrefix(string(b), stringIDPrefix))
	return nil
}

type protoStats struct {
	Samples  []protoSample     `json:"samples" protobuf:"1,name=samples"`
	Duration *apidto.Duration  `json:"duration,omitzero" protobuf:"2,message,name=duration"`
	History  []apidto.Duration `json:"history" protobuf:"3,message,name=history"`
}

func TestProtobufSchema(t *testing.T) {
	t.Parallel()
	type rawString struct {
		ID stringID `json:"id" protobuf:"1"`
	}
	type losesZero struct {
		ID *protoID `json:"id,omitzero" protobuf:"1,text"`
	}
	type writeOnly struct {
		ID writeOnlyID `json:"id" protobuf:"1,text"`
	}
	type numeric struct {
		ID numericID `json:"id" protobuf:"1,text"`
	}
	type untagged struct {
		ID protoID `json:"id" protobuf:"1"`
	}
	type partial struct {
		Value   string `json:"value" protobuf:"1"`
		Missing string `json:"missing"`
	}
	type nested struct {
		Child partial `json:"child" protobuf:"1"`
	}
	type hidden struct {
		Secret string `json:"-" protobuf:"1"`
	}
	type nullable struct {
		Children []*protoSample `json:"children" protobuf:"1"`
	}
	type omitNil struct {
		Values []string `json:"values,omitzero" protobuf:"1"`
	}
	type seconds struct {
		Value apidto.Time `json:"value" protobuf:"1,text"`
	}
	type legacyTime struct {
		Value apidto.Time `json:"value" protobuf:"1,int64"`
	}
	type legacyDuration struct {
		Value apidto.Duration `json:"value" protobuf:"1,int64"`
	}
	type narrow struct {
		Values []int16 `json:"values" protobuf:"1"`
	}
	type native struct {
		Value *uint `json:"value" protobuf:"1"`
	}
	type dynamic struct {
		Value map[string]any `json:"value" protobuf:"1"`
	}
	stats := reflect.TypeFor[protoStats]()
	testAPI := func(t *testing.T, c apispec.Config[string]) API {
		c.SDKPackagePaths = []string{stats.PkgPath()}
		if c.ProtobufRoots[0] != nil {
			c.ExtraSeeds = c.ProtobufRoots
		}
		api := NewAPI(filepath.Join(t.TempDir(), "sdk"), "Stats", NewVersion("v1", ".", c))
		api.Languages = []Language{TypeScript}
		return api
	}
	for _, tc := range []struct {
		name string
		root reflect.Type
		want string
	}{
		{"nil", nil, "not a generated SDK type"},
		{"pointer zero", reflect.TypeFor[losesZero](), "JSON would omit a present pointer to zero"},
		{"missing text decoder", reflect.TypeFor[writeOnly](), "must implement encoding.TextUnmarshaler"},
		{"inconsistent JSON", reflect.TypeFor[numeric](), "same string in JSON and text"},
		{"native string ID", reflect.TypeFor[rawString](), "requires the protobuf text tag option"},
		{"native integer ID", reflect.TypeFor[untagged](), "requires the protobuf text tag option"},
		{"missing tag", reflect.TypeFor[nested](), "Missing: missing protobuf field number"},
		{"hidden", reflect.TypeFor[hidden](), "hidden from JSON"},
		{"nullable element", reflect.TypeFor[nullable](), "cannot be null"},
		{"nil versus empty", reflect.TypeFor[omitNil](), "cannot distinguish nil and empty"},
		{"seconds", reflect.TypeFor[seconds](), "requires the protobuf message tag option"},
		{"legacy time", reflect.TypeFor[legacyTime](), "int64 requires *apidto.Time to implement Int64Marshaler and Int64Unmarshaler"},
		{"legacy duration", reflect.TypeFor[legacyDuration](), "int64 requires *apidto.Duration to implement Int64Marshaler and Int64Unmarshaler"},
		{"narrow repeated integer", reflect.TypeFor[narrow](), "fixed-width"},
		{"platform-sized optional integer", reflect.TypeFor[native](), "fixed-width"},
		{"dynamic", reflect.TypeFor[dynamic](), "unsupported field type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := apispec.Config[string]{ProtobufRoots: []reflect.Type{tc.root}}
			api := testAPI(t, cfg)
			if err := api.Generate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Generate() = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("unsupported responses", func(t *testing.T) {
		t.Parallel()
		type cycle struct {
			Children []cycle `json:"children" protobuf:"1"`
		}
		type omittedID struct {
			Owner protoID `json:"owner,omitzero" protobuf:"1,text"`
		}
		type omitted struct {
			Count uint64 `json:"count,omitzero" protobuf:"1"`
		}
		type zigzag struct {
			Value int64 `json:"value" protobuf:"1,zigzag"`
		}
		type scalar struct {
			Values []string `json:"values" protobuf:"1"`
		}
		type optionalTime struct {
			Value *apidto.Time `json:"value" protobuf:"1,message"`
		}
		type omittedTime struct {
			Value apidto.Time `json:"value,omitzero" protobuf:"1,message"`
		}
		type durations struct {
			Values []apidto.Duration `json:"values" protobuf:"1,message"`
		}
		for _, tc := range []struct {
			name string
			typ  reflect.Type
			want string
		}{
			{"recursive", reflect.TypeFor[cycle](), "recursive protobuf response"},
			{"omitted counter", reflect.TypeFor[omitted](), "only string fields support omission"},
			{"omitted ID", reflect.TypeFor[omittedID](), "use a pointer with omitempty"},
			{"zigzag", reflect.TypeFor[zigzag](), "unsupported protobuf response field type"},
			{"scalar list", reflect.TypeFor[scalar](), "unsupported protobuf response field type"},
			{"optional time", reflect.TypeFor[optionalTime](), "unsupported protobuf response field type"},
			{"omitted time", reflect.TypeFor[omittedTime](), "only string fields support omission"},
			{"repeated duration", reflect.TypeFor[durations](), "unsupported protobuf response field type"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				cfg := apispec.Config[string]{ProtobufRoots: []reflect.Type{tc.typ}, Routes: []apispec.Route{{Name: "test", Method: "GET", Path: "/test", Resp: tc.typ, ProtobufResponse: true}}}
				api := testAPI(t, cfg)
				if err := api.Generate(); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Generate() = %v, want %q", err, tc.want)
				}
			})
		}
	})
	type timeline struct {
		Times []apidto.Time `json:"times" protobuf:"1,message"`
	}
	for _, tc := range []struct {
		name    string
		root    reflect.Type
		mapping apispec.SpecialType
	}{
		{"custom time array schema", reflect.TypeFor[timeline](), apispec.SpecialType{
			Type: reflect.TypeFor[[]apidto.Time](), TSType: "number[]", DocType: "number[]",
			JSONSchema: `{"type":"array","items":{"type":"number"}}`,
		}},
		{"custom numeric ID schema", reflect.TypeFor[numeric](), apispec.SpecialType{
			Type: reflect.TypeFor[numericID](), TSType: "number", DocType: "number",
			JSONSchema: `{"type":"number"}`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api := testAPI(t, apispec.Config[string]{
				ProtobufRoots: []reflect.Type{tc.root},
				SpecialTypes:  []apispec.SpecialType{tc.mapping},
			})
			if err := api.Generate(); err == nil || !strings.Contains(err.Error(), "unsupported protobuf mapping") {
				t.Fatalf("Generate() = %v, want unsupported protobuf mapping", err)
			}
		})
	}
	t.Run("release", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		runGit(t, dir, "init", "-q")
		runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "initial")
		runGit(t, dir, "tag", "v0.1.0")
		sample := reflect.TypeFor[protoSample]()
		stats := reflect.TypeFor[protoStats]()
		cfg := apispec.Config[string]{
			SDKPackagePaths:  []string{stats.PkgPath()},
			Routes:           []apispec.Route{{Name: "stats", Method: "GET", Path: "/stats", Resp: stats}},
			ProtobufRoots:    []reflect.Type{stats},
			ProtobufReserved: map[reflect.Type][]int{sample: {8, 5}},
		}
		newAPI := func(cfg apispec.Config[string]) API {
			api := NewAPI(filepath.Join(dir, "sdk"), "Stats", NewVersion("v1", ".", cfg), NewVersion("v2", ".", cfg))
			api.Languages = []Language{TypeScript}
			return api
		}
		api := newAPI(cfg)
		if err := api.Generate(); err != nil {
			t.Fatal(err)
		}
		if err := api.Verify(); err != nil {
			t.Fatal(err)
		}
		tree := readTree(t, api.outputDir)
		data := tree["API.v1.proto"]
		const want = `syntax = "proto3";

package stats.v1;

import "google/protobuf/duration.proto";
import "google/protobuf/timestamp.proto";

message protoStats {
  repeated .stats.v1.protoSample samples = 1;
  .google.protobuf.Duration duration = 2;
  repeated .google.protobuf.Duration history = 3;
}

message protoSample {
  reserved 5, 8;
  .google.protobuf.Timestamp time = 1;
  uint64 count = 2;
  int64 token = 3;
}
`
		if data != want || !slices.Equal(cfg.ProtobufReserved[sample], []int{8, 5}) {
			t.Fatalf("unexpected schema or mutated reservations: %s %v", data, cfg.ProtobufReserved)
		}
		if got := tree["API.v2.proto"]; got != strings.ReplaceAll(want, "stats.v1", "stats.v2") {
			t.Fatalf("unexpected v2 schema: %s", got)
		}
		var doc openAPIObject
		if err := json.Unmarshal([]byte(tree["API.v1.openapi.json"]), &doc); err != nil {
			t.Fatal(err)
		}
		msg := doc.Components.Schemas["protoStats"]
		if doc.ProtobufPackage != "stats.v1" || msg == nil || msg.ProtobufMessage != "protoStats" {
			t.Fatalf("unexpected protobuf package or message: %q %+v", doc.ProtobufPackage, msg)
		}
		for k, w := range map[string]protobufProperty{
			"samples":  {Number: 1, Name: "samples", Type: ".stats.v1.protoSample", Label: "repeated"},
			"duration": {Number: 2, Name: "duration", Type: ".google.protobuf.Duration"},
			"history":  {Number: 3, Name: "history", Type: ".google.protobuf.Duration", Label: "repeated"},
		} {
			if got := msg.Properties[k]; got == nil || got.protobufProperty != w {
				t.Errorf("%s = %+v, want %+v", k, got, w)
			}
		}
		p := doc.Components.Schemas["protoSample"].Properties["time"]
		if want := (protobufProperty{Number: 1, Name: "time", Type: ".google.protobuf.Timestamp"}); p == nil || p.protobufProperty != want || p.Type != "number" {
			t.Errorf("time = %+v, want a JSON number and protobuf metadata %+v", p, want)
		}
		// Only OpenAPI is needed to enforce the released protobuf contract.
		runGit(t, dir, "add", "sdk/API.v1.openapi.json", "sdk/API.v2.openapi.json")
		runGit(t, dir, "commit", "-q", "-m", "release")
		runGit(t, dir, "tag", "v0.2.0")
		for _, tc := range []struct {
			name    string
			numbers []int
			want    string
		}{
			{"reserve live number", []int{1, 5, 8}, "field time uses reserved number 1"},
			{"drop retired number", []int{8}, "no longer reserves number 5"},
			{"remove schema", nil, "cannot remove"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				nextCfg := cfg
				if tc.numbers == nil {
					nextCfg.ProtobufRoots = nil
					nextCfg.ProtobufReserved = nil
				} else {
					nextCfg.ProtobufReserved = map[reflect.Type][]int{sample: tc.numbers}
				}
				next := newAPI(nextCfg)
				for _, check := range []func() error{next.Generate, next.Verify} {
					if err := check(); err == nil || !strings.Contains(err.Error(), tc.want) {
						t.Fatalf("got %v, want %q", err, tc.want)
					}
				}
				if got := readTree(t, api.outputDir)["API.v1.proto"]; got != want {
					t.Fatalf("published schema changed: %s", got)
				}
			})
		}
	})
}

type testReading struct {
	Escaped   stringID        `json:"escaped" protobuf:"11,text"`
	Owner     protoID         `json:"owner" protobuf:"7,text"`
	Parent    *protoID        `json:"parent,omitempty" protobuf:"8,text"`
	Alternate *protoID        `json:"alternate" protobuf:"9,text"`
	Related   []protoID       `json:"related" protobuf:"10,text"`
	Delta     int64           `json:"delta" protobuf:"5"`
	At        apidto.Time     `json:"at" protobuf:"1,message"`
	Count     uint64          `json:"count" protobuf:"2"`
	Rate      float64         `json:"rate" protobuf:"3"`
	ID        string          `json:"id" protobuf:"4"`
	Took      apidto.Duration `json:"took" protobuf:"6,message"`
}

type testReadings struct {
	Items   []testReading `json:"items" protobuf:"1"`
	Warning string        `json:"warning,omitempty" protobuf:"2"`
}

// testProtobufClients exercises the same Go wire data through each public SDK.
func testProtobufClients(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[testReadings]()
	cfg := apispec.Config[testGeneratedErrorCode]{
		SDKPackagePaths: []string{typ.PkgPath()},
		KotlinPackage:   "readcheck",
		ErrorCodes:      []apispec.ErrorCodeSpec[testGeneratedErrorCode]{{Code: testGeneratedCodeBadRequest, Status: 400}, {Code: testGeneratedCodeUnknown, Status: 500}},
		ProtobufRoots:   []reflect.Type{typ},
		Routes: []apispec.Route{
			{Name: "readStats", Method: "GET", Path: "/stats/{mode}", Resp: typ, ProtobufResponse: true},
			{Name: "ordinary", Method: "GET", Path: "/ordinary", Resp: typ},
		},
	}
	root := t.TempDir()
	api := NewAPI(root, "ReadSDK", NewVersion("v1", ".", cfg))
	if err := api.Generate(); err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile(os.DirFS(root), "API.v1.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc openAPIObject
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	const message = "readsdk.v1.testReadings"
	content := doc.Paths["/stats/{mode}"].Get.Responses["200"].Content
	if pb := content["application/protobuf"]; pb == nil || pb.ProtobufMessage != message {
		t.Fatalf("unexpected protobuf media type: %+v", pb)
	}
	if content["application/json"].ProtobufMessage != "" || doc.Paths["/ordinary"].Get.Responses["200"].Content["application/protobuf"] != nil {
		t.Fatal("unexpected protobuf metadata on a JSON representation")
	}
	const maxID protoID = 1<<64 - 1
	value := testReadings{Items: []testReading{{Owner: maxID, Parent: new(protoID), Alternate: new(maxID), Related: []protoID{0, maxID}, At: apidto.UnixMilli(-1234), Count: 1<<52 + 3, Delta: -1 << 63, Rate: 23.5, ID: "\u96ea", Took: apidto.Milliseconds(1501)}, {}}, Warning: "retained"}
	wire, err := protobuf.Append(nil, value)
	if err != nil {
		t.Fatal(err)
	}
	// An unknown field from a newer server must not invalidate the snapshot.
	wire = append(wire, 0x98, 0x06, 0x01)
	official, rounded, invalid := testProtobufTimeFixtures(t)
	headerCases := map[string][]string{
		"/stats/header-duplicate": {message, message},
		"/stats/header-joined":    {message + ", " + message},
		"/stats/header-missing":   nil,
		"/stats/header-wrong":     {"readsdk.v1.testReading"},
	}
	for _, lang := range []Language{TypeScript, Kotlin, Swift} {
		t.Run(string(lang), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			calls := map[string]int{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := r.URL.Path
				mu.Lock()
				calls[path]++
				mu.Unlock()
				accept := "application/protobuf, application/json;q=0.9"
				if path == "/stats/default" || path == "/ordinary" {
					accept = "application/json"
				}
				if r.Method != http.MethodGet || r.Header.Get("Accept") != accept || r.Header.Get("Content-Type") != "" {
					t.Errorf("%s: %s %v", path, r.Method, r.Header)
				}
				switch path {
				case "/stats/official-json":
					w.Header().Set("Content-Type", "application/json")
					if err := json.MarshalWrite(w, rounded); err != nil {
						t.Error(err)
					}
				case "/stats/official":
					apidto.SetProtobufHeaders(w.Header(), message)
					_, _ = w.Write(official)
				case "/stats/default", "/stats/legacy", "/ordinary":
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					if err := json.MarshalWrite(w, value); err != nil {
						t.Error(err)
					}
				case "/stats/error":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					e := apidto.Error[testGeneratedErrorCode]{Status: 400, Code: testGeneratedCodeBadRequest, Message: "invalid"}
					if err := json.MarshalWrite(w, e.Response("req")); err != nil {
						t.Error(err)
					}
				case "/stats/binary", "/stats/empty", "/stats/large", "/stats/truncated":
					apidto.SetProtobufHeaders(w.Header(), message)
					w.Header().Set("Content-Type", "Application/Protobuf; version=1")
					switch path {
					case "/stats/binary":
						_, _ = w.Write(wire)
					case "/stats/large":
						// Read known fields after a 4 MiB unknown field.
						_, _ = w.Write([]byte{0x1a, 0x80, 0x80, 0x80, 0x02})
						_, _ = w.Write(make([]byte, 4<<20))
						_, _ = w.Write(wire)
					case "/stats/truncated":
						_, _ = w.Write([]byte{10, 5, 1})
					}
				default:
					if values, ok := headerCases[path]; ok {
						w.Header().Set("Content-Type", "application/protobuf")
						for _, value := range values {
							w.Header().Add("Protobuf-Message", value)
						}
						if path == "/stats/header-wrong" {
							// Also malformed, so the observed error must come from the header check.
							_, _ = w.Write([]byte{10, 5, 1})
						}
						return
					}
					if bad, ok := invalid[path]; ok {
						apidto.SetProtobufHeaders(w.Header(), message)
						_, _ = w.Write(bad)
						return
					}
					t.Errorf("unexpected path %s", path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			fixtures, err := filepath.Abs("testdata")
			if err != nil {
				t.Fatal(err)
			}
			modes := make([]string, 0, len(invalid)+len(headerCases))
			for path := range headerCases {
				modes = append(modes, strings.TrimPrefix(path, "/stats/"))
			}
			for path := range invalid {
				modes = append(modes, strings.TrimPrefix(path, "/stats/"))
			}
			slices.Sort(modes)
			args := append([]string{server.URL}, modes...)
			switch lang {
			case TypeScript:
				source, err := os.ReadFile("testdata/ReadClient.ts")
				if err != nil {
					t.Fatal(err)
				}
				runTypeScript(t, filepath.Join(root, "ts", "v1"), string(source), args...)
			case Kotlin:
				runKotlin(t, filepath.Join(root, "kotlin", "src", "main", "kotlin", "readcheck"), "readcheck.ReadClientKt", []string{"ApiClient.kt", "Types.kt", filepath.Join(fixtures, "ReadClient.kt")}, args...)
			case Swift:
				if runtime.GOOS != "linux" {
					t.Skip("Swift fixture uses Linux byte transport")
				}
				runSwift(t, filepath.Join(root, "swift", "Sources", "ReadSDKV1"), []string{"ApiClient.swift", "Types.swift", filepath.Join(fixtures, "HTTPTransport.swift"), filepath.Join(fixtures, "ReadClient.swift")}, args...)
			}
			mu.Lock()
			for _, path := range []string{"/stats/default", "/ordinary", "/stats/legacy", "/stats/binary", "/stats/empty", "/stats/large", "/stats/truncated", "/stats/error", "/stats/official", "/stats/official-json"} {
				if calls[path] != 1 {
					t.Errorf("%s: got %d calls, want 1", path, calls[path])
				}
			}
			for _, mode := range modes {
				path := "/stats/" + mode
				if calls[path] != 1 {
					t.Errorf("%s: got %d calls, want 1", path, calls[path])
				}
			}
			mu.Unlock()
		})
	}
}

func testProtobufTimeFixtures(t *testing.T) (official []byte, rounded testReadings, invalid map[string][]byte) {
	appendMessage := func(dst []byte, n protowire.Number, v []byte) []byte {
		return protowire.AppendBytes(protowire.AppendTag(dst, n, protowire.BytesType), v)
	}
	timeField := func(dst []byte, pb proto.Message) []byte {
		n := protowire.Number(1)
		if _, ok := pb.(*durationpb.Duration); ok {
			n = 6
		}
		b, err := proto.Marshal(pb)
		if err != nil {
			t.Fatal(err)
		}
		return appendMessage(dst, n, b)
	}
	type testRow struct {
		parts []proto.Message
		at    int64
		took  int64
	}
	rows := []testRow{
		{[]proto.Message{&timestamppb.Timestamp{Seconds: -1}, &timestamppb.Timestamp{Nanos: 999_500_000}, &durationpb.Duration{Nanos: -500_000}}, -1, -1},
		{[]proto.Message{&timestamppb.Timestamp{Seconds: 253_402_300_800}, &timestamppb.Timestamp{Seconds: 1, Nanos: 500_000}, &durationpb.Duration{Nanos: 987_654_321}, &durationpb.Duration{Seconds: 40_000_000_000}}, 1001, 40_000_000_000_988},
		{[]proto.Message{&timestamppb.Timestamp{Seconds: -62_135_596_800}, &durationpb.Duration{Seconds: 315_576_000_000, Nanos: 999_499_999}}, -62_135_596_800_000, 315_576_000_000_999},
		{[]proto.Message{&timestamppb.Timestamp{Seconds: 253_402_300_799, Nanos: 999_499_999}, &durationpb.Duration{Seconds: -315_576_000_000, Nanos: -999_499_999}}, 253_402_300_799_999, -315_576_000_000_999},
		{[]proto.Message{&timestamppb.Timestamp{}, &durationpb.Duration{}}, 0, 0},
		{},
	}
	rounded = testReadings{Items: make([]testReading, 0, len(rows))}
	for i, row := range rows {
		var item []byte
		for _, p := range row.parts {
			item = timeField(item, p)
		}
		want := testReading{At: apidto.UnixMilli(row.at), Took: apidto.Milliseconds(row.took)}
		if i == 0 {
			// A producer may send the protobuf default string explicitly.
			item = appendMessage(item, 7, nil)
			item = appendMessage(item, 8, nil)
			item = appendMessage(item, 10, nil)
			want.Parent = new(protoID)
			want.Related = []protoID{0}
		}
		official = appendMessage(official, 1, item)
		rounded.Items = append(rounded.Items, want)
	}
	var got testReadings
	if err := protobuf.Unmarshal(official, &got); err != nil || !reflect.DeepEqual(got.Items, rounded.Items) {
		t.Fatalf("decode official time messages = %+v, %v, want %+v", got, err, rounded)
	}
	invalid = map[string][]byte{
		"/stats/time-inner-wire":  appendMessage(nil, 1, []byte{0x0a, 0x02, 0x0a, 0x00}),
		"/stats/time-inner-short": appendMessage(nil, 1, []byte{0x0a, 0x01, 0x08}),
		"/stats/time-outer-wire":  appendMessage(nil, 1, []byte{0x08, 0x01}),
	}
	for mode, p := range map[string]proto.Message{
		"time-seconds":    &timestamppb.Timestamp{Seconds: -62_135_596_801},
		"time-nanos":      &timestamppb.Timestamp{Nanos: -1},
		"time-rounds-out": &timestamppb.Timestamp{Seconds: 253_402_300_799, Nanos: 999_500_000},
		"span-seconds":    &durationpb.Duration{Seconds: 315_576_000_001},
		"span-nanos":      &durationpb.Duration{Nanos: -1_000_000_000},
		"span-sign":       &durationpb.Duration{Seconds: -1, Nanos: 1},
		"span-rounds-out": &durationpb.Duration{Seconds: -315_576_000_000, Nanos: -999_500_000},
	} {
		invalid["/stats/"+mode] = appendMessage(nil, 1, timeField(nil, p))
	}
	for path, wire := range invalid {
		if err := protobuf.Unmarshal(wire, &got); err == nil {
			t.Errorf("Go accepted invalid protobuf for %s", path)
		}
	}
	return official, rounded, invalid
}
