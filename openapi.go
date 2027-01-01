// OpenAPI 3.2 documents and integration with the proto3 schema generator.

package apisdkgen

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/maruel/apisdkgen/apidto"
	"github.com/maruel/apisdkgen/apispec"
	"github.com/maruel/protobuf"
)

// openAPIVersion is the OpenAPI Specification version of generated documents.
const openAPIVersion = "3.2.0"

// openAPIObject is the root of an OpenAPI 3.2 description.
type openAPIObject struct {
	ProtobufPackage string                      `json:"x-protobuf-package,omitempty"`
	OpenAPI         string                      `json:"openapi"`
	Info            openAPIInfo                 `json:"info"`
	Paths           map[string]*openAPIPathItem `json:"paths"`
	Components      openAPIComponents           `json:"components"`
}

type openAPIInfo struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
}

// openAPIPathItem holds one operation per HTTP method. CONNECT has no fixed
// field and uses additionalOperations.
type openAPIPathItem struct {
	Get                  *openAPIOperation            `json:"get,omitzero"`
	Put                  *openAPIOperation            `json:"put,omitzero"`
	Post                 *openAPIOperation            `json:"post,omitzero"`
	Delete               *openAPIOperation            `json:"delete,omitzero"`
	Options              *openAPIOperation            `json:"options,omitzero"`
	Head                 *openAPIOperation            `json:"head,omitzero"`
	Patch                *openAPIOperation            `json:"patch,omitzero"`
	Trace                *openAPIOperation            `json:"trace,omitzero"`
	AdditionalOperations map[string]*openAPIOperation `json:"additionalOperations,omitempty"`
}

// set stores op under method; openAPIDocument.write rejects a second operation
// for the same method and path.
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
	RequestBody *openAPIRequestBody         `json:"requestBody,omitzero"`
	Responses   map[string]*openAPIResponse `json:"responses"`
}

type openAPIParameter struct {
	Name        string      `json:"name"`
	In          string      `json:"in"`
	Description string      `json:"description,omitempty"`
	Required    bool        `json:"required,omitzero"`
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
	ProtobufMessage string      `json:"x-protobuf-message,omitempty"`
	Schema          *jsonSchema `json:"schema,omitzero"`
	ItemSchema      *jsonSchema `json:"itemSchema,omitzero"`
}

