// OpenAPI 3.2 document generation for each API version.

package apisdkgen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/maruel/apisdkgen/apispec"
)

// openAPIVersion is the OpenAPI Specification version of generated documents.
const openAPIVersion = "3.2.0"

// openAPIDocument is the root of an OpenAPI 3.2 description.
type openAPIDocument struct {
	OpenAPI    string                      `json:"openapi"`
	Info       openAPIInfo                 `json:"info"`
	Paths      map[string]*openAPIPathItem `json:"paths"`
	Components openAPIComponents           `json:"components"`
}

type openAPIInfo struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
}

// openAPIPathItem holds one operation per HTTP method. CONNECT has no fixed
// field and uses additionalOperations.
type openAPIPathItem struct {
	Get                  *openAPIOperation            `json:"get,omitempty"`
	Put                  *openAPIOperation            `json:"put,omitempty"`
	Post                 *openAPIOperation            `json:"post,omitempty"`
	Delete               *openAPIOperation            `json:"delete,omitempty"`
	Options              *openAPIOperation            `json:"options,omitempty"`
	Head                 *openAPIOperation            `json:"head,omitempty"`
	Patch                *openAPIOperation            `json:"patch,omitempty"`
	Trace                *openAPIOperation            `json:"trace,omitempty"`
	AdditionalOperations map[string]*openAPIOperation `json:"additionalOperations,omitempty"`
}

// set stores op under method; generateOpenAPI rejects a second operation for
// the same method and path.
func (p *openAPIPathItem) set(method string, op *openAPIOperation) {
	switch method {
	case http.MethodGet:
		p.Get = op
	case http.MethodPut:
		p.Put = op
	case http.MethodPost:
		p.Post = op
	case http.MethodDelete:
		p.Delete = op
	case http.MethodOptions:
		p.Options = op
	case http.MethodHead:
		p.Head = op
	case http.MethodPatch:
		p.Patch = op
	case http.MethodTrace:
		p.Trace = op
	default:
		if p.AdditionalOperations == nil {
			p.AdditionalOperations = map[string]*openAPIOperation{}
		}
		p.AdditionalOperations[method] = op
	}
}

type openAPIOperation struct {
	OperationID string                      `json:"operationId"`
	Tags        []string                    `json:"tags,omitempty"`
	Description string                      `json:"description,omitempty"`
	Parameters  []openAPIParameter          `json:"parameters,omitempty"`
	RequestBody *openAPIRequestBody         `json:"requestBody,omitempty"`
	Responses   map[string]*openAPIResponse `json:"responses"`
}

type openAPIParameter struct {
	Name        string      `json:"name"`
	In          string      `json:"in"`
	Description string      `json:"description,omitempty"`
	Required    bool        `json:"required,omitempty"`
	Schema      *jsonSchema `json:"schema"`
}

type openAPIRequestBody struct {
	Required bool                         `json:"required"`
	Content  map[string]*openAPIMediaType `json:"content"`
}

// openAPIResponse is either a reference to a component response or a response.
type openAPIResponse struct {
	Ref         string                       `json:"$ref,omitempty"`
	Description string                       `json:"description,omitempty"`
	Content     map[string]*openAPIMediaType `json:"content,omitempty"`
}

// openAPIMediaType describes a complete JSON value with Schema or each item of
// a sequential media type, such as text/event-stream, with ItemSchema.
type openAPIMediaType struct {
	Schema     *jsonSchema `json:"schema,omitempty"`
	ItemSchema *jsonSchema `json:"itemSchema,omitempty"`
}

type openAPIComponents struct {
	Schemas   map[string]*jsonSchema      `json:"schemas,omitempty"`
	Responses map[string]*openAPIResponse `json:"responses,omitempty"`
}

