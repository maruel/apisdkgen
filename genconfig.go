// SDK generation configuration and configured type helpers.

package apisdkgen

import (
	"cmp"
	"encoding"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/apisdkgen/apispec"
)

var (
	kotlinReservedNames              = []string{"ApiClient", "ApiException", "Boolean", "ByteArray", "ByteStringSerializer", "Double", "Duration", "DurationSerializer", "Float", "Instant", "InstantSerializer", "Int", "JSONPresence", "JSONPresenceSerializer", "JsonDecoder", "JsonElement", "JsonEncoder", "JsonNull", "JsonUnquotedLiteral", "List", "Long", "Map", "String"}
	swiftReservedNames               = []string{"ApiClient", "ApiError", "Bool", "Data", "Date", "Double", "Float", "Int", "JSONPresence", "JSONValue", "String", "TimeInterval"}
	typeScriptValidatorReservedNames = []string{"Array", "JSON", "Math", "Number", "Object", "ObjectValue", "Record", "TypeError", "ValidatorInput", "ValueValidator", "asBoolean", "asNumber", "asObject", "asString", "asTime", "validateArray", "validateRecord"}
)

var (
	apidtoTimeType     = reflect.TypeFor[apidto.Time]()
	apidtoDurationType = reflect.TypeFor[apidto.Duration]()
	// apidtoPkgPath is an SDK package of every specification, so the SDKs
	// declare the apidto error format; the time types stop the type walks.
	apidtoPkgPath = apidtoTimeType.PkgPath()
)

// typeName returns the name that the outputs give to the named type t. An
// instantiation of a generic apidto type drops its type arguments, so
// apidto.ErrorResponse[pkg.ErrorCode] is ErrorResponse.
func typeName(t reflect.Type) string {
	if t.PkgPath() != apidtoPkgPath {
		return t.Name()
	}
	name, _, _ := strings.Cut(t.Name(), "[")
	return name
}

// checkMapKey rejects map type t whose key is an apidto time type: no SDK
// converts the seconds of an object member name.
func checkMapKey(t reflect.Type) error {
	if k := t.Key(); k == apidtoTimeType || k == apidtoDurationType {
		return fmt.Errorf("%s: %s is not a map key", t, k)
	}
	return nil
}

// apidtoTimeTypes maps the apidto time types in every SDK and stops the type
// walks of SDKs and storage at them; [docRegistry.schema] describes them.
// TypeScript converts each Time in the validators, Kotlin
// with the serializers of Types.kt, and Swift in the coding methods of each
// struct and in the strategies of the client coders.
//
// Immutable.
var apidtoTimeTypes = []apispec.SpecialType{
	{Type: apidtoTimeType, TSType: "Date", KTType: "Instant", SwiftType: "Date", DocType: "time (seconds)", TSValidate: "asTime(%[1]s, %[2]q)"},
	{Type: apidtoDurationType, TSType: "number /* seconds */", KTType: "Duration", SwiftType: "TimeInterval", DocType: "duration (seconds)", TSValidate: "asNumber(%[1]s, %[2]q)"},
}

// jsonValueTypes maps the Go types that hold any JSON value, null included, in
// every SDK whose SpecialTypes does not map them: any and jsontext.Value,
// which json.RawMessage aliases. A map[string]any is an object of them.
//
// Immutable.
var jsonValueTypes = []apispec.SpecialType{
	{Type: reflect.TypeFor[any](), TSType: "unknown", KTType: "JsonElement", SwiftType: "JSONValue", DocType: "JSONValue", TSValidate: "%[1]s"},
	{Type: reflect.TypeFor[jsontext.Value](), TSType: "unknown", KTType: "JsonElement", SwiftType: "JSONValue", DocType: "JSONValue", TSValidate: "%[1]s"},
}

// withDefaults returns specials followed by each entry of defaults whose type
// specials does not map.
func withDefaults(specials, defaults []apispec.SpecialType) []apispec.SpecialType {
	out := slices.Clone(specials)
	for i := range defaults {
		if !hasSpecial(specials, defaults[i].Type) {
			out = append(out, defaults[i])
		}
	}
	return out
}