type openAPIComponents struct {
	Schemas   map[string]*jsonSchema      `json:"schemas,omitempty"`
	Responses map[string]*openAPIResponse `json:"responses,omitempty"`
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

// openAPIDocument holds the components of the OpenAPI description of one API
// version, which each operation references.
type openAPIDocument[C ~string] struct {
	d *docRegistry[C]
	// schemas holds the component schemas keyed by type name.
	schemas         map[string]*jsonSchema
	protobufPackage string
	// errors holds the component error responses keyed by name; empty without
	// routes.
	errors map[string]*openAPIResponse
	// errorRefs holds the error responses of every operation keyed by status,
	// each referencing a component in errors.
	errorRefs map[string]*openAPIResponse
}

// newOpenAPIDocument derives the components of the API version that d
// describes.
func newOpenAPIDocument[C ~string](d *docRegistry[C], types []reflect.Type) (*openAPIDocument[C], error) {
	schemas, err := d.definitions(types)
	if err != nil {
		return nil, err
	}
	o := &openAPIDocument[C]{d: d, schemas: schemas}
	if len(d.cfg.Routes) != 0 {
		o.errors, o.errorRefs = o.errorResponses()
	}
	return o, nil
}

// protobufSchema annotates the OpenAPI components and generates the matching proto3 declarations.
func (o *openAPIDocument[C]) protobufSchema(types []reflect.Type, pkg string) (string, []protobufMessage, error) {
	o.protobufPackage = pkg
	cfg := o.d.cfg
	for _, root := range cfg.ProtobufRoots {
		if !slices.Contains(types, root) {
			return "", nil, fmt.Errorf("protobuf root %v is not a generated SDK type", root)
		}
	}
	desc, err := protobuf.Describe(cfg.ProtobufRoots...)
	if err != nil {
		return "", nil, err
	}
	src, err := desc.Schema(protobuf.SchemaOptions{Package: pkg, Reserved: cfg.ProtobufReserved})
	if err != nil {
		return "", nil, err
	}
	messages := make(map[reflect.Type]protobufMessage)
	for m := range desc.Messages() {
		fields, err := sdkFields(cfg, m.Type)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", m.Type, err)
		}
		visible := make(map[int]int, len(fields))
		for i := range fields {
			f := &fields[i]
			if len(f.index) != 1 {
				return "", nil, fmt.Errorf("%s.%s: promoted JSON fields need a named protobuf field", m.Type, f.name)
			}
			if f.field.Type.Kind() == reflect.Slice && f.omitZero && !f.omitEmpty {
				return "", nil, fmt.Errorf("%s.%s: protobuf cannot distinguish nil and empty slices for omitzero", m.Type, f.name)
			}
			visible[f.index[0]] = i
		}
		msg := protobufMessage{Type: m.Type, Fields: make([]protobufField, len(fields))}
		schema := o.schemas[typeName(m.Type)]
		if schema == nil {
			return "", nil, fmt.Errorf("missing OpenAPI schema for %s", m.Type)
		}
		schema.ProtobufMessage = m.Type.Name()
		schema.ProtobufReserved = slices.Sorted(slices.Values(cfg.ProtobufReserved[m.Type]))
		for f := range m.Fields() {
			sf := m.Type.Field(f.Index)
			i, ok := visible[f.Index]
			if !ok {
				return "", nil, fmt.Errorf("%s.%s: protobuf field is hidden from JSON", m.Type, sf.Name)
			}
			delete(visible, f.Index)
			field := &fields[i]
			msg.Fields[i] = protobufField{GoName: sf.Name, Number: int(f.Number), Name: field.name, Type: sf.Type, Kind: f.Kind, Repeated: f.Repeated, OmitZero: field.omitEmpty || field.omitZero}
			if err := msg.Fields[i].configure(cfg, field, &f); err != nil {
				return "", nil, fmt.Errorf("%s: %w", m.Type, err)
			}
			prop := schema.Properties[field.name]
			if prop == nil {
				return "", nil, fmt.Errorf("%s: missing OpenAPI property for %s", m.Type, f.Name)
			}
			prop.protobufProperty = protobufProperty{
				Number: int(f.Number),
				Name:   f.Name,
				Type:   f.TypeName(pkg),
				Label:  f.Label(),
			}
		}
		for i := range fields {
			if _, ok := visible[fields[i].index[0]]; ok {
				return "", nil, fmt.Errorf("%s.%s: missing protobuf field number", m.Type, fields[i].field.Name)
			}
		}
		messages[m.Type] = msg
	}
	responses, err := protobufResponseMessages(cfg.Routes, messages)
	if err != nil {
		return "", nil, err
	}
	return src, responses, nil
}