// generateOpenAPI writes the OpenAPI 3.2 description of one API version. It
// shares the JSON presence, nullability, query, and type discovery rules of the
// Markdown reference.
func generateOpenAPI[C ~string](d *docRegistry[C], path, version string, out *preparedOutput) error {
	title := d.cfg.APIDocTitle
	if title == "" {
		title = "API"
	}
	doc := &openAPIDocument{
		OpenAPI: openAPIVersion,
		Info:    openAPIInfo{Title: title, Version: version, Description: d.cfg.APIDocIntro},
		Paths:   map[string]*openAPIPathItem{},
	}
	types, err := walkSDKTypes(d.cfg, sdkSeedTypes(d.cfg))
	if err != nil {
		return err
	}
	schemas, err := schemaDefinitions(d, types)
	if err != nil {
		return err
	}
	doc.Components.Schemas = schemas
	var errorResponses map[string]*openAPIResponse
	if len(d.cfg.Routes) != 0 {
		doc.Components.Responses, errorResponses = openAPIErrorResponses(d, schemas)
	}
	names := map[string]int{}
	for i := range d.cfg.Routes {
		names[d.cfg.Routes[i].Name]++
	}
	operationIDs := map[string]struct{}{}
	operations := map[string]int{}
	spellings := map[string]int{}
	for i := range d.cfg.Routes {
		r := &d.cfg.Routes[i]
		method := r.Method
		if method == "" {
			// SSE clients use EventSource or their stream helper's GET default.
			method = http.MethodGet
		}
		path := openAPIPath(r.Path)
		// Paths that differ only in parameter names match the same requests,
		// and OpenAPI forbids spelling one path with different names.
		template := pathParamRe.ReplaceAllString(path, "{}")
		if j, ok := spellings[template]; ok && openAPIPath(d.cfg.Routes[j].Path) != path {
			return fmt.Errorf("routes[%d] (%q): path %s renames the parameters of %s in routes[%d] (%q); OpenAPI requires one spelling per path", i, r.Name, path, openAPIPath(d.cfg.Routes[j].Path), j, d.cfg.Routes[j].Name)
		} else if !ok {
			spellings[template] = i
		}
		key := method + " " + template
		if j, ok := operations[key]; ok {
			return fmt.Errorf("routes[%d] (%q): %s %s duplicates routes[%d] (%q); OpenAPI holds one operation per method and path", i, r.Name, method, path, j, d.cfg.Routes[j].Name)
		}
		operations[key] = i
		op, err := openAPIRouteOperation(d, r, errorResponses)
		if err != nil {
			return fmt.Errorf("route %q: %w", r.Name, err)
		}
		// Native clients need unique names; TypeScript-only APIs may reuse a
		// name in different client scopes, whose accessor qualifies it.
		if scope := routeClientScope(d.cfg.ClientScopes, r.Path); scope != nil && names[r.Name] > 1 {
			op.OperationID = scope.Name + "." + r.Name
		}
		if _, ok := operationIDs[op.OperationID]; ok {
			return fmt.Errorf("route %q: duplicate operationId %q", r.Name, op.OperationID)
		}
		operationIDs[op.OperationID] = struct{}{}
		item := doc.Paths[path]
		if item == nil {
			item = &openAPIPathItem{}
			doc.Paths[path] = item
		}
		item.set(method, op)
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(doc); err != nil {
		return err
	}
	return out.write(path, b.String())
}

// openAPIPath returns the Paths Object key of a route path. OpenAPI paths start
// with a slash; an empty route path targets the client's base URL, and "/" is
// the closest equivalent.
func openAPIPath(path string) string {
	if path == "" {
		return "/"
	}
	return path
}

// schemaDefinitions returns a schema for each named type in types and each
// string enum, keyed by type name.
func schemaDefinitions[C ~string](d *docRegistry[C], types []reflect.Type) (map[string]*jsonSchema, error) {
	schemas := map[string]*jsonSchema{}
	// The configured error-code enum may be declared outside the DTO graph.
	for i := range d.aliases {
		a := &d.aliases[i]
		s := &jsonSchema{Type: "string", Description: d.typeDoc[a.name]}
		var values []string
		for _, c := range a.constants {
			s.Enum = append(s.Enum, c.value)
			if c.doc != "" {
				values = append(values, "- `"+c.value+"`: "+strings.Join(strings.Fields(c.doc), " "))
			}
		}
		if len(values) != 0 {
			s.Description = strings.TrimLeft(s.Description+"\n\n"+strings.Join(values, "\n"), "\n")
		}
		schemas[a.name] = s
	}
	for _, t := range types {
		var s *jsonSchema
		switch {
		case jsonByteSlice(t):
			s = &jsonSchema{Type: "string", ContentEncoding: "base64"}
		case t.Kind() == reflect.Slice:
			items, err := openAPISchema(d, t.Elem(), true)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", t.Name(), err)
			}
			s = &jsonSchema{Type: "array", Items: items}
		case t.Kind() == reflect.Map:
			var err error
			if s, err = openAPIMapSchema(d, t); err != nil {
				return nil, fmt.Errorf("%s: %w", t.Name(), err)
			}
		case t.Kind() == reflect.Struct:
			var err error
			if s, err = openAPIStructSchema(d, t); err != nil {
				return nil, err
			}
		case t.Kind() == reflect.String:
			if _, ok := schemas[t.Name()]; ok {
				continue
			}
			s = &jsonSchema{Type: "string"}
		default:
			// Other named scalars are described inline by their kind.
			continue
		}
		if s.Description == "" {
			s.Description = d.typeDoc[t.Name()]
		}
		schemas[t.Name()] = s
	}
	return schemas, nil
}

