// Spec types: Config, Route, SSEEvent, error codes, SpecialType, Storage, encoding/json/v2 field rules

// Package apispec exposes API SDK and storage schema specification types.
//
// # JSON rules
//
// SDKs and [JSON] storage schemas describe what encoding/json/v2 with its
// default options writes and reads; the consumer's servers and readers and
// writers must use it. A "-" tag hides a field, a tag name renames it, and an
// embedded struct, or a field with the embed option, contributes its fields; of
// the fields sharing a name, the only one at the shallowest depth, or the only
// tagged one there, wins. Names match case-sensitively; a field with the
// case:ignore option also reads its name in another case or with dashes and
// underscores, but a schema lists only the name that the writer emits. A nil
// slice or map encodes as [] or {}, never null. A slice or an array of unnamed
// bytes is a base64 string, "" when nil. Two fields of one struct sharing a
// name, an embedded map or [jsontext.Value], which holds unknown members, and the
// string and format options are unsupported. A type with a JSON or text codec
// needs a [SpecialType] entry with the following exception for SDKs.
// SDKs infer a string for a scalar implementing [encoding.TextMarshaler]
// whose pointer implements [encoding.TextUnmarshaler]. Its JSON encoding
// must match its text as a string for every value. The generator checks
// this and the text round trip for the zero value.
// Storage describes time.Time and [jsontext.Value] automatically. SDKs map
// any and [jsontext.Value] (also known as encoding/json.RawMessage) to
// unknown in TypeScript, JsonElement in Kotlin and the generated JSON value
// enum in Swift. Explicit declarations take precedence.
// Without a custom codec, integers and floating-point values are JSON numbers.
//
// # Times and durations
//
// [apidto.Time] and [apidto.Duration] are built in. They count
// milliseconds: Go writes the shortest JSON number of seconds that holds them,
// such as 1700000000.123 or 1.5, a query parameter holds the same number as
// text, and TOML holds a number of seconds as described by [TOML]. A reader
// rounds any number of seconds half away from zero to the millisecond, and so
// does the Kotlin SDK when it writes. TypeScript maps them to Date and a
// number of seconds, Kotlin to kotlin.time.Instant and kotlin.time.Duration,
// and Swift to Date and TimeInterval. Neither type is a map key. SDKs reject
// time.Time and time.Duration, and storage rejects time.Duration. Storage
// reads time.Time only in the files, definitions, and fields of the release
// in the previous Git tag; new ones use [apidto.Time]. Outside a Git work tree,
// as for the release comparison, that rule does not apply.
//
// # Optional protobuf schemas
//
// [Config.ProtobufRoots] selects DTO graphs independently of the JSON routes. Every
// visible JSON field must have a protobuf number, including nested messages.
// Fields with [Config.SpecialTypes] overrides cannot participate in a protobuf graph.
// Use fixed-width 32-bit or 64-bit integer fields. Tag [apidto.Time] and
// [apidto.Duration] with the message option to import google.protobuf.Timestamp
// and google.protobuf.Duration. REST JSON uses numeric seconds independently
// of ProtoJSON.
// A non-pointer scalar or time field defaults to zero when absent. A pointer
// distinguishes absence from an explicit zero. Nil and empty slices are equivalent.
// Repeated elements cannot be null. Use [Config.ProtobufReserved] on the declaring
// message to retain retired numbers in every subsequent release.
//
// [Route.ProtobufResponse] enables client decoding for a subset of these
// graphs. Use string (optionally omitted when empty), float64, int64 (without zigzag), uint64,
// text-encoded scalar values, pointers and slices,
// non-optional scalar [apidto.Time] and [apidto.Duration] fields, and repeated
// nested structs without cycles. Existing SDK
// number limits still apply. Kotlin and Swift reject unsigned counters
// exceeding their signed integer range. TypeScript numbers lose precision
// outside the safe integer range of ±(2^53-1). Request bodies and errors remain JSON.
//
// Use the protobuf text option for text-encoded scalars. An absent value
// decodes to the text of Go zero. Empty protobuf strings must also decode
// to Go zero. A pointer preserves explicit presence, including zero.
//
// # SDK presence and null
//
// An SDK type describes what the server writes; the server reads an absent
// member or null as the zero value. A field without omitempty or omitzero is
// required, and null only if its value can encode as null: a pointer, an
// interface, or a [SpecialType] whose mapped types admit any JSON value. An
// omitempty field is omitted when its value encodes as null, "", [], or {}, so
// it is never null. Generation rejects omitempty on a JSON field that never
// encodes so, such as a bool, a number, a non-empty array, or a struct with a
// required field, and on a discriminated variant payload that may; use omitzero
// there. A type that only the Query field of [Route] reaches keeps omitempty,
// as no JSON encoder writes it. An omitzero field is omitted when its Go value
// is zero, and null only when a non-zero value encodes as null, such as a
// pointer to a nil pointer. A [SpecialType] of a string, slice, map, pointer,
// or interface kind may encode as an empty value, and one of an array kind may
// only when its length is zero. For another kind the generator assumes an empty
// encoding is possible only for opaque values declared in [Config.JSONValues].
//
// TypeScript marks an optional field with ? and a nullable one with | null.
// Kotlin and Swift declare either as a nullable property, and a field that is
// both as JSONPresence, which distinguishes omission from null.
//
// Pointer, slice, and map native SSE roots, embedded pointers, embedded
// structs outside SDKPackagePaths, and Swift dictionary keys that do not map
// to String are unsupported. TypeScript validators support recursive
// structs but not recursive container aliases. Use a wire-specific DTO or
// special mapping when needed.
package apispec

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/maruel/apisdkgen/apidto"
)