// write writes the OpenAPI 3.2 description of one API version. It shares the
// JSON presence, nullability, query, and type discovery rules of the Markdown
// reference.
func (o *openAPIDocument[C]) write(path, version string, out *preparedOutput) error {
	title := o.d.cfg.APIDocTitle
	if title == "" {
		title = "API"
	}
	root := &openAPIObject{
		ProtobufPackage: o.protobufPackage,
		OpenAPI:         openAPIVersion,
		Info:            openAPIInfo{Title: title, Version: version, Description: o.d.cfg.APIDocIntro},
		Paths:           map[string]*openAPIPathItem{},
		Components:      openAPIComponents{Schemas: o.schemas, Responses: o.errors},
	}
	names := map[string]int{}
	for i := range o.d.cfg.Routes {
		names[o.d.cfg.Routes[i].Name]++
	}
	operationIDs := map[string]struct{}{}
	operations := map[string]int{}
	spellings := map[string]int{}
	for i := range o.d.cfg.Routes {
		r := &o.d.cfg.Routes[i]
		method := r.Method
		if method == "" {
			// SSE clients use EventSource or their stream helper's GET default.
			method = http.MethodGet
		}
		path := openAPIPath(r.Path)
		// Paths that differ only in parameter names match the same requests,
		// and OpenAPI forbids spelling one path with different names.
		template := pathParamRe.ReplaceAllString(path, "{}")
		if j, ok := spellings[template]; ok && openAPIPath(o.d.cfg.Routes[j].Path) != path {
			return fmt.Errorf("routes[%d] (%q): path %s renames the parameters of %s in routes[%d] (%q); OpenAPI requires one spelling per path", i, r.Name, path, openAPIPath(o.d.cfg.Routes[j].Path), j, o.d.cfg.Routes[j].Name)
		} else if !ok {
			spellings[template] = i
		}
		key := method + " " + template
		if j, ok := operations[key]; ok {
			return fmt.Errorf("routes[%d] (%q): %s %s duplicates routes[%d] (%q); OpenAPI holds one operation per method and path", i, r.Name, method, path, j, o.d.cfg.Routes[j].Name)
		}
		operations[key] = i
		op, err := o.operation(r)
		if err != nil {
			return fmt.Errorf("route %q: %w", r.Name, err)
		}
		// Native clients need unique names; TypeScript-only APIs may reuse a
		// name in different client scopes, whose accessor qualifies it.
		if scope := routeClientScope(o.d.cfg.ClientScopes, r.Path); scope != nil && names[r.Name] > 1 {
			op.OperationID = scope.Name + "." + r.Name
		}
		if _, ok := operationIDs[op.OperationID]; ok {
			return fmt.Errorf("route %q: duplicate operationId %q", r.Name, op.OperationID)
		}
		operationIDs[op.OperationID] = struct{}{}
		item := root.Paths[path]
		if item == nil {
			item = &openAPIPathItem{}
			root.Paths[path] = item
		}
		item.set(method, op)
	}
	data, err := json.Marshal(root, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return err
	}
	return out.write(path, string(data)+"\n")
}

// errorResponses returns a component response per configured error status, or
// a default response when no error codes are configured, and the operation
// responses that reference them by status.
func (o *openAPIDocument[C]) errorResponses() (components, refs map[string]*openAPIResponse) {
	content := o.errorContent()
	if len(o.d.cfg.ErrorCodes) == 0 {
		desc := o.d.cfg.ErrorDoc
		if desc == "" {
			desc = "API error."
		}
		return map[string]*openAPIResponse{"error": {Description: desc, Content: content}},
			map[string]*openAPIResponse{"default": {Ref: "#/components/responses/error"}}
	}
	codes := map[int][]string{}
	for _, e := range o.d.cfg.ErrorCodes {
		codes[e.Status] = append(codes[e.Status], "`"+string(e.Code)+"`")
	}
	components = make(map[string]*openAPIResponse, len(codes))
	refs = make(map[string]*openAPIResponse, len(codes))
	for status, names := range codes {
		desc := "Error codes: " + strings.Join(names, ", ") + "."
		if o.d.cfg.ErrorDoc != "" {
			desc += "\n\n" + o.d.cfg.ErrorDoc
		}
		name := "error" + strconv.Itoa(status)
		components[name] = &openAPIResponse{Description: desc, Content: content}
		refs[strconv.Itoa(status)] = &openAPIResponse{Ref: "#/components/responses/" + name}
	}
	return components, refs
}

func (o *openAPIDocument[C]) errorContent() map[string]*openAPIMediaType {
	if name := clientErrorModel(o.d.cfg).TypeName; o.schemas[name] != nil {
		return map[string]*openAPIMediaType{"application/json": {Schema: &jsonSchema{Ref: "#/components/schemas/" + name}}}
	}
	return nil
}