// openAPIErrorResponses returns a component response per configured error
// status, or a default response when no error codes are configured, and the
// operation responses that reference them by status.
func openAPIErrorResponses[C ~string](d *docRegistry[C], schemas map[string]*jsonSchema) (components, refs map[string]*openAPIResponse) {
	var content map[string]*openAPIMediaType
	if name := clientErrorModel(d.cfg).TypeName; schemas[name] != nil {
		content = map[string]*openAPIMediaType{"application/json": {Schema: &jsonSchema{Ref: "#/components/schemas/" + name}}}
	}
	if len(d.cfg.ErrorCodes) == 0 {
		desc := d.cfg.ErrorDoc
		if desc == "" {
			desc = "API error."
		}
		return map[string]*openAPIResponse{"error": {Description: desc, Content: content}},
			map[string]*openAPIResponse{"default": {Ref: "#/components/responses/error"}}
	}
	var statuses []int
	codes := map[int][]string{}
	for _, e := range d.cfg.ErrorCodes {
		if _, ok := codes[e.Status]; !ok {
			statuses = append(statuses, e.Status)
		}
		codes[e.Status] = append(codes[e.Status], "`"+string(e.Code)+"`")
	}
	slices.Sort(statuses)
	components = make(map[string]*openAPIResponse, len(statuses))
	refs = make(map[string]*openAPIResponse, len(statuses))
	for _, status := range statuses {
		desc := "Error codes: " + strings.Join(codes[status], ", ") + "."
		if d.cfg.ErrorDoc != "" {
			desc += "\n\n" + d.cfg.ErrorDoc
		}
		name := "error" + strconv.Itoa(status)
		components[name] = &openAPIResponse{Description: desc, Content: content}
		refs[strconv.Itoa(status)] = &openAPIResponse{Ref: "#/components/responses/" + name}
	}
	return components, refs
}

func openAPIRouteOperation[C ~string](d *docRegistry[C], r *apispec.Route, errorResponses map[string]*openAPIResponse) (*openAPIOperation, error) {
	op := &openAPIOperation{OperationID: r.Name, Description: r.Doc, Responses: map[string]*openAPIResponse{}}
	if r.Category != "" {
		op.Tags = []string{r.Category}
	}
	for _, name := range extractPathParams(r.Path) {
		op.Parameters = append(op.Parameters, openAPIParameter{Name: name, In: "path", Required: true, Schema: &jsonSchema{Type: "string"}})
	}
	for _, name := range r.QueryParams {
		op.Parameters = append(op.Parameters, openAPIParameter{Name: name, In: "query", Required: true, Schema: &jsonSchema{Type: "string"}})
	}
	fields, err := routeQueryFields(d, r)
	if err != nil {
		return nil, err
	}
	for _, f := range fields {
		t := f.field.Type
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		s, err := openAPISchema(d, t, false)
		if err != nil {
			return nil, fmt.Errorf("query %q: %w", f.name, err)
		}
		op.Parameters = append(op.Parameters, openAPIParameter{Name: f.name, In: "query", Description: d.fieldDoc[f.owner.Name()][f.field.Name], Required: f.required(), Schema: s})
	}
	if r.Req != nil {
		s, err := openAPIRootSchema(d, r.Req, false)
		if err != nil {
			return nil, err
		}
		op.RequestBody = &openAPIRequestBody{Required: true, Content: map[string]*openAPIMediaType{"application/json": {Schema: s}}}
	}
	resp, err := openAPIRootSchema(d, r.Resp, r.IsArray)
	if err != nil {
		return nil, err
	}
	if r.IsSSE {
		items, err := openAPIEventSchema(d, r, resp)
		if err != nil {
			return nil, err
		}
		op.Responses["200"] = &openAPIResponse{Description: "Server-sent event stream.", Content: map[string]*openAPIMediaType{"text/event-stream": {ItemSchema: items}}}
	} else {
		op.Responses["200"] = &openAPIResponse{Description: "Success.", Content: map[string]*openAPIMediaType{"application/json": {Schema: resp}}}
	}
	maps.Copy(op.Responses, errorResponses)
	return op, nil
}