func clientMappings[C ~string](c *apispec.Config[C]) []apispec.SpecialType {
	out := slices.Clone(c.SpecialTypes)
	for _, m := range c.StringTypes {
		out = append(out, apispec.SpecialType{Type: m.Type, TSType: "string", KTType: "String", SwiftType: "String", DocType: "string", TSValidate: "asString(%[1]s, %[2]q)", JSONSchema: m.JSONSchema})
	}
	for _, m := range c.JSONValues {
		out = append(out, apispec.SpecialType{Type: m.Type, TSType: "unknown", KTType: "JsonElement", SwiftType: "JSONValue", DocType: cmp.Or(m.DocType, "JSONValue"), TSValidate: "%[1]s", JSONSchema: m.JSONSchema})
	}
	for i := range c.ClientSources {
		m := &c.ClientSources[i]
		name := m.Type.Name()
		out = append(out, apispec.SpecialType{Type: m.Type, TSType: name, KTType: name, SwiftType: name, DocType: name, TSSource: m.TSSource, KotlinSource: m.KotlinSource, SwiftSource: m.SwiftSource, Dependencies: m.Dependencies, TSValidate: m.TSValidate, TSValidator: m.TSValidator, KotlinSymbols: m.KotlinSymbols, SwiftSymbols: m.SwiftSymbols})
	}
	return slices.Concat(withDefaults(out, jsonValueTypes), apidtoTimeTypes)
}

// textScalar identifies candidates for SDK string mapping. sdkStringZero
// checks the decoder and JSON representation during type discovery.
func textScalar(t reflect.Type) bool {
	if t == nil {
		return false
	}
	// An embedding struct can inherit text methods from a field.
	switch t.Kind() {
	case reflect.Bool, reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return t.Implements(reflect.TypeFor[encoding.TextMarshaler]())
	default:
		return false
	}
}

func sdkStringZero(t reflect.Type) (string, error) {
	v := reflect.New(t)
	u, ok := reflect.TypeAssert[encoding.TextUnmarshaler](v)
	if !ok {
		return "", fmt.Errorf("*%s must implement encoding.TextUnmarshaler", t)
	}
	m, _ := reflect.TypeAssert[encoding.TextMarshaler](v.Elem())
	b, err := m.MarshalText()
	if err != nil {
		return "", fmt.Errorf("%s: marshaling zero as text: %w", t, err)
	}
	data, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("%s: marshaling zero as JSON: %w", t, err)
	}
	var s string
	if data[0] != '"' || json.Unmarshal(data, &s) != nil || s != string(b) {
		return "", fmt.Errorf("%s: zero must encode as the same string in JSON and text", t)
	}
	if err := u.UnmarshalText(b); err != nil || !v.Elem().IsZero() {
		return "", fmt.Errorf("%s: zero text must decode to Go zero", t)
	}
	return s, nil
}

// lookupSpecial returns the configured mapping or the scalar's SDK defaults.
func lookupSpecial[C ~string](c *apispec.Config[C], t reflect.Type) *apispec.SpecialType {
	for i := range c.SpecialTypes {
		if c.SpecialTypes[i].Type == t {
			return &c.SpecialTypes[i]
		}
	}
	if textScalar(t) {
		return &apispec.SpecialType{Type: t, TSType: "string", KTType: "String", SwiftType: "String", DocType: "string", TSValidate: "asString(%[1]s, %[2]q)"}
	}
	return nil
}

func isSDKPkg[C ~string](c *apispec.Config[C], pkgPath string) bool {
	return pkgPath == apidtoPkgPath || slices.Contains(c.SDKPackagePaths, pkgPath)
}

// clientErrorModel returns the error model of c with the default of each
// unset field. The default model is apidto.ErrorResponse[C].
func clientErrorModel[C ~string](c *apispec.Config[C]) apispec.ClientErrorModel {
	m := c.ErrorModel
	if m.TypeName == "" {
		m.TypeName = "ErrorResponse"
		m.SwiftDetailsExpr = cmp.Or(m.SwiftDetailsExpr, "errResp.details")
	}
	if m.TSCodeExpr == "" {
		m.TSCodeExpr = "err.error.code"
	}
	if m.TSMessageExpr == "" {
		m.TSMessageExpr = "err.error.message"
	}
	if m.TSDetailsExpr == "" {
		m.TSDetailsExpr = "err.details"
	}
	if m.KTCodeExpr == "" {
		m.KTCodeExpr = "err.error.code"
	}
	if m.KTMessageExpr == "" {
		m.KTMessageExpr = "err.error.message"
	}
	if m.KTDetailsExpr == "" {
		m.KTDetailsExpr = "err.details"
	}
	if m.SwiftCodeExpr == "" {
		m.SwiftCodeExpr = "errResp.error.code"
	}
	if m.SwiftMessageExpr == "" {
		m.SwiftMessageExpr = "errResp.error.message"
	}
	if m.SwiftDetailsExpr == "" {
		m.SwiftDetailsExpr = "nil"
	}
	return m
}