// ClientErrorModel describes how generated clients extract API error details.
//
// An empty TypeName selects [apidto.ErrorResponse] of the error-code type C of
// the [Config]: the SDKs declare it as ErrorResponse and its body as ErrorDetails,
// with the code typed by C, so no other generated type may have either name.
// Otherwise TypeName names a generated type, seeded with ExtraSeeds if no route
// reaches it. Each empty expression reads the member of the apidto format,
// except that a custom model has no details in Swift.
type ClientErrorModel struct {
	TypeName string

	TSCodeExpr    string
	TSMessageExpr string
	TSDetailsExpr string

	KTCodeExpr    string
	KTMessageExpr string
	KTDetailsExpr string

	SwiftCodeExpr    string
	SwiftMessageExpr string
	SwiftDetailsExpr string
}

// Config holds configuration for SDK code generation. Generated identifiers and
// query parameter names must be ASCII identifiers. String enums are generated
// when reached through routes, ExtraSeeds, or configured error codes.
type Config[C ~string] struct {
	Routes       []Route
	ClientScopes []ClientScope
	// ProtobufRoots selects named SDK structs for a standalone proto3
	// schema. Each JSON field in the graph needs a maruel/protobuf tag.
	// This does not enable HTTP transport or change the JSON clients.
	ProtobufRoots []reflect.Type
	// ProtobufReserved lists retired field numbers by message type.
	// Keep reservations across releases, including for nested DTOs.
	ProtobufReserved map[reflect.Type][]int
	// SDKPackagePaths lists the packages whose named types the SDKs declare.
	// With routes and the default ErrorModel, it includes the package of C,
	// whose type the error code has.
	SDKPackagePaths []string
	// ExtraSeeds adds types that are not reachable through routes or error codes.
	ExtraSeeds         []reflect.Type
	DocumentExtraSeeds bool

	ErrorModel      ClientErrorModel
	KotlinPackage   string // Dotted Kotlin namespace, distinct for each version.
	APIDocTitle     string
	APIDocIntro     string
	ErrorDoc        string
	SectionComments map[string]string
	// StringTypes declares types encoded as one string, including text lists
	// used as a single query parameter. JSONSchema optionally constrains the string.
	StringTypes []TypeSchema
	// JSONValues declares opaque values passed through without client validation.
	JSONValues []JSONValue
	// ClientSources supplies consumer-owned code for named SDK types.
	ClientSources []ClientSource
	// SpecialTypes is the legacy mapping mechanism. Migrate to StringTypes,
	// JSONValues or ClientSources before the next breaking release.
	SpecialTypes []SpecialType
	// Discriminated names types whose kind field selects a payload field. The
	// clients reject a value that lacks the payload of its kind and accept an
	// unknown kind; the Kotlin constructor also rejects it.
	// If kind has known string enum values, matching optional JSON fields are
	// required variant payloads; other fields are common metadata. Without enum
	// values, all optional fields are treated as variant payloads.
	Discriminated []string
	ErrorCodes    []ErrorCodeSpec[C]
	AcceptBreaks  AcceptedBreaks
}