// jsonSchema is a JSON Schema 2020-12 object as embedded in OpenAPI 3.2.
type jsonSchema struct {
	Ref string `json:"$ref,omitempty"`
	// Type is a JSON type name, or a list of names when the value admits null.
	Type                 any                    `json:"type,omitempty"`
	Format               string                 `json:"format,omitempty"`
	Minimum              *int                   `json:"minimum,omitempty"`
	Maximum              *int                   `json:"maximum,omitempty"`
	Pattern              string                 `json:"pattern,omitempty"`
	ContentEncoding      string                 `json:"contentEncoding,omitempty"`
	ContentMediaType     string                 `json:"contentMediaType,omitempty"`
	ContentSchema        *jsonSchema            `json:"contentSchema,omitempty"`
	Const                string                 `json:"const,omitempty"`
	Enum                 []string               `json:"enum,omitempty"`
	Description          string                 `json:"description,omitempty"`
	Items                *jsonSchema            `json:"items,omitempty"`
	MinItems             *int                   `json:"minItems,omitempty"`
	MaxItems             *int                   `json:"maxItems,omitempty"`
	Properties           map[string]*jsonSchema `json:"properties,omitempty"`
	Required             []string               `json:"required,omitempty"`
	AdditionalProperties *jsonSchema            `json:"additionalProperties,omitempty"`
	PropertyNames        *jsonSchema            `json:"propertyNames,omitempty"`
	AllOf                []*jsonSchema          `json:"allOf,omitempty"`
	AnyOf                []*jsonSchema          `json:"anyOf,omitempty"`
	OneOf                []*jsonSchema          `json:"oneOf,omitempty"`

	// raw is a configured SpecialType.JSONSchema, emitted verbatim.
	raw json.RawMessage
}