func (o *openAPIDocument[C]) operation(r *apispec.Route) (*openAPIOperation, error) {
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
	fields, err := routeQueryFields(o.d.cfg, r)
	if err != nil {
		return nil, err
	}
	for i := range fields {
		f := &fields[i]
		t := f.field.Type
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		s, err := o.d.schema(t, false)
		if err != nil {
			return nil, fmt.Errorf("query %q: %w", f.name, err)
		}
		op.Parameters = append(op.Parameters, openAPIParameter{Name: f.name, In: "query", Description: o.d.fieldDoc[typeName(f.owner)][f.field.Name], Required: !f.optional, Schema: s})
	}
	if r.Req != nil {
		s, err := o.d.rootSchema(r.Req, false)
		if err != nil {
			return nil, err
		}
		op.RequestBody = &openAPIRequestBody{Required: true, Content: map[string]*openAPIMediaType{"application/json": {Schema: s}}}
	}
	resp, err := o.d.rootSchema(r.Resp, r.IsArray)
	if err != nil {
		return nil, err
	}
	if r.IsSSE {
		items, err := o.d.eventSchema(r, resp)
		if err != nil {
			return nil, err
		}
		op.Responses["200"] = &openAPIResponse{Description: "Server-sent event stream.", Content: map[string]*openAPIMediaType{"text/event-stream": {ItemSchema: items}}}
	} else {
		op.Responses["200"] = &openAPIResponse{Description: "Success.", Content: map[string]*openAPIMediaType{"application/json": {Schema: resp}}}
	}
	if message := r.ProtobufMessage(o.protobufPackage); message != "" {
		op.Responses["200"].Content[apidto.MediaTypeProtobuf] = &openAPIMediaType{
			ProtobufMessage: message,
		}
	}
	maps.Copy(op.Responses, o.errorRefs)
	if !r.SkipContentNegotiation {
		if op.Responses["406"] == nil {
			op.Responses["406"] = &openAPIResponse{Description: "No offered success media type is acceptable.", Content: o.errorContent()}
		}
		if r.Req != nil && op.Responses["415"] == nil {
			op.Responses["415"] = &openAPIResponse{Description: "The request body media type is unsupported.", Content: o.errorContent()}
		}
	}
	return op, nil
}

// jsonSchema is a JSON Schema 2020-12 object as embedded in OpenAPI 3.2.
type jsonSchema struct {
	protobufProperty

	ProtobufMessage  string `json:"x-protobuf-message,omitempty"`
	ProtobufReserved []int  `json:"x-protobuf-reserved,omitempty"`
	Ref              string `json:"$ref,omitempty"`
	// Type is a JSON type name, or a list of names when the value admits null.
	Type                 any                    `json:"type,omitzero"`
	Format               string                 `json:"format,omitempty"`
	Minimum              *int                   `json:"minimum,omitzero"`
	Maximum              *int                   `json:"maximum,omitzero"`
	Pattern              string                 `json:"pattern,omitempty"`
	ContentEncoding      string                 `json:"contentEncoding,omitempty"`
	ContentMediaType     string                 `json:"contentMediaType,omitempty"`
	ContentSchema        *jsonSchema            `json:"contentSchema,omitzero"`
	Const                string                 `json:"const,omitempty"`
	Enum                 []string               `json:"enum,omitempty"`
	Description          string                 `json:"description,omitempty"`
	Items                *jsonSchema            `json:"items,omitzero"`
	MinItems             *int                   `json:"minItems,omitzero"`
	MaxItems             *int                   `json:"maxItems,omitzero"`
	Properties           map[string]*jsonSchema `json:"properties,omitempty"`
	Required             []string               `json:"required,omitempty"`
	AdditionalProperties *jsonSchema            `json:"additionalProperties,omitzero"`
	PropertyNames        *jsonSchema            `json:"propertyNames,omitzero"`
	AllOf                []*jsonSchema          `json:"allOf,omitempty"`
	AnyOf                []*jsonSchema          `json:"anyOf,omitempty"`
	OneOf                []*jsonSchema          `json:"oneOf,omitempty"`

	// raw holds the configured [apispec.SpecialType.JSONSchema].
	raw jsontext.Value
}

// MarshalJSONTo preserves the members of configured raw schemas.
func (s *jsonSchema) MarshalJSONTo(enc *jsontext.Encoder) error {
	if s.raw != nil {
		return enc.WriteValue(s.raw)
	}
	return json.MarshalEncode(enc, (*jsonSchemaFields)(s))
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

// jsonSchemaFields marshals a jsonSchema's fields without its MarshalJSONTo method.
type jsonSchemaFields jsonSchema

// isEmptyJSONObject reports whether s is the JSON object {}.
func isEmptyJSONObject(s string) bool {
	var m map[string]jsontext.Value
	return json.Unmarshal([]byte(s), &m) == nil && m != nil && len(m) == 0
}