// Validate checks specification metadata independently of the selected outputs.
//
// The generator additionally checks output-specific requirements, such as
// KotlinPackage, generated-name conflicts, and query-field resolution, and the
// OpenAPI path rules described on [Route].
// Custom target-language expressions and DTO field mappings are checked during
// generation or compilation, rather than by this method.
func (c *Config[C]) Validate() error {
	for i, t := range c.ExtraSeeds {
		if t == nil {
			return fmt.Errorf("ExtraSeeds[%d]: type must not be nil", i)
		}
	}
	specialTypes := map[reflect.Type]struct{}{}
	for i := range c.SpecialTypes {
		special := &c.SpecialTypes[i]
		if special.Type == nil {
			return fmt.Errorf("SpecialTypes[%d]: type must not be nil", i)
		}
		if err := checkTimeEntry(special.Type); err != nil {
			return fmt.Errorf("SpecialTypes[%d]: %w", i, err)
		}
		if _, ok := specialTypes[special.Type]; ok {
			return fmt.Errorf("SpecialTypes[%d]: duplicate type %s", i, special.Type)
		}
		specialTypes[special.Type] = struct{}{}
		if (special.TSSource != "" && special.TSType != special.Type.Name()) || (special.KotlinSource != "" && special.KTType != special.Type.Name()) || (special.SwiftSource != "" && special.SwiftType != special.Type.Name()) ||
			((special.TSSource != "" || special.KotlinSource != "" || special.SwiftSource != "") && !isIdentifier(special.Type.Name())) {
			return fmt.Errorf("SpecialTypes[%d]: source mapping must name its Go type", i)
		}
		if special.TSValidator != "" && (special.TSSource == "" || !isIdentifier(special.TSValidator) || special.TSValidate == "") {
			return fmt.Errorf("SpecialTypes[%d]: TSValidator requires TypeScript source, a valid name, and TSValidate", i)
		}
		if special.JSONSchema != "" && !isJSONObject(special.JSONSchema) {
			return fmt.Errorf("SpecialTypes[%d]: JSONSchema must be a JSON object", i)
		}
		for j, dep := range special.Dependencies {
			if dep == nil {
				return fmt.Errorf("SpecialTypes[%d]: Dependencies[%d] must not be nil", i, j)
			}
		}
	}
	for i, m := range c.StringTypes {
		if err := checkSchema(specialTypes, m.Type, m.JSONSchema); err != nil {
			return fmt.Errorf("StringTypes[%d]: %w", i, err)
		}
	}
	for i, m := range c.JSONValues {
		if err := checkSchema(specialTypes, m.Type, m.JSONSchema); err != nil {
			return fmt.Errorf("JSONValues[%d]: %w", i, err)
		}
	}
	for i := range c.ClientSources {
		if err := c.ClientSources[i].validate(specialTypes); err != nil {
			return fmt.Errorf("ClientSources[%d]: %w", i, err)
		}
	}
	names := map[string]struct{}{}
	for i := range c.ClientScopes {
		scope := &c.ClientScopes[i]
		if !isIdentifier(scope.Name) {
			return fmt.Errorf("ClientScopes[%d]: invalid name %q", i, scope.Name)
		}
		if _, ok := names[scope.Name]; ok {
			return fmt.Errorf("ClientScopes[%d]: duplicate name %q", i, scope.Name)
		}
		names[scope.Name] = struct{}{}
		if err := validatePath(scope.PathPrefix); err != nil {
			return fmt.Errorf("ClientScopes[%d]: %w", i, err)
		}
		if !isIdentifier(scope.Parameter) || !slices.Contains(extractPathParams(scope.PathPrefix), scope.Parameter) {
			return fmt.Errorf("ClientScopes[%d]: parameter %q must occur in PathPrefix", i, scope.Parameter)
		}
	}
	for i := range c.Routes {
		route := &c.Routes[i]
		if route.ProtobufResponse && !slices.Contains(c.ProtobufRoots, route.Resp) {
			return fmt.Errorf("routes[%d] (%q): protobuf response must be in ProtobufRoots", i, route.Name)
		}
		if err := route.Validate(); err != nil {
			return fmt.Errorf("routes[%d] (%q): %w", i, route.Name, err)
		}
	}
	if code := reflect.TypeFor[C](); c.DefaultErrorModel() && code.PkgPath() != "" {
		if !slices.Contains(c.SDKPackagePaths, code.PkgPath()) {
			return fmt.Errorf("error code type %s: add package %q to SDKPackagePaths", code, code.PkgPath())
		}
	}
	return nil
}