// openAPISchema maps a Go type to a fresh schema following goTypeToDocValue:
// nullable admits null for pointers, slices, and maps. In a JSON storage
// schema, nullable marks a position that encoding/json reads null into: it
// admits null unless a value has a SpecialTypes entry, whose UnmarshalJSON
// receives the null; a pointer or an interface is set to nil without that
// call. TOML has no null.
func openAPISchema[C ~string](d *docRegistry[C], t reflect.Type, nullable bool) (*jsonSchema, error) {
	if nullable && d.storage == apispec.JSON {
		if t.Kind() == reflect.Pointer {
			inner, err := openAPISchema(d, t.Elem(), false)
			if err != nil {
				return nil, err
			}
			return inner.orNull(), nil
		}
		s, err := openAPISchema(d, t, false)
		if err != nil {
			return nil, err
		}
		// An empty schema already admits null.
		if m := lookupSpecial(d.cfg, t); m != nil && (t.Kind() != reflect.Interface || isEmptyJSONObject(m.JSONSchema)) {
			return s, nil
		}
		return s.orNull(), nil
	}
	nullable = nullable && d.storage == ""
	if t.Kind() == reflect.Pointer {
		inner, err := openAPISchema(d, t.Elem(), true)
		if err != nil {
			return nil, err
		}
		if nullable {
			inner = inner.orNull()
		}
		return inner, nil
	}
	if nullable && (t.Kind() == reflect.Slice || t.Kind() == reflect.Map) {
		inner, err := openAPISchema(d, t, false)
		if err != nil {
			return nil, err
		}
		return inner.orNull(), nil
	}
	if m := lookupSpecial(d.cfg, t); m != nil {
		if m.JSONSchema == "" {
			return &jsonSchema{Description: m.DocType}, nil
		}
		return &jsonSchema{raw: json.RawMessage(m.JSONSchema)}, nil
	}
	if t.Name() != "" && isSDKPkg(d.cfg, t.PkgPath()) {
		switch t.Kind() {
		case reflect.Slice, reflect.Map, reflect.String, reflect.Struct:
			return &jsonSchema{Ref: d.schemaRef(t.Name())}, nil
		default:
			// Named scalars are described inline by their kind.
		}
	}
	if jsonByteSlice(t) {
		return &jsonSchema{Type: "string", ContentEncoding: "base64"}, nil
	}
	switch t.Kind() {
	case reflect.String:
		return &jsonSchema{Type: "string"}, nil
	case reflect.Int, reflect.Int64:
		return &jsonSchema{Type: "integer", Format: "int64"}, nil
	case reflect.Int32:
		return &jsonSchema{Type: "integer", Format: "int32"}, nil
	case reflect.Int8:
		return &jsonSchema{Type: "integer", Minimum: new(math.MinInt8), Maximum: new(math.MaxInt8)}, nil
	case reflect.Int16:
		return &jsonSchema{Type: "integer", Minimum: new(math.MinInt16), Maximum: new(math.MaxInt16)}, nil
	case reflect.Uint8:
		return &jsonSchema{Type: "integer", Minimum: new(0), Maximum: new(math.MaxUint8)}, nil
	case reflect.Uint16:
		return &jsonSchema{Type: "integer", Minimum: new(0), Maximum: new(math.MaxUint16)}, nil
	case reflect.Uint32:
		return &jsonSchema{Type: "integer", Minimum: new(0), Maximum: new(math.MaxUint32)}, nil
	case reflect.Uint, reflect.Uint64:
		return &jsonSchema{Type: "integer", Minimum: new(0)}, nil
	case reflect.Float32:
		return &jsonSchema{Type: "number", Format: "float"}, nil
	case reflect.Float64:
		return &jsonSchema{Type: "number", Format: "double"}, nil
	case reflect.Bool:
		return &jsonSchema{Type: "boolean"}, nil
	case reflect.Slice:
		items, err := openAPISchema(d, t.Elem(), true)
		if err != nil {
			return nil, err
		}
		return &jsonSchema{Type: "array", Items: items}, nil
	case reflect.Array:
		items, err := openAPISchema(d, t.Elem(), true)
		if err != nil {
			return nil, err
		}
		return &jsonSchema{Type: "array", Items: items, MinItems: new(t.Len()), MaxItems: new(t.Len())}, nil
	case reflect.Map:
		return openAPIMapSchema(d, t)
	case reflect.Struct:
		// Clients name a struct outside SDKPackagePaths without declaring it.
		return &jsonSchema{Description: "Undeclared Go type " + t.String() + "."}, nil
	default:
		return nil, fmt.Errorf("unhandled kind %s for %s", t.Kind(), t)
	}
}

// openAPIMapSchema describes a map's values and, in a storage schema, its keys
// unless they are plain strings: integers by their decimal form and size as
// format, and a named string type or a SpecialTypes entry by its schema.
func openAPIMapSchema[C ~string](d *docRegistry[C], t reflect.Type) (*jsonSchema, error) {
	values, err := openAPISchema(d, t.Elem(), true)
	if err != nil {
		return nil, err
	}
	s := &jsonSchema{Type: "object", AdditionalProperties: values}
	if d.storage == "" {
		return s, nil
	}
	k := t.Key()
	if lookupSpecial(d.cfg, k) != nil || k.Kind() == reflect.String && k.PkgPath() != "" {
		s.PropertyNames, err = openAPISchema(d, k, false)
		return s, err
	}
	switch k.Kind() {
	case reflect.Int, reflect.Int64:
		s.PropertyNames = &jsonSchema{Type: "string", Format: "int64", Pattern: "^-?[0-9]+$"}
	case reflect.Int8, reflect.Int16, reflect.Int32:
		s.PropertyNames = &jsonSchema{Type: "string", Format: k.Kind().String(), Pattern: "^-?[0-9]+$"}
	case reflect.Uint, reflect.Uint64:
		s.PropertyNames = &jsonSchema{Type: "string", Format: "uint64", Pattern: "^[0-9]+$"}
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		s.PropertyNames = &jsonSchema{Type: "string", Format: k.Kind().String(), Pattern: "^[0-9]+$"}
	case reflect.String:
		// Any string is a valid key.
	default:
		return nil, fmt.Errorf("unsupported map key type %s", k)
	}
	return s, nil
}