// sdkVisitState distinguishes a cycle edge from a completed, shared dependency.
type sdkVisitState uint8

const (
	sdkVisitActive sdkVisitState = iota + 1
	sdkVisitComplete
)

// walkSDKTypes returns SDK named types once in deterministic dependency order.
// Acyclic dependencies precede their users; cycle edges stop at active nodes.
// JSON-selected fields and configured special types define the emitted graph.
func walkSDKTypes[C ~string](c *apispec.Config[C], seeds []reflect.Type) ([]reflect.Type, error) {
	state := map[reflect.Type]sdkVisitState{}
	var order []reflect.Type
	var walk func(reflect.Type) error
	walk = func(t reflect.Type) error {
		if state[t] == sdkVisitActive {
			// Unnamed containers and pointers close cycles through named DTOs.
			if t.Name() == "" {
				return nil
			}
			if (t.Kind() == reflect.Slice || t.Kind() == reflect.Map) && !isSDKPkg(c, t.PkgPath()) {
				return fmt.Errorf("recursive container %s must belong to an SDK package or have a SpecialType mapping", t)
			}
			if t.Kind() == reflect.Pointer {
				return fmt.Errorf("recursive pointer type %s is unsupported", t)
			}
			return nil
		}
		if state[t] == sdkVisitComplete {
			return nil
		}
		state[t] = sdkVisitActive
		switch t {
		case timeType:
			return errors.New("time.Time has no SDK form; use apidto.Time")
		case durationType:
			return errors.New("time.Duration has no SDK form; use apidto.Duration")
		}
		if textScalar(t) && !hasSpecial(c.SpecialTypes, t) {
			if _, err := sdkStringZero(t); err != nil {
				return fmt.Errorf("%w; configure SpecialTypes for a different SDK mapping", err)
			}
		}
		if t.Kind() != reflect.Pointer && lookupSpecial(c, t) == nil && jsonMarshals(t) {
			return fmt.Errorf("%s has a custom JSON or text marshaler; configure SpecialTypes", t)
		}
		if t.Kind() == reflect.Pointer {
			if err := walk(t.Elem()); err != nil {
				return err
			}
		} else if lookupSpecial(c, t) == nil {
			switch t.Kind() {
			case reflect.Struct:
				if !isSDKPkg(c, t.PkgPath()) {
					state[t] = sdkVisitComplete
					return nil
				}
				fields, err := sdkFields(c, t)
				if err != nil {
					return err
				}
				for i := range fields {
					f := &fields[i]
					if err := walk(f.field.Type); err != nil {
						return err
					}
				}
			case reflect.Slice:
				if err := walk(t.Elem()); err != nil {
					return err
				}
			case reflect.Map:
				if err := checkMapKey(t); err != nil {
					return err
				}
				if err := walk(t.Key()); err != nil {
					return err
				}
				if err := walk(t.Elem()); err != nil {
					return err
				}
			default:
				// Other types have no nested SDK types to discover.
			}
			if t.Name() != "" && isSDKPkg(c, t.PkgPath()) {
				order = append(order, t)
			}
		}
		state[t] = sdkVisitComplete
		return nil
	}
	for _, t := range seeds {
		if err := walk(t); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// collectNamedContainers includes nested and seed aliases, not only direct fields.
func collectNamedContainers[C ~string](c *apispec.Config[C]) ([]reflect.Type, error) {
	types, err := walkSDKTypes(c, sdkSeedTypes(c))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(types, func(t reflect.Type) bool { return t.Kind() != reflect.Slice && t.Kind() != reflect.Map }), nil
}

type customSymbolsTarget struct {
	language string
	enabled  bool
	symbols  []string
	reserved map[string]struct{}
}

// sdkTypeValidator checks the SDK types of one specification against the
// policies of the selected outputs.
type sdkTypeValidator[C ~string] struct {
	d   *docRegistry[C]
	out *outputPaths
	// types holds the reachable SDK types and the special types with custom
	// source.
	types []reflect.Type
}

// newSDKTypeValidator checks the SSE roots, field presence, and custom sources
// of d, then collects the types that names and cycles check.
func newSDKTypeValidator[C ~string](d *docRegistry[C], out *outputPaths) (*sdkTypeValidator[C], error) {
	if out.KotlinDir != "" || out.SwiftDir != "" {
		for i := range d.cfg.Routes {
			r := &d.cfg.Routes[i]
			if !r.IsSSE {
				continue
			}
			roots := []reflect.Type{r.Resp}
			for _, event := range r.SSEEvents {
				if event.Resp != nil {
					roots = append(roots, event.Resp)
				}
			}
			for _, root := range roots {
				if root.Kind() == reflect.Pointer || root.Kind() == reflect.Slice || root.Kind() == reflect.Map {
					return nil, fmt.Errorf("pointer, slice, or map SSE root %s is unsupported in Kotlin and Swift", root)
				}
			}
		}
	}
	types, err := walkSDKTypes(d.cfg, sdkSeedTypes(d.cfg))
	if err != nil {
		return nil, err
	}
	for _, t := range types {
		if t.Kind() == reflect.Struct && lookupSpecial(d.cfg, t) == nil {
			if _, err := d.schemaFields(t); err != nil {
				return nil, err
			}
		}
	}
	for i := range d.cfg.SpecialTypes {
		special := &d.cfg.SpecialTypes[i]
		if special.TSSource == "" && special.KotlinSource == "" && special.SwiftSource == "" {
			continue
		}
		if (out.TypeScriptDir != "" && special.TSSource == "") || (out.KotlinDir != "" && special.KotlinSource == "") || (out.SwiftDir != "" && special.SwiftSource == "") {
			return nil, fmt.Errorf("custom source for %s is missing for a selected target", special.Type)
		}
		types = append(types, special.Type)
	}
	return &sdkTypeValidator[C]{d: d, out: out, types: types}, nil
}

// names checks declaration identity and each selected output namespace.
func (v *sdkTypeValidator[C]) names() error {
	aliasNames := map[string]struct{}{}
	for _, a := range v.d.aliases {
		if !isIdentifier(a.name) {
			return fmt.Errorf("invalid generated alias name %q", a.name)
		}
		aliasNames[a.name] = struct{}{}
	}
	names := map[string]reflect.Type{}
	for _, t := range v.types {
		_, alias := aliasNames[typeName(t)]
		special := lookupSpecial(v.d.cfg, t)
		hasSource := special != nil && (special.TSSource != "" || special.KotlinSource != "" || special.SwiftSource != "")
		if t.Kind() != reflect.Struct && t.Kind() != reflect.Slice && t.Kind() != reflect.Map && !alias && !hasSource {
			continue
		}
		if prior, ok := names[typeName(t)]; ok && prior != t {
			return fmt.Errorf("generated type name %q is shared by %s and %s", typeName(t), prior, t)
		}
		if !isIdentifier(typeName(t)) {
			return fmt.Errorf("invalid generated type name %q for %s", typeName(t), t)
		}
		names[typeName(t)] = t
	}
	for _, a := range v.d.aliases {
		if t, ok := names[a.name]; ok && t.Kind() != reflect.String {
			return fmt.Errorf("generated type name %q is shared by %s and a string alias", a.name, t)
		}
		if _, ok := names[a.name]; !ok {
			names[a.name] = nil
		}
	}
	// Each client decodes an error response as the custom error model type.
	if len(v.d.cfg.Routes) > 0 && !v.d.cfg.DefaultErrorModel() {
		name := v.d.cfg.ErrorModel.TypeName
		if names[name] == nil {
			return fmt.Errorf("error model type %q is not a generated type; seed it with ExtraSeeds or set ErrorModel.TypeName", name)
		}
	}
	queryNames := map[string]reflect.Type{}
	for i := range v.d.cfg.Routes {
		r := &v.d.cfg.Routes[i]
		if r.Query == nil {
			continue
		}
		name := r.Query.Name() + "Query"
		if v.out.KotlinDir == "" && v.out.SwiftDir == "" {
			continue
		}
		if prior, exists := names[name]; exists {
			return fmt.Errorf("generated query type name %q for %s conflicts with %s", name, r.Query, prior)
		}
		if prior, exists := queryNames[name]; exists && prior != r.Query {
			return fmt.Errorf("generated query type name %q is shared by %s and %s", name, prior, r.Query)
		}
		queryNames[name] = r.Query
	}
	tsImports := map[string]struct{}{}
	for i := range v.d.cfg.Routes {
		r := &v.d.cfg.Routes[i]
		tsImports[r.Resp.Name()] = struct{}{}
		if r.Req != nil {
			tsImports[r.Req.Name()] = struct{}{}
		}
		if r.Query != nil {
			tsImports[r.Query.Name()] = struct{}{}
		}
		for _, e := range r.SSEEvents {
			if e.Resp != nil {
				tsImports[e.Resp.Name()] = struct{}{}
			}
		}
	}
	if len(v.d.cfg.Routes) > 0 {
		tsImports[clientErrorModel(v.d.cfg).TypeName] = struct{}{}
	}
	if len(v.d.cfg.ErrorCodes) > 0 {
		tsImports[reflect.TypeFor[C]().Name()] = struct{}{}
	}

	// A DTO named Date would shadow the type of each apidto.Time.
	tsReserved := map[string]struct{}{"Date": {}}
	for _, n := range []string{"APIClient", "APIError", "AbortSignal", "Array", "Error", "EventSource", "FetchFn", "JSON", "Math", "MessageEvent", "Object", "Omit", "Partial", "Pick", "Promise", "Record", "RequestInit", "Response", "String", "URLSearchParams", "encodeTime", "globalThis", "validateArray"} {
		if _, ok := tsImports[n]; ok {
			tsReserved[n] = struct{}{}
		}
	}
	// The client validates each response with validate<Name>.
	for n := range tsImports {
		if suffix, ok := strings.CutPrefix(n, "validate"); ok {
			if _, ok := names[suffix]; ok {
				tsReserved[n] = struct{}{}
			}
		}
	}
	for i := range v.d.cfg.Routes {
		if v.d.cfg.Routes[i].IsSSE {
			n := routeTSSSEHandlersName(&v.d.cfg.Routes[i])
			if _, ok := tsImports[n]; ok {
				tsReserved[n] = struct{}{}
			}
		}
	}
	if v.out.TypeScriptDir != "" {
		needed, err := walkSDKTypes(v.d.cfg, validatedRootTypes(v.d.cfg))
		if err != nil {
			return err
		}
		structs, err := v.d.discoverValidatedStructs()
		if err != nil {
			return err
		}
		for _, s := range structs {
			if !slices.Contains(needed, s.Type) {
				needed = append(needed, s.Type)
			}
		}
		for _, t := range needed {
			special := lookupSpecial(v.d.cfg, t)
			if t.Kind() != reflect.Struct && (special == nil || special.TSSource == "") {
				if _, ok := aliasNames[typeName(t)]; !ok {
					continue
				}
			}
			switch typeName(t) {
			case "Array", "JSON", "Math", "Number", "Object", "ObjectValue", "Record", "TypeError", "ValidatorInput", "ValueValidator":
				tsReserved[typeName(t)] = struct{}{}
			}
		}
	}
	validators := map[string]struct{}{}
	for i := range v.d.cfg.SpecialTypes {
		special := &v.d.cfg.SpecialTypes[i]
		name := special.TSValidator
		if v.out.TypeScriptDir == "" || name == "" {
			continue
		}
		if _, ok := validators[name]; ok {
			return fmt.Errorf("duplicate TypeScript custom validator %q", name)
		}
		if _, ok := names[name]; ok {
			return fmt.Errorf("TypeScript custom validator %q conflicts with a type", name)
		}
		if slices.Contains(typeScriptValidatorReservedNames, name) {
			return fmt.Errorf("TypeScript custom validator %q conflicts with a generated declaration", name)
		}
		if suffix, ok := strings.CutPrefix(name, "validate"); ok {
			if _, ok := names[suffix]; ok {
				return fmt.Errorf("TypeScript custom validator %q conflicts with a generated declaration", name)
			}
		}
		validators[name] = struct{}{}
	}
	// A response of a SpecialTypes entry validates with validate<Name>, which
	// a type of the same name would also declare.
	if v.out.TypeScriptDir != "" {
		roots := map[string]reflect.Type{}
		for _, t := range validatedRootTypes(v.d.cfg) {
			if lookupSpecial(v.d.cfg, t) == nil {
				continue
			}
			name := "validate" + typeName(t)
			prior, ok := roots[name]
			if !ok {
				prior, ok = names[typeName(t)]
			}
			if _, custom := validators[name]; ok && prior != t || custom {
				return fmt.Errorf("TypeScript validator %q of %s conflicts with another declaration", name, t)
			}
			roots[name] = t
		}
	}
	ktReserved := map[string]struct{}{}
	for _, n := range kotlinReservedNames {
		ktReserved[n] = struct{}{}
	}
	swReserved := map[string]struct{}{}
	for i := range v.d.cfg.Routes {
		if !v.d.cfg.Routes[i].ProtobufResponse {
			continue
		}
		ktReserved["ProtobufResponseReader"] = struct{}{}
		swReserved["ProtobufReader"] = struct{}{}
		break
	}
	if hasTypedQueries(v.d.cfg) {
		for _, n := range []string{"CoreFoundation", "Foundation", "Swift"} {
			swReserved[n] = struct{}{}
		}
	}
	for _, n := range swiftReservedNames {
		swReserved[n] = struct{}{}
	}
	// Private transport types only shadow DTOs referenced inside the client.
	for _, n := range []string{"SSEBackoff", "SSEFrame", "SSEFrameParser", "SSETransportFailure"} {
		if _, ok := tsImports[n]; ok {
			ktReserved[n] = struct{}{}
		}
	}
	for _, n := range []string{"SSEBackoff", "SSECursor", "SSEFrame", "SSEFrameParser", "SSEFrameReader", "SSEReconnectReader", "SSETaskOwner", "SSETransportFailure"} {
		if _, ok := tsImports[n]; ok {
			swReserved[n] = struct{}{}
		}
	}
	for _, a := range v.d.aliases {
		ktReserved[a.name+"Serializer"] = struct{}{}
	}
	if len(v.d.cfg.ErrorCodes) == 0 {
		ktReserved["ErrorCodes"] = struct{}{}
		swReserved["ErrorCodes"] = struct{}{}
	}
	for i := range v.d.cfg.SpecialTypes {
		special := &v.d.cfg.SpecialTypes[i]
		for _, target := range []customSymbolsTarget{
			{"Kotlin", v.out.KotlinDir != "", special.KotlinSymbols, ktReserved},
			{"Swift", v.out.SwiftDir != "", special.SwiftSymbols, swReserved},
		} {
			if !target.enabled {
				continue
			}
			for _, symbol := range target.symbols {
				if !isIdentifier(symbol) {
					return fmt.Errorf("invalid %s custom symbol %q", target.language, symbol)
				}
				if _, ok := names[symbol]; ok {
					return fmt.Errorf("%s custom symbol %q conflicts with a type", target.language, symbol)
				}
				if _, ok := queryNames[symbol]; ok {
					return fmt.Errorf("%s custom symbol %q conflicts with a query type", target.language, symbol)
				}
				if _, ok := target.reserved[symbol]; ok {
					return fmt.Errorf("%s custom symbol %q conflicts with a generated declaration", target.language, symbol)
				}
				target.reserved[symbol] = struct{}{}
			}
		}
	}
	tsValues := map[string]struct{}{}
	for _, a := range v.d.aliases {
		members := map[string]struct{}{}
		for _, value := range a.constants {
			if !isIdentifier(value.name) && v.out.TypeScriptDir != "" {
				return fmt.Errorf("invalid TypeScript value name %q", value.name)
			}
			if v.out.TypeScriptDir != "" {
				if _, ok := tsValues[value.name]; ok {
					return fmt.Errorf("TypeScript value name %q is duplicated", value.name)
				}
				tsValues[value.name] = struct{}{}
			}
			member := a.shortName(value)
			if !isIdentifier(member) && (v.out.KotlinDir != "" || v.out.SwiftDir != "") {
				return fmt.Errorf("invalid native enum member %q", a.name+"."+member)
			}
			if v.out.KotlinDir != "" && member == "Other" {
				return fmt.Errorf("generated Kotlin enum member %q conflicts with a generated declaration", a.name+"."+member)
			}
			if _, ok := members[member]; ok && (v.out.KotlinDir != "" || v.out.SwiftDir != "") {
				return fmt.Errorf("native enum member %q is duplicated", a.name+"."+member)
			}
			members[member] = struct{}{}
		}
	}
	for _, n := range slices.Sorted(maps.Keys(names)) {
		if _, ok := tsReserved[n]; ok && v.out.TypeScriptDir != "" {
			return fmt.Errorf("TypeScript type name %q conflicts with a generated declaration", n)
		}
		if _, ok := ktReserved[n]; ok && v.out.KotlinDir != "" {
			return fmt.Errorf("generated Kotlin type name %q conflicts with a generated declaration", n)
		}
		if _, ok := swReserved[n]; ok && v.out.SwiftDir != "" {
			return fmt.Errorf("generated Swift type name %q conflicts with a generated declaration", n)
		}
	}
	return nil
}

// cycles rejects only layouts that the selected native emitters cannot represent.
func (v *sdkTypeValidator[C]) cycles() error {
	for _, target := range []string{"Kotlin", "Swift"} {
		if target == "Kotlin" && v.out.KotlinDir == "" || target == "Swift" && v.out.SwiftDir == "" {
			continue
		}
		state := map[reflect.Type]sdkVisitState{}
		var aliasesWalk func(reflect.Type) error
		aliasesWalk = func(t reflect.Type) error {
			if lookupSpecial(v.d.cfg, t) != nil || t.Kind() == reflect.Struct {
				return nil
			}
			if state[t] == sdkVisitActive {
				return fmt.Errorf("%s does not support recursive container alias %s", target, t)
			}
			if state[t] == sdkVisitComplete {
				return nil
			}
			state[t] = sdkVisitActive
			switch t.Kind() {
			case reflect.Pointer, reflect.Slice:
				if err := aliasesWalk(t.Elem()); err != nil {
					return err
				}
			case reflect.Map:
				if err := aliasesWalk(t.Key()); err != nil {
					return err
				}
				if err := aliasesWalk(t.Elem()); err != nil {
					return err
				}
			default:
				// Other types cannot contain a recursive container alias.
			}
			state[t] = sdkVisitComplete
			return nil
		}
		for _, t := range v.types {
			if err := aliasesWalk(t); err != nil {
				return err
			}
		}
	}
	if v.out.SwiftDir != "" {
		state := map[reflect.Type]sdkVisitState{}
		var inline func(reflect.Type) error
		inline = func(t reflect.Type) error {
			if t.Kind() == reflect.Pointer {
				return inline(t.Elem())
			}
			if t.Kind() != reflect.Struct || !isSDKPkg(v.d.cfg, t.PkgPath()) || lookupSpecial(v.d.cfg, t) != nil {
				return nil
			}
			if state[t] == sdkVisitActive {
				return fmt.Errorf("unsupported Swift inline recursive struct %s", t)
			}
			if state[t] == sdkVisitComplete {
				return nil
			}
			state[t] = sdkVisitActive
			fields, err := sdkFields(v.d.cfg, t)
			if err != nil {
				return err
			}
			for i := range fields {
				f := &fields[i]
				if err := inline(f.field.Type); err != nil {
					return err
				}
			}
			state[t] = sdkVisitComplete
			return nil
		}
		for _, t := range v.types {
			if err := inline(t); err != nil {
				return err
			}
		}
	}
	return nil
}

// routeSeedTypes returns the request, response, and SSE event types of the
// routes, and their query DTOs when query is set.
func routeSeedTypes[C ~string](c *apispec.Config[C], query bool) []reflect.Type {
	var seeds []reflect.Type
	for i := range c.Routes {
		r := &c.Routes[i]
		if r.Req != nil {
			seeds = append(seeds, r.Req)
		}
		if query && r.Query != nil {
			seeds = append(seeds, r.Query)
		}
		seeds = append(seeds, r.Resp)
		for j := range r.SSEEvents {
			if r.SSEEvents[j].Resp != nil {
				seeds = append(seeds, r.SSEEvents[j].Resp)
			}
		}
	}
	return seeds
}

// validatedRootTypes returns the type of each response and SSE payload of the
// routes of c, which the TypeScript client validates.
func validatedRootTypes[C ~string](c *apispec.Config[C]) []reflect.Type {
	var roots []reflect.Type
	for i := range c.Routes {
		r := &c.Routes[i]
		roots = append(roots, r.Resp)
		for _, e := range r.SSEEvents {
			if e.Resp != nil {
				roots = append(roots, e.Resp)
			}
		}
	}
	return roots
}

func sdkSeedTypes[C ~string](c *apispec.Config[C]) []reflect.Type {
	return appendConfigSeeds(c, routeSeedTypes(c, true))
}

// queryOnlyTypes returns the types of all that only query DTOs reach.
func queryOnlyTypes[C ~string](c *apispec.Config[C], all []reflect.Type) (map[reflect.Type]struct{}, error) {
	encoded, err := walkSDKTypes(c, appendConfigSeeds(c, routeSeedTypes(c, false)))
	if err != nil {
		return nil, err
	}
	out := map[reflect.Type]struct{}{}
	for _, t := range all {
		if !slices.Contains(encoded, t) {
			out[t] = struct{}{}
		}
	}
	return out, nil
}

// appendConfigSeeds appends the ExtraSeeds, the default error model, and the
// SpecialTypes dependencies of c to seeds.
func appendConfigSeeds[C ~string](c *apispec.Config[C], seeds []reflect.Type) []reflect.Type {
	seeds = append(seeds, c.ExtraSeeds...)
	if c.DefaultErrorModel() {
		seeds = append(seeds, reflect.TypeFor[apidto.ErrorResponse[C]]())
	}
	for i := range c.SpecialTypes {
		special := &c.SpecialTypes[i]
		seeds = append(seeds, special.Dependencies...)
	}
	return seeds
}

// tsPrimitiveValidator returns the validator expression for a primitive/special type.
// For special types with a tsValidate template, it formats the expression using
// pathExpr and pathLit. Otherwise it falls back to kind-based validation.
func tsPrimitiveValidator[C ~string](c *apispec.Config[C], t reflect.Type, pathExpr, pathLit string) (string, error) {
	if m := lookupSpecial(c, t); m != nil && m.TSValidate != "" {
		return fmt.Sprintf(m.TSValidate, pathExpr, pathLit), nil
	}
	switch t.Kind() {
	case reflect.String:
		return fmt.Sprintf("asString(%s, %q)", pathExpr, pathLit), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return fmt.Sprintf("asNumber(%s, %q)", pathExpr, pathLit), nil
	case reflect.Bool:
		return fmt.Sprintf("asBoolean(%s, %q)", pathExpr, pathLit), nil
	default:
		return "", fmt.Errorf("tsPrimitiveValidator: unhandled kind %s for %s", t.Kind(), t)
	}
}

// goTypeToDoc maps a Go reflect.Type to a TypeScript-style string for docs.
func goTypeToDoc[C ~string](c *apispec.Config[C], t reflect.Type) (string, error) {
	return goTypeToDocValue(c, t, true)
}

func goTypeToDocValue[C ~string](c *apispec.Config[C], t reflect.Type, nullable bool) (string, error) {
	if t.Kind() == reflect.Pointer {
		inner, err := goTypeToDocValue(c, t.Elem(), true)
		if err != nil {
			return "", err
		}
		if nullable && !strings.HasSuffix(inner, " | null") {
			inner += " | null"
		}
		return inner, nil
	}
	if m := lookupSpecial(c, t); m != nil {
		if nullable && admitsNull(m) {
			return m.DocType + " | null", nil
		}
		return m.DocType, nil
	}
	if base64Bytes(t) {
		return "base64 string", nil
	}
	if (t.Kind() == reflect.Slice || t.Kind() == reflect.Map) && t.Name() != "" && isSDKPkg(c, t.PkgPath()) {
		return typeName(t), nil
	}
	if t.Kind() == reflect.String && t.Name() != "" && isSDKPkg(c, t.PkgPath()) {
		return typeName(t), nil
	}
	switch t.Kind() {
	case reflect.String:
		return "string", nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return t.Kind().String(), nil
	case reflect.Bool:
		return "boolean", nil
	case reflect.Slice:
		if isSDKPkg(c, t.PkgPath()) {
			return typeName(t), nil // Named slice.
		}
		e, err := goTypeToDoc(c, t.Elem())
		if err != nil {
			return "", err
		}
		if strings.Contains(e, " | ") {
			e = "(" + e + ")"
		}
		return e + "[]", nil
	case reflect.Struct:
		return typeName(t), nil
	case reflect.Map:
		k, err := goTypeToDoc(c, t.Key())
		if err != nil {
			return "", err
		}
		v, err := goTypeToDoc(c, t.Elem())
		if err != nil {
			return "", err
		}
		return "Record<" + k + ", " + v + ">", nil
	default:
		return "", fmt.Errorf("goTypeToDoc: unhandled kind %s for %s", t.Kind(), t)
	}
}

func hasTypedQueries[C ~string](c *apispec.Config[C]) bool {
	for i := range c.Routes {
		if c.Routes[i].Query != nil {
			return true
		}
	}
	return false
}