// DefaultErrorModel reports whether the clients of c decode an error response
// as [apidto.ErrorResponse] of C, under the name ErrorResponse: c has routes
// and no ErrorModel.TypeName.
func (c *Config[C]) DefaultErrorModel() bool {
	return len(c.Routes) > 0 && c.ErrorModel.TypeName == ""
}

// AcceptedBreaks acknowledges the breaking changes that one API version takes
// against its release in the Git tag Tag. Breaks lists each message exactly as
// the release comparison reports it after the version name, such as
// `route GET /list list: removed`.
//
// While Tag is the baseline, the most recent tag reachable from HEAD, the
// comparison passes only when it reports exactly Breaks: an unlisted break
// fails, and so does a listed break that no longer occurs. The comparison
// ignores the list whenever Tag is not the baseline, including a mistyped Tag,
// so the consumer deletes it once a newer tag becomes the baseline.
type AcceptedBreaks struct {
	Tag    string
	Breaks []string
}

// ErrorCodeSpec describes an API error code for docs and generated constants.
type ErrorCodeSpec[C ~string] struct {
	Code   C
	Status int
}

// ClientScope binds one path parameter in a named TypeScript client factory.
type ClientScope struct {
	Name       string
	PathPrefix string
	Parameter  string
}

// ProtobufPackage returns the proto3 package for the SDK name and version
// passed to the generator. Use the same inputs when registering server routes.
func ProtobufPackage(sdkName, version string) string {
	return strings.ToLower(sdkName) + "." + version
}

// Route describes a single API endpoint for generated clients and docs. Req
// supplies the JSON body; path placeholders and query parameters are independent
// inputs. Typed queries work for JSON endpoints and SSE, including reconnecting
// streams. When a type is used for both body and query, native clients get a
// separate <Type>Query DTO, and TypeScript query fields may be absent without
// weakening the body type.
//
// Every API version also yields an OpenAPI document, which holds one operation
// per method and path. Within a Config, each method and path, ignoring
// parameter names, has at most one route; an empty Method of an SSE route
// counts as GET, and an empty Path as "/". Routes sharing a path, ignoring
// parameter names, must spell its parameter names identically.
type Route struct {
	Name      string
	Doc       string
	Method    string
	Path      string
	Category  string
	Req       reflect.Type
	Resp      reflect.Type
	IsArray   bool
	IsSSE     bool
	SSEEvents []SSEEvent
	// QueryParams lists required string arguments for routes without a typed query.
	QueryParams []string
	// Query is a named struct whose query-tagged fields supply URL parameters.
	// It is independent of the JSON request body and cannot be combined with QueryParams.
	// Strings, numbers, booleans, and types mapped to those scalar representations
	// are supported. Absent optional values are omitted; supplied empty strings,
	// zero, and false are sent.
	// Query tags on fields hidden from JSON are invalid.
	Query      reflect.Type
	HeadersArg bool
	// SkipContentNegotiation suppresses automatic OpenAPI responses for
	// routes that do not enforce content negotiation. By default, OpenAPI
	// documents 406 for an unacceptable response media type and, for routes
	// with a request body, 415 for an unsupported request media type.
	SkipContentNegotiation bool
	// ProtobufResponse offers binary success responses on a negotiated GET.
	// Resp must appear in [Config.ProtobufRoots]. JSON remains the default.
	// OpenAPI identifies the fully qualified message in x-protobuf-message
	// on the application/protobuf media type of the 200 response.
	// On component schemas the same extension holds the short name
	// relative to the document's x-protobuf-package.
	ProtobufResponse bool
}

// ProtobufMessage returns the fully qualified protobuf response message
// for a validated route, or an empty string for a JSON-only or SSE route.
// At registration, pass the result of [ProtobufPackage] as pkg and retain
// the message name for [apidto.SetProtobufHeaders].
func (r *Route) ProtobufMessage(pkg string) string {
	if !r.ProtobufResponse {
		return ""
	}
	return pkg + "." + r.Resp.Name()
}