func openAPIStructSchema[C ~string](d *docRegistry[C], t reflect.Type) (*jsonSchema, error) {
	fields, err := schemaFields(d.cfg, d.storage, t)
	if err != nil {
		return nil, err
	}
	s := &jsonSchema{Type: "object", Description: d.typeDoc[t.Name()]}
	for _, f := range fields {
		prop, err := openAPISchema(d, f.field.Type, f.nullable)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", t.Name(), f.name, err)
		}
		if s.Properties == nil {
			s.Properties = map[string]*jsonSchema{}
		}
		s.Properties[f.name] = prop.withDescription(d.fieldDoc[f.owner.Name()][f.field.Name])
		if !f.optional {
			s.Required = append(s.Required, f.name)
		}
	}
	return s, nil
}

// openAPIRootSchema describes a JSON document root like routeJSONType: a root
// that encodes as null admits null, and an array root is itself nullable.
func openAPIRootSchema[C ~string](d *docRegistry[C], t reflect.Type, array bool) (*jsonSchema, error) {
	s, err := openAPISchema(d, t, false)
	if err != nil {
		return nil, err
	}
	if jsonNilable(t) {
		s = s.orNull()
	}
	if array {
		s = &jsonSchema{Type: []string{"array", "null"}, Items: s}
	}
	return s, nil
}

// openAPIEventSchema describes each parsed server-sent event. The primary
// payload uses the default message event, whose event field is absent or
// "message"; each named event requires its event field.
func openAPIEventSchema[C ~string](d *docRegistry[C], r *apispec.Route, primary *jsonSchema) (*jsonSchema, error) {
	s := &jsonSchema{
		Type: "object",
		Properties: map[string]*jsonSchema{
			"data":  {Type: "string"},
			"event": {Type: "string"},
			"id":    {Type: "string"},
			"retry": {Type: "integer", Minimum: new(0)},
		},
		Required: []string{"data"},
		OneOf: []*jsonSchema{{Properties: map[string]*jsonSchema{
			"event": {Const: "message"},
			"data":  {ContentMediaType: "application/json", ContentSchema: primary},
		}}},
	}
	for _, e := range r.SSEEvents {
		alt := &jsonSchema{Properties: map[string]*jsonSchema{"event": {Const: e.Name}}, Required: []string{"event"}}
		if e.Resp != nil {
			payload, err := openAPIRootSchema(d, e.Resp, false)
			if err != nil {
				return nil, fmt.Errorf("event %q: %w", e.Name, err)
			}
			alt.Properties["data"] = &jsonSchema{ContentMediaType: "application/json", ContentSchema: payload}
		}
		s.OneOf = append(s.OneOf, alt)
	}
	return s, nil
}

// MarshalJSON emits a configured raw schema verbatim and otherwise the fields,
// without HTML escaping so descriptions stay readable.
func (s *jsonSchema) MarshalJSON() ([]byte, error) {
	if s.raw != nil {
		return s.raw, nil
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode((*jsonSchemaFields)(s)); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// orNull extends s to admit null: a type list for an inline typed schema,
// otherwise anyOf with null. An unconstrained schema already admits null.
func (s *jsonSchema) orNull() *jsonSchema {
	if _, ok := s.Type.([]string); ok || reflect.DeepEqual(*s, jsonSchema{Description: s.Description}) {
		return s
	}
	if n := len(s.AnyOf); n != 0 && s.AnyOf[n-1].Type == "null" {
		return s
	}
	if typ, ok := s.Type.(string); ok && s.Ref == "" && s.raw == nil && s.Const == "" && len(s.Enum) == 0 && len(s.AllOf)+len(s.AnyOf)+len(s.OneOf) == 0 {
		s.Type = []string{typ, "null"}
		return s
	}
	return &jsonSchema{AnyOf: []*jsonSchema{s, {Type: "null"}}}
}

// withDescription documents s, wrapping a schema that already carries its own
// description or is emitted verbatim.
func (s *jsonSchema) withDescription(doc string) *jsonSchema {
	if doc == "" {
		return s
	}
	if s.raw == nil && s.Description == "" {
		s.Description = doc
		return s
	}
	return &jsonSchema{AllOf: []*jsonSchema{s}, Description: doc}
}

// jsonSchemaFields marshals a jsonSchema's fields without its MarshalJSON method.
type jsonSchemaFields jsonSchema

func isEmptyJSONObject(s string) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal([]byte(s), &m) == nil && m != nil && len(m) == 0
}