// Validate checks the route's metadata independently of any selected output.
// Generated-name conflicts, DTO field mappings, and the OpenAPI path rules
// described on [Route] are checked by the generator.
func (r *Route) Validate() error {
	if !isIdentifier(r.Name) {
		return fmt.Errorf("invalid name %q", r.Name)
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
	case "":
		if !r.IsSSE {
			return errors.New("HTTP method is required")
		}
	default:
		return fmt.Errorf("unsupported HTTP method %q", r.Method)
	}
	if r.ProtobufResponse && (r.Method != http.MethodGet || r.IsSSE || r.IsArray || r.Req != nil || r.SkipContentNegotiation) {
		return errors.New("protobuf responses require a negotiated unary GET without a request body")
	}
	if r.IsSSE && r.Method != "" && r.Method != http.MethodGet {
		return errors.New("SSE method must be GET")
	}
	if r.IsSSE {
		switch {
		case r.Req != nil:
			return errors.New("SSE routes do not support request types")
		case r.IsArray:
			return errors.New("SSE routes do not support array responses")
		case r.HeadersArg:
			return errors.New("SSE routes do not support custom header arguments")
		}
	}
	if err := validatePath(r.Path); err != nil {
		return err
	}
	if err := validateNamedType("response", r.Resp); err != nil {
		return err
	}
	if r.Req != nil {
		if err := validateNamedType("request", r.Req); err != nil {
			return err
		}
	}
	if r.Query != nil {
		if err := validateNamedType("query", r.Query); err != nil {
			return err
		}
		if r.Query.Kind() != reflect.Struct {
			return errors.New("query type must be a struct")
		}
		if len(r.QueryParams) != 0 {
			return errors.New("typed query cannot be combined with QueryParams")
		}
	}
	parameters := map[string]struct{}{}
	for _, name := range extractPathParams(r.Path) {
		parameters[name] = struct{}{}
	}
	for _, name := range r.QueryParams {
		if !isIdentifier(name) {
			return fmt.Errorf("invalid query parameter %q", name)
		}
		if _, ok := parameters[name]; ok {
			return fmt.Errorf("duplicate parameter %q", name)
		}
		parameters[name] = struct{}{}
	}
	if !r.IsSSE && len(r.SSEEvents) != 0 {
		return errors.New("SSEEvents requires IsSSE")
	}
	events := map[string]struct{}{"message": {}}
	handlers := map[string]struct{}{}
	for i, event := range r.SSEEvents {
		_, duplicateEvent := events[event.Name]
		if event.Name == "" || duplicateEvent {
			return fmt.Errorf("SSEEvents[%d]: event name %q is empty or duplicated", i, event.Name)
		}
		events[event.Name] = struct{}{}
		_, duplicateHandler := handlers[event.Handler]
		if !isIdentifier(event.Handler) || duplicateHandler {
			return fmt.Errorf("SSEEvents[%d]: handler %q is invalid or duplicated", i, event.Handler)
		}
		handlers[event.Handler] = struct{}{}
		if event.Resp != nil {
			if err := validateNamedType("response", event.Resp); err != nil {
				return fmt.Errorf("SSEEvents[%d]: %w", i, err)
			}
		}
	}
	return nil
}

// SSEEvent describes a named event emitted in addition to an SSE route's
// primary message event. A nil Resp denotes a payloadless notification.
type SSEEvent struct {
	Name    string
	Handler string
	Resp    reflect.Type
}

// TypeSchema describes a Go type using a JSON Schema 2020-12 object.
type TypeSchema struct {
	Type       reflect.Type
	JSONSchema string
}

// JSONValue is opaque to clients (unknown, JsonElement and JSONValue).
// DocType defaults to JSONValue. JSONSchema optionally describes the wire value.
type JSONValue struct {
	Type       reflect.Type
	DocType    string
	JSONSchema string
}

// ClientSource declares a named Go type and its codecs in each selected SDK.
// Each source must declare the Go type's name. The consumer tests its codecs.
type ClientSource struct {
	Type                                reflect.Type
	TSSource, KotlinSource, SwiftSource string
	// Dependencies lists DTOs referenced by the source.
	Dependencies []reflect.Type
	// TSValidate formats the response check with %[1]s for the value
	// and %[2]q for its path. TSValidator names its exported helper.
	TSValidate, TSValidator string
	// List additional top-level declarations for collision checks.
	KotlinSymbols, SwiftSymbols []string
}

func (s *ClientSource) validate(seen map[reflect.Type]struct{}) error {
	if err := checkSchema(seen, s.Type, ""); err != nil {
		return err
	}
	if !isIdentifier(s.Type.Name()) || s.Type.PkgPath() == "" {
		return errors.New("source requires a named Go type")
	}
	if s.TSSource == "" && s.KotlinSource == "" && s.SwiftSource == "" {
		return errors.New("at least one source is required")
	}
	if s.TSValidator != "" && (s.TSSource == "" || !isIdentifier(s.TSValidator) || s.TSValidate == "") {
		return errors.New("TSValidator requires TypeScript source, a valid name, and TSValidate")
	}
	for j, dep := range s.Dependencies {
		if dep == nil {
			return fmt.Errorf("source.Dependencies[%d] must not be nil", j)
		}
	}
	return nil
}

// SpecialType defines custom mappings for Go types that need non-standard serialization.
// For a named custom wire type, provide source for each selected language and
// use the Go type's name in the corresponding type mapping. The consumer owns
// the supplied code and must test that its codecs preserve the wire format.
// TSValidate validates it in a response; TSValidator identifies an exported
// function when that expression calls one from TSSource.
type SpecialType struct {
	Type       reflect.Type
	TSType     string // TypeScript type
	KTType     string // Kotlin type
	SwiftType  string // Swift type
	DocType    string // API doc type
	TSValidate string // TS validator format string: %[1]s=pathExpr, %[2]q=pathLit
	// Source strings define the named type and its codecs in each target language.
	// Each source may include imports and must declare the mapped Go type's name.
	TSSource     string
	KotlinSource string
	SwiftSource  string
	// Dependencies are Go DTO types referenced by the supplied source.
	Dependencies []reflect.Type
	// JSONSchema is a JSON Schema 2020-12 object describing the wire value in
	// the OpenAPI document. Without it, the schema is unconstrained and carries
	// DocType as its description. [Storage] requires it.
	JSONSchema string
	// TSValidator names an exported function in TSSource used by TSValidate.
	TSValidator string
	// KotlinSymbols and SwiftSymbols list every additional top-level declaration
	// in the corresponding source so generated-name collisions can be rejected.
	KotlinSymbols []string
	SwiftSymbols  []string
}

// Format selects the struct tags and presence rules of a persisted encoding.
type Format string

const (
	// JSON follows the JSON rules of the package documentation.
	//
	// The reader decodes an absent key as its zero value, so no field is
	// required, and null as the zero value, so each field, element, and map
	// value admits null. The exception is a value, neither a pointer nor an
	// interface, whose UnmarshalJSON or UnmarshalJSONFrom method receives the
	// null: its explicit schema applies verbatim.
	//
	// time.Time is an RFC 3339 string or null, and [jsontext.Value], the same
	// type as encoding/json's RawMessage, any value; an entry for them replaces that
	// schema. An apidto time type is a number or null.
	JSON Format = "JSON"
	// TOML follows github.com/pelletier/go-toml/v2 decoding. An absent key
	// decodes as its zero value, so no field is required, and TOML has no null.
	// A "-" tag hides a field and a tag name renames it; tag options do not
	// change decoding. An embedded struct without a tag name is flattened after
	// the fields of its level, and the first field of a name wins. A byte
	// slice has no TOML form and needs a SpecialTypes entry.
	//
	// An apidto time type is a TOML integer or float of seconds, such as
	// timeout = 1.5, written in plain decimal: underscores, a leading "+",
	// hexadecimal, octal, binary, inf, and nan fail to load. go-toml/v2 reads
	// such a number exactly, and also reads the text form as a string. It writes the number only when the encoder
	// enables its unstable marshaler interface, as in
	// toml.NewEncoder(w).EnableMarshalerInterface(); toml.Marshal writes a
	// string, which the schema rejects.
	TOML Format = "TOML"
)

// Storage describes the Go types persisted in one format, such as the records
// of a JSON Lines table or a configuration file. Its schema defines every
// named type reachable from Types through the fields that Format reads.
// A type in Types must not have its own schema.
//
// Interface types and types with a custom marshaler or unmarshaler need an
// explicit schema: for JSON, see [JSON]; for TOML, an entry in SpecialTypes
// for a type with a text codec. Storage reads only the Type and JSONSchema of
// each entry, so it can share entries with an SDK [Config].
type Storage struct {
	Format Format
	Types  []reflect.Type
	// Schemas declares storage constraints independently of client codecs.
	Schemas      []TypeSchema
	SpecialTypes []SpecialType
	// Cache marks data that readers discard when its version differs, so a
	// new version may replace the released one instead of being its copy.
	Cache bool
}

// Validate checks the specification without reading the types' fields.
func (s *Storage) Validate() error {
	if s.Format != JSON && s.Format != TOML {
		return fmt.Errorf("unsupported format %q; want %s or %s", s.Format, JSON, TOML)
	}
	specials := map[reflect.Type]struct{}{}
	for i := range s.SpecialTypes {
		special := &s.SpecialTypes[i]
		if special.Type == nil {
			return fmt.Errorf("SpecialTypes[%d]: type must not be nil", i)
		}
		if err := checkTimeEntry(special.Type); err != nil {
			return fmt.Errorf("SpecialTypes[%d]: %w", i, err)
		}
		if _, ok := specials[special.Type]; ok {
			return fmt.Errorf("SpecialTypes[%d]: duplicate type %s", i, special.Type)
		}
		specials[special.Type] = struct{}{}
		if !isJSONObject(special.JSONSchema) {
			return fmt.Errorf("SpecialTypes[%d]: JSONSchema of %s must be a JSON object", i, special.Type)
		}
	}
	for i, m := range s.Schemas {
		if err := checkSchema(specials, m.Type, m.JSONSchema); err != nil {
			return fmt.Errorf("storage.Schemas[%d]: %w", i, err)
		}
		if m.JSONSchema == "" {
			return fmt.Errorf("storage.Schemas[%d]: JSONSchema of %s must be a JSON object", i, m.Type)
		}
	}
	if len(s.Types) == 0 {
		return errors.New("at least one storage type is required")
	}
	for i, t := range s.Types {
		if err := validateNamedType("storage", t); err != nil {
			return fmt.Errorf("types[%d]: %w", i, err)
		}
		if slices.Contains(s.Types[:i], t) {
			return fmt.Errorf("types[%d]: duplicate type %s", i, t)
		}
	}
	return nil
}

func checkSchema(seen map[reflect.Type]struct{}, t reflect.Type, schema string) error {
	if t == nil {
		return errors.New("type must not be nil")
	}
	if err := checkTimeEntry(t); err != nil {
		return err
	}
	if _, ok := seen[t]; ok {
		return fmt.Errorf("duplicate type %s", t)
	}
	seen[t] = struct{}{}
	if schema != "" && !isJSONObject(schema) {
		return errors.New("JSONSchema must be a JSON object")
	}
	return nil
}

// checkTimeEntry rejects a SpecialTypes entry for t that replaces the built-in
// apidto time mapping.
func checkTimeEntry(t reflect.Type) error {
	if t == reflect.TypeFor[apidto.Time]() || t == reflect.TypeFor[apidto.Duration]() {
		return fmt.Errorf("%s is built in", t)
	}
	return nil
}

func isJSONObject(s string) bool {
	var schema map[string]jsontext.Value
	return json.Unmarshal([]byte(s), &schema) == nil && schema != nil
}

func validateNamedType(label string, t reflect.Type) error {
	if t == nil {
		return fmt.Errorf("%s type is required", label)
	}
	if t.Name() == "" {
		return fmt.Errorf("%s type %s must be named", label, t)
	}
	if !isIdentifier(t.Name()) {
		return fmt.Errorf("%s type %s must have an ASCII identifier name", label, t)
	}
	return nil
}

func validatePath(path string) error {
	if path != "" && !strings.HasPrefix(path, "/") {
		return fmt.Errorf("path %q must start with /", path)
	}
	remainder := pathParamRe.ReplaceAllString(path, "")
	if strings.ContainsAny(remainder, "{}\r\n\t ?#") {
		return fmt.Errorf("path %q contains malformed parameters or URL delimiters", path)
	}
	seen := map[string]struct{}{}
	for _, name := range extractPathParams(path) {
		if !isIdentifier(name) {
			return fmt.Errorf("path %q has invalid parameter %q", path, name)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("path %q repeats parameter %q", path, name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

var identifierRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var pathParamRe = regexp.MustCompile(`\{(\w+)\}`)

func isIdentifier(name string) bool {
	return identifierRe.MatchString(name)
}

func extractPathParams(path string) []string {
	matches := pathParamRe.FindAllStringSubmatch(path, -1)
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m[1]
	}
	return out
}
