// API and storage schema comparison with the release in the previous Git tag.

package apisdkgen

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// maxBaselineSize bounds a released document read from Git.
const maxBaselineSize = 64 << 20

// schemaRefPrefix starts each reference to a component schema.
const schemaRefPrefix = "#/components/schemas/"

// defsRefPrefix starts each reference to a storage schema definition.
const defsRefPrefix = "#/$defs/"

// jsonSchemaDialect identifies JSON Schema 2020-12, the dialect of storage
// schemas.
const jsonSchemaDialect = "https://json-schema.org/draft/2020-12/schema"

// apiSurface is the wire surface of one OpenAPI 3.2 document, normalized so that
// only what clients send and receive compares.
type apiSurface struct {
	protobuf protobufSurface
	routes   map[string]*routeShape // Keyed by method, path, and operationId.
	types    map[string]*typeShape  // Keyed by component schema name.
	defs     map[string]any         // Canonical schema of each type, to resolve references.
}

// parseSurface reads an OpenAPI 3.2 document and its optional protobuf extensions.
func parseSurface(data []byte) (*apiSurface, error) {
	doc := &oasDocument{}
	if err := json.Unmarshal(data, doc); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.2.") {
		return nil, fmt.Errorf("unsupported OpenAPI version %q; want 3.2.x", doc.OpenAPI)
	}
	s := &apiSurface{routes: map[string]*routeShape{}, types: map[string]*typeShape{}, defs: canonicalDefs(doc.Components.Schemas)}
	pb, err := parseProtobufSurface(doc.ProtobufPackage, doc.Components.Schemas)
	if err != nil {
		return nil, err
	}
	s.protobuf = pb
	var reqRoots, respRoots []any
	for path, item := range doc.Paths {
		if item == nil {
			continue
		}
		for method, op := range item.operations() {
			key := method + " " + path + " " + op.OperationID
			r, req, resp, err := doc.route(item.Parameters, op, &s.protobuf)
			if err != nil {
				return nil, fmt.Errorf("operation %s: %w", key, err)
			}
			s.routes[key] = r
			reqRoots = append(reqRoots, req...)
			respRoots = append(respRoots, resp...)
		}
	}
	schemas := doc.Components.Schemas
	reqTypes, respTypes := reachableSchemas(reqRoots, schemas), reachableSchemas(respRoots, schemas)
	for name, raw := range schemas {
		t := newTypeShape(raw)
		_, req := reqTypes[name]
		_, resp := respTypes[name]
		switch {
		case req && !resp:
			t.direction = directionRequest
		case resp && !req:
			t.direction = directionResponse
		default:
			t.direction = directionBoth
		}
		s.types[name] = t
	}
	return s, nil
}

// parseStorageSurface reads a storage schema: a JSON Schema 2020-12 document
// whose $defs hold one definition per type. Storage has no request or
// response split: the reader of a released file must accept what its writer
// produced, so every definition follows the request rules. The emitter admits
// null exactly where the reader accepts it, so the null rules apply as is.
func parseStorageSurface(data []byte) (*apiSurface, error) {
	doc := &jsonSchemaDocument[any]{}
	if err := json.Unmarshal(data, doc); err != nil {
		return nil, err
	}
	if doc.Schema != jsonSchemaDialect {
		return nil, fmt.Errorf("unsupported JSON Schema dialect %q; want %s", doc.Schema, jsonSchemaDialect)
	}
	s := &apiSurface{types: make(map[string]*typeShape, len(doc.Defs)), defs: canonicalDefs(doc.Defs)}
	for name, raw := range doc.Defs {
		t := newTypeShape(raw)
		t.direction = directionRequest
		s.types[name] = t
	}
	return s, nil
}

// breaks lists the changes from the released surface s to cur that break
// clients of s, following the direction each type had in s.
func (s *apiSurface) breaks(cur *apiSurface) []string {
	r := &refs{old: s.defs, cur: cur.defs}
	var out []string
	for _, key := range slices.Sorted(maps.Keys(s.routes)) {
		o, name := s.routes[key], "route "+key
		n, ok := cur.routes[key]
		if !ok {
			out = append(out, name+": removed")
			continue
		}
		out = o.request.appendChange(out, name+": request", &n.request, r)
		for _, pk := range slices.Sorted(maps.Keys(o.params)) {
			op := o.params[pk]
			what := fmt.Sprintf("%s: %s parameter %q", name, op.in, op.name)
			np, ok := n.params[pk]
			if !ok {
				out = append(out, what+" removed")
				continue
			}
			if !op.required && np.required {
				out = append(out, what+" became required")
			}
			out = op.schema.appendChange(out, what+" type", &np.schema, r)
		}
		for _, pk := range slices.Sorted(maps.Keys(n.params)) {
			if np := n.params[pk]; np.required && o.params[pk] == nil {
				out = append(out, fmt.Sprintf("%s: required %s parameter %q added", name, np.in, np.name))
			}
		}
		out = o.response.appendResponseChange(out, name+": response", &n.response, r)
		if o.protobufMessage != "" {
			if n.protobufMessage == "" {
				out = append(out, name+": protobuf response removed")
			} else if o.protobufMessage != n.protobufMessage {
				out = append(out, fmt.Sprintf("%s: protobuf message changed from %q to %q", name, o.protobufMessage, n.protobufMessage))
			}
		}
		if o.sse != n.sse {
			out = append(out, fmt.Sprintf("%s: SSE changed from %q to %q", name, strconv.FormatBool(o.sse), strconv.FormatBool(n.sse)))
		}
		for _, ev := range slices.Sorted(maps.Keys(o.events)) {
			oe := o.events[ev]
			ne, ok := n.events[ev]
			if !ok {
				out = append(out, fmt.Sprintf("%s: event %q removed", name, ev))
				continue
			}
			out = oe.appendResponseChange(out, fmt.Sprintf("%s: event %q type", name, ev), &ne, r)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.types)) {
		o, key := s.types[name], "type "+name
		n, ok := cur.types[name]
		if !ok {
			out = append(out, key+": removed")
			continue
		}
		if o.direction == directionResponse && o.definition.unconstrained() {
			// Clients accepted any value, null included.
			continue
		}
		switch {
		case o.kind != n.kind && r.same(o.core, n.core, o.direction == directionResponse, 0):
			// For example, a string became an enum. That compared all but null.
			out = append(out, (&typeShape{direction: o.direction, nullable: o.nullable}).directedBreaks(key, &typeShape{nullable: n.nullable}, r)...)
			continue
		case o.kind != n.kind:
			out = append(out, fmt.Sprintf("%s: kind changed from %q to %q", key, o.kind, n.kind))
			continue
		case o.direction == directionResponse:
			out = o.definition.appendResponseChange(out, key+": type", &n.definition, r)
		default:
			out = o.definition.appendChange(out, key+": type", &n.definition, r)
		}
		for _, v := range o.values {
			if !slices.Contains(n.values, v) {
				out = append(out, fmt.Sprintf("%s: value %s removed", key, v))
			}
		}
		out = append(out, o.directedBreaks(key, n, r)...)
	}
	return out
}

// routeShape is one operation's request and success response.
type routeShape struct {
	request         schemaShape
	params          map[string]*paramShape // Keyed by location and name.
	protobufMessage string                 // Fully qualified name, empty when the route does not offer protobuf.
	response        schemaShape            // For SSE, the payload of the default message event.
	sse             bool
	events          map[string]schemaShape // Named SSE events and their payloads.
}

type paramShape struct {
	in       string
	name     string
	required bool
	schema   schemaShape
}

type typeKind string

const (
	kindEnum   typeKind = "enum"
	kindObject typeKind = "object"
	kindOther  typeKind = "other"
)

// direction states which side of the wire produces a type's values.
type direction string

const (
	directionBoth     direction = "both"
	directionRequest  direction = "request"
	directionResponse direction = "response"
)

// typeShape is one component schema.
type typeShape struct {
	kind       typeKind
	direction  direction
	nullable   bool
	core       any         // The canonical schema without null.
	definition schemaShape // The whole schema of kindOther, without null; empty otherwise.
	values     []string    // Canonical JSON of each enum value other than null.
	fields     map[string]*fieldShape
}

// newTypeShape classifies a component schema without its null: an enum of
// values, an object of properties, or another definition, such as an array, a
// map, a scalar, or a composition, which compares as a whole. An enum or an
// object holds no other keyword, so that no constraint goes uncompared.
func newTypeShape(raw any) *typeShape {
	core, nullable := normalizeSchema(raw)
	m, _ := core.(map[string]any)
	t := &typeShape{nullable: nullable, core: core}
	keys := slices.Sorted(maps.Keys(m))
	only := func(allowed ...string) bool {
		return len(keys) != 0 && !slices.ContainsFunc(keys, func(k string) bool { return !slices.Contains(allowed, k) })
	}
	values, isList := m["enum"].([]any)
	switch {
	case isList && only("enum", "type"):
		t.kind = kindEnum
		for _, v := range values {
			t.values = append(t.values, canonicalJSON(v))
		}
	case m["type"] == "object" && only("properties", "required", "type"):
		t.kind = kindObject
		props, _ := m["properties"].(map[string]any)
		required, _ := m["required"].([]any)
		t.fields = make(map[string]*fieldShape, len(props))
		for name, p := range props {
			c, nullable := normalizeSchema(p)
			t.fields[name] = &fieldShape{schema: newSchemaShape(c), nullable: nullable, required: slices.Contains(required, any(name))}
		}
	default:
		t.kind = kindOther
		t.definition = newSchemaShape(core)
	}
	return t
}

// directedBreaks applies the rules for the side that reads the released type
// t: a writer may not lose an accepted type, and a reader may not receive a new
// one. Constraints do not count; see [refs.same].
func (t *typeShape) directedBreaks(key string, cur *typeShape, r *refs) []string {
	clientWrites := t.direction != directionResponse
	clientReads := t.direction != directionRequest
	responseOnly := clientReads && !clientWrites
	var out []string
	switch {
	case clientWrites && t.nullable && !cur.nullable:
		out = append(out, key+": no longer accepts null")
	case clientReads && !t.nullable && cur.nullable:
		out = append(out, key+": may be null")
	}
	for _, name := range slices.Sorted(maps.Keys(t.fields)) {
		o, what := t.fields[name], fmt.Sprintf("%s: field %q", key, name)
		n, ok := cur.fields[name]
		if !ok {
			out = append(out, what+" removed")
			continue
		}
		switch {
		case responseOnly && o.schema.unconstrained():
			// Clients accepted any value, null included.
		case !o.schema.same(&n.schema, r) && (!responseOnly || !o.schema.subsumes(&n.schema, r)):
			out = append(out, fmt.Sprintf("%s type changed from %s to %s", what, quoteLabel(o.label()), quoteLabel(n.label())))
		case clientWrites && o.nullable && !n.nullable:
			out = append(out, what+" no longer accepts null")
		case clientReads && !o.nullable && n.nullable:
			out = append(out, what+" may be null")
		}
		if clientWrites && !o.required && n.required {
			out = append(out, what+" became required")
		}
		if clientReads && o.required && !n.required {
			out = append(out, what+" became optional")
		}
	}
	if clientWrites {
		for _, name := range slices.Sorted(maps.Keys(cur.fields)) {
			if cur.fields[name].required && t.fields[name] == nil {
				out = append(out, fmt.Sprintf("%s: required field %q added", key, name))
			}
		}
	}
	return out
}

// fieldShape is one object property; its schema excludes null.
type fieldShape struct {
	schema   schemaShape
	nullable bool
	required bool
}

func (f *fieldShape) label() string {
	if f.nullable {
		return f.schema.label + " | null"
	}
	return f.schema.label
}

// noSchema is the shape of an absent request body, response, or event payload.
var noSchema = schemaShape{label: "none"}

// schemaShape is a normalized schema: its canonical JSON compares, and its
// label names it in messages.
type schemaShape struct {
	canonical string
	label     string
}

func newSchemaShape(canonical any) schemaShape {
	return schemaShape{canonical: canonicalJSON(canonical), label: schemaLabel(canonical)}
}

// same reports whether s and cur have the same type; see [refs.same].
func (s *schemaShape) same(cur *schemaShape, r *refs) bool {
	if s.canonical == cur.canonical {
		return true
	}
	if s.canonical == "" || cur.canonical == "" {
		return false
	}
	return r.same(s.decode(), cur.decode(), false, 0)
}

// appendChange appends to out that what changed from s to cur, unless they are
// the same.
func (s *schemaShape) appendChange(out []string, what string, cur *schemaShape, r *refs) []string {
	if s.same(cur, r) {
		return out
	}
	return append(out, fmt.Sprintf("%s changed from %s to %s", what, quoteLabel(s.label), quoteLabel(cur.label)))
}

// appendResponseChange is appendChange for a schema that only clients read: a
// change that s subsumes keeps them working.
func (s *schemaShape) appendResponseChange(out []string, what string, cur *schemaShape, r *refs) []string {
	if s.subsumes(cur, r) {
		return out
	}
	return s.appendChange(out, what, cur, r)
}

// subsumes is same for a schema that only clients read: an unconstrained schema
// may also become any type, and null or another alternative may go.
func (s *schemaShape) subsumes(cur *schemaShape, r *refs) bool {
	if s.canonical == cur.canonical {
		return true
	}
	if s.canonical == "" || cur.canonical == "" {
		return false
	}
	return r.same(s.decode(), cur.decode(), true, 0)
}

// unconstrained reports whether s admits every value: the empty schema, as a
// description-only schema normalizes, the true schema, or an anyOf with one of
// them.
func (s *schemaShape) unconstrained() bool {
	return s.canonical != "" && unconstrained(s.decode())
}

func (s *schemaShape) decode() any {
	var v any
	if err := json.Unmarshal([]byte(s.canonical), &v); err != nil {
		// Canonical forms are encoded JSON.
		panic(err)
	}
	return v
}

// quoteLabel quotes a schema label unless it is JSON, which stays readable.
func quoteLabel(l string) string {
	if strings.HasPrefix(l, "{") || strings.HasPrefix(l, "[") {
		return l
	}
	return strconv.Quote(l)
}

// schemaAnnotations never change which values a schema accepts.
var schemaAnnotations = []string{"$comment", "default", "deprecated", "description", "example", "examples", "externalDocs", "title"}

// normalizeSchema returns the canonical form of the JSON Schema s without null,
// and whether s admits null. It drops annotations and extensions, unwraps an
// allOf of one schema, sorts unordered keywords, and spells null in nested
// schemas as anyOf with null, so equivalent documents compare equal.
func normalizeSchema(s any) (any, bool) {
	m, ok := s.(map[string]any)
	if !ok {
		// A boolean schema; true admits every value, including null.
		return s, s == true
	}
	c := make(map[string]any, len(m))
	for k, v := range m {
		if !slices.Contains(schemaAnnotations, k) && !strings.HasPrefix(k, "x-") {
			c[k] = v
		}
	}
	if all, ok := c["allOf"].([]any); ok && len(all) == 1 && len(c) == 1 {
		return normalizeSchema(all[0])
	}
	nullable := false
	if list, ok := c["type"].([]any); ok {
		var types []string
		for _, v := range list {
			if v == "null" {
				nullable = true
			} else {
				types = append(types, fmt.Sprint(v))
			}
		}
		slices.Sort(types)
		switch len(types) {
		case 0:
			c["type"], nullable = "null", false
		case 1:
			c["type"] = types[0]
		default:
			c["type"] = types
		}
	}
	// An enum or a const admits null only when both it and the type do.
	if list, ok := c["enum"].([]any); ok {
		_, typed := c["type"]
		switch hasNull := slices.Contains(list, any(nil)); {
		case hasNull && (nullable || !typed) && len(list) > 1:
			c["enum"] = slices.DeleteFunc(slices.Clone(list), func(v any) bool { return v == nil })
			nullable = true
		case !hasNull || typed && !nullable:
			nullable = false
		}
	}
	if v, ok := c["const"]; ok && v != nil {
		nullable = false
	}
	for _, k := range []string{"anyOf", "oneOf"} {
		list, ok := c[k].([]any)
		if !ok || len(c) != 1 {
			continue
		}
		var rest []any
		for _, v := range list {
			if isNullSchema(v) {
				nullable = true
			} else {
				rest = append(rest, v)
			}
		}
		switch len(rest) {
		case 0:
			return map[string]any{"type": "null"}, false
		case 1:
			core, n := normalizeSchema(rest[0])
			return core, nullable || n
		}
		c[k] = rest
	}
	for k, v := range c {
		c[k] = normalizeKeyword(k, v)
	}
	return c, nullable
}

// normalizeKeyword normalizes the subschemas of keyword k and sorts its value
// when order has no meaning.
func normalizeKeyword(k string, v any) any {
	switch k {
	case "additionalItems", "additionalProperties", "contains", "contentSchema", "else", "if", "items", "not", "propertyNames", "then", "unevaluatedItems", "unevaluatedProperties":
		return canonicalSchema(v)
	case "$defs", "dependentSchemas", "patternProperties", "properties":
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		out := make(map[string]any, len(m))
		for name, s := range m {
			out[name] = canonicalSchema(s)
		}
		return out
	case "allOf", "anyOf", "oneOf", "prefixItems":
		list, ok := v.([]any)
		if !ok {
			return v
		}
		out := make([]any, len(list))
		for i, s := range list {
			out[i] = canonicalSchema(s)
		}
		if k != "prefixItems" {
			sortCanonical(out)
		}
		return out
	case "enum", "required":
		list, ok := v.([]any)
		if !ok {
			return v
		}
		out := slices.Clone(list)
		sortCanonical(out)
		return out
	default:
		return v
	}
}

// maxRefDepth bounds how many references one comparison follows, so that
// recursive definitions terminate.
const maxRefDepth = 32

// refs resolves the references of the released and current documents.
type refs struct {
	old, cur map[string]any
}

// deref replaces a reference by its definition when the other schema is
// inline: o resolves in the released document and n in the current one. Two
// references stay: the same name compares as its own type, and a different
// name is a different type.
func (r *refs) deref(o, n any) (od, nd any, ok bool) {
	on, oRef := refName(o)
	nn, nRef := refName(n)
	switch {
	case oRef && nRef:
		return o, n, false
	case oRef:
		od, ok = r.old[on]
		return od, n, ok
	case nRef:
		nd, ok = r.cur[nn]
		return o, nd, ok
	}
	return o, n, false
}

// same reports whether the canonical schemas o, released, and n, current, have
// the same type. Constraints do not count, whether they tighten or loosen:
// they usually document limits that were implicit. A string enum is a
// constrained string, but may not lose a value. A named type matches the
// inline schema it defines. With response, n may also be any type where o is
// unconstrained, and hold fewer alternatives than o.
func (r *refs) same(o, n any, response bool, depth int) bool {
	if canonicalJSON(o) == canonicalJSON(n) || response && unconstrained(o) {
		return true
	}
	if depth == maxRefDepth {
		return false
	}
	if o, n, ok := r.deref(o, n); ok {
		return r.same(o, n, response, depth+1)
	}
	oList, oAny := anyOf(o)
	nList, nAny := anyOf(n)
	if oAny || nAny {
		if !oAny {
			oList = []any{o}
		}
		if !nAny {
			nList = []any{n}
		}
		for _, nv := range nList {
			if !slices.ContainsFunc(oList, func(ov any) bool { return r.same(ov, nv, response, depth+1) }) {
				return false
			}
		}
		return response || !slices.ContainsFunc(oList, func(ov any) bool {
			return !slices.ContainsFunc(nList, func(nv any) bool { return r.same(ov, nv, response, depth+1) })
		})
	}
	om, ok := o.(map[string]any)
	nm, ok2 := n.(map[string]any)
	if !ok || !ok2 {
		return false
	}
	if numericString(om) != numericString(nm) || otherLength(om, nm) || losesValue(om, nm) {
		return false
	}
	for _, m := range []map[string]any{om, nm} {
		for k := range m {
			if !slices.Contains(constraintKeywords, k) && !r.sameKeyword(k, om, nm, response, depth+1) {
				return false
			}
		}
	}
	return true
}

// constraintKeywords lists the keywords that restrict the values of a type
// without changing it. [losesValue] compares const and enum, [numericString]
// format, and [otherLength] pattern.
var constraintKeywords = []string{
	"const", "contains", "enum", "exclusiveMaximum", "exclusiveMinimum", "format",
	"maxContains", "maxItems", "maxLength", "maxProperties", "maximum",
	"minContains", "minItems", "minLength", "minProperties", "minimum",
	"multipleOf", "not", "pattern", "uniqueItems",
}

// sameKeyword is [refs.same] for the keyword k, which o or n may lack.
func (r *refs) sameKeyword(k string, o, n map[string]any, response bool, depth int) bool {
	ov, inOld := o[k]
	nv, inCur := n[k]
	switch k {
	case "additionalProperties", "items":
		// An absent schema admits any value. False only closes an object or array
		// whose other members are not typed.
		if !inOld {
			ov = map[string]any{}
		}
		if !inCur {
			nv = map[string]any{}
		}
		if (ov == false || unconstrained(ov)) && (nv == false || unconstrained(nv)) {
			return true
		}
		return r.same(ov, nv, response, depth)
	case "propertyNames":
		// Object keys are strings.
		if !inOld {
			ov = map[string]any{"type": "string"}
		}
		if !inCur {
			nv = map[string]any{"type": "string"}
		}
		return r.same(ov, nv, response, depth)
	}
	if !inOld || !inCur {
		return false
	}
	if canonicalJSON(ov) == canonicalJSON(nv) {
		return true
	}
	switch k {
	case "properties":
		om, ok := ov.(map[string]any)
		nm, ok2 := nv.(map[string]any)
		if !ok || !ok2 || len(om) != len(nm) {
			return false
		}
		for name, p := range om {
			if q, ok := nm[name]; !ok || !r.same(p, q, response, depth) {
				return false
			}
		}
		return true
	case "allOf", "oneOf", "prefixItems":
		ol, ok := ov.([]any)
		nl, ok2 := nv.([]any)
		if !ok || !ok2 || len(ol) != len(nl) {
			return false
		}
		for i := range ol {
			if !r.same(ol[i], nl[i], response, depth) {
				return false
			}
		}
		return true
	}
	return false
}

// numericString reports whether the canonical schema m is a string that holds
// a number, as the key of a map with integer keys is. Typed clients read it as
// a number, so it is another type than a string.
func numericString(m map[string]any) bool {
	if m["type"] != "string" {
		return false
	}
	switch m["format"] {
	case "double", "float", "int", "int16", "int32", "int64", "int8", "uint", "uint16", "uint32", "uint64", "uint8", "uintptr":
		return true
	}
	return false
}

// otherLength reports whether o and n are byte arrays of different lengths, which
// the pattern of their encoding states: these types share no value.
func otherLength(o, n map[string]any) bool {
	op, ok := o["pattern"]
	np, ok2 := n["pattern"]
	return ok && ok2 && op != np && o["contentEncoding"] != nil && n["contentEncoding"] != nil
}

// losesValue reports whether n lists values and lacks one that o lists.
func losesValue(o, n map[string]any) bool {
	listed := func(m map[string]any) ([]any, bool) {
		if v, ok := m["const"]; ok {
			return []any{v}, true
		}
		list, ok := m["enum"].([]any)
		return list, ok
	}
	ol, ok := listed(o)
	nl, ok2 := listed(n)
	return ok && ok2 && slices.ContainsFunc(ol, func(v any) bool {
		want := canonicalJSON(v)
		return !slices.ContainsFunc(nl, func(w any) bool { return canonicalJSON(w) == want })
	})
}

// canonicalDefs returns the canonical schema of each definition.
func canonicalDefs(defs map[string]any) map[string]any {
	out := make(map[string]any, len(defs))
	for name, raw := range defs {
		out[name] = canonicalSchema(raw)
	}
	return out
}

// refName returns the definition that the canonical schema v only references.
func refName(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return "", false
	}
	ref, ok := m["$ref"].(string)
	if !ok {
		return "", false
	}
	if name, ok := strings.CutPrefix(ref, defsRefPrefix); ok {
		return name, true
	}
	return strings.CutPrefix(ref, schemaRefPrefix)
}

// unconstrained reports whether the canonical schema v admits every value.
func unconstrained(v any) bool {
	if v == true {
		return true
	}
	if m, ok := v.(map[string]any); ok && len(m) == 0 {
		return true
	}
	list, ok := anyOf(v)
	return ok && slices.ContainsFunc(list, unconstrained)
}

// anyOf returns the alternatives of the canonical schema v when v is only an
// anyOf, as a nullable schema is.
func anyOf(v any) ([]any, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return nil, false
	}
	list, ok := m["anyOf"].([]any)
	return list, ok
}

// canonicalSchema returns the canonical form of s including null.
func canonicalSchema(s any) any {
	core, nullable := normalizeSchema(s)
	if !nullable || core == true {
		return core
	}
	return map[string]any{"anyOf": []any{core, map[string]any{"type": "null"}}}
}

func isNullSchema(s any) bool {
	core, _ := normalizeSchema(s)
	m, ok := core.(map[string]any)
	return ok && len(m) == 1 && m["type"] == "null"
}

func sortCanonical(list []any) {
	slices.SortFunc(list, func(a, b any) int { return cmp.Compare(canonicalJSON(a), canonicalJSON(b)) })
}

// canonicalJSON encodes a decoded JSON value; maps encode with sorted keys.
func canonicalJSON(v any) string {
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		// Values decoded from JSON always encode.
		panic(err)
	}
	return string(data)
}

// schemaLabel names a canonical schema in messages: a component name, a
// primitive type and format, or an array or map of those; otherwise its JSON.
func schemaLabel(s any) string {
	m, ok := s.(map[string]any)
	if !ok {
		return canonicalJSON(s)
	}
	keys := slices.Sorted(maps.Keys(m))
	typ, _ := m["type"].(string)
	switch {
	case len(keys) == 0:
		return "any"
	case slices.Equal(keys, []string{"$ref"}):
		ref, _ := m["$ref"].(string)
		if name, ok := strings.CutPrefix(ref, defsRefPrefix); ok {
			return name
		}
		return strings.TrimPrefix(ref, schemaRefPrefix)
	case slices.Equal(keys, []string{"type"}) && typ != "":
		return typ
	case slices.Equal(keys, []string{"format", "type"}) && typ != "":
		return fmt.Sprintf("%s(%v)", typ, m["format"])
	case slices.Equal(keys, []string{"contentEncoding", "type"}) && typ == "string":
		return fmt.Sprintf("%v string", m["contentEncoding"])
	case slices.Equal(keys, []string{"items", "type"}) && typ == "array":
		elem := schemaLabel(m["items"])
		if strings.Contains(elem, " | ") {
			elem = "(" + elem + ")"
		}
		return elem + "[]"
	case slices.Equal(keys, []string{"additionalProperties", "type"}) && typ == "object":
		return "Record<string, " + schemaLabel(m["additionalProperties"]) + ">"
	case slices.Equal(keys, []string{"anyOf"}):
		list, _ := m["anyOf"].([]any)
		if len(list) == 2 && (isNullSchema(list[0]) || isNullSchema(list[1])) {
			if isNullSchema(list[0]) {
				return schemaLabel(list[1]) + " | null"
			}
			return schemaLabel(list[0]) + " | null"
		}
	}
	return canonicalJSON(s)
}

// reachableSchemas returns the component schemas that roots reference,
// directly or through other component schemas.
func reachableSchemas(roots []any, schemas map[string]any) map[string]struct{} {
	seen := map[string]struct{}{}
	queue := slices.Clone(roots)
	for len(queue) != 0 {
		v := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		switch v := v.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				if name, ok := strings.CutPrefix(ref, schemaRefPrefix); ok {
					if _, ok := seen[name]; !ok {
						seen[name] = struct{}{}
						queue = append(queue, schemas[name])
					}
				}
			}
			for _, child := range v {
				queue = append(queue, child)
			}
		case []any:
			queue = append(queue, v...)
		}
	}
	return seen
}

// oasDocument is the part of an OpenAPI 3.2 document that the comparison reads.
// Schemas stay decoded JSON so that every JSON Schema keyword compares.
type oasDocument struct {
	ProtobufPackage string                  `json:"x-protobuf-package"`
	OpenAPI         string                  `json:"openapi"`
	Paths           map[string]*oasPathItem `json:"paths"`
	Components      oasComponents           `json:"components"`
}

// route returns the shape of op and the schemas that its requests and responses
// hold. Operation parameters override shared ones of the same name and location.
func (doc *oasDocument) route(shared []*oasParameter, op *oasOperation, pb *protobufSurface) (r *routeShape, req, resp []any, err error) {
	r = &routeShape{request: noSchema, params: map[string]*paramShape{}, response: noSchema}
	for _, p := range slices.Concat(shared, op.Parameters) {
		if p == nil {
			continue
		}
		p, err := resolveRef(doc.Components.Parameters, p, "parameters")
		if err != nil {
			return nil, nil, nil, err
		}
		schema := newSchemaShape(canonicalSchema(p.Schema))
		if p.Content != nil {
			schema = p.Content.shape()
		}
		r.params[p.In+" "+p.Name] = &paramShape{in: p.In, name: p.Name, required: p.Required, schema: schema}
		req = append(req, p.Schema)
		req = p.Content.appendSchemas(req)
	}
	if op.RequestBody != nil {
		body, err := resolveRef(doc.Components.RequestBodies, op.RequestBody, "requestBodies")
		if err != nil {
			return nil, nil, nil, err
		}
		r.request = body.Content.shape()
		req = body.Content.appendSchemas(req)
	}
	// The success response is the lowest 2xx status, then the 2XX range.
	var success *oasResponse
	for _, status := range slices.Sorted(maps.Keys(op.Responses)) {
		if op.Responses[status] == nil {
			continue
		}
		res, err := resolveRef(doc.Components.Responses, op.Responses[status], "responses")
		if err != nil {
			return nil, nil, nil, fmt.Errorf("response %s: %w", status, err)
		}
		if media, ok := res.Content["application/protobuf"]; ok {
			if media == nil || media.ProtobufMessage == "" {
				return nil, nil, nil, fmt.Errorf("response %s: application/protobuf requires x-protobuf-message", status)
			}
			name, ok := strings.CutPrefix(media.ProtobufMessage, pb.pkg+".")
			if !ok || pb.messages[name] == nil {
				return nil, nil, nil, fmt.Errorf("response %s: unknown protobuf message %q", status, media.ProtobufMessage)
			}
		}
		resp = res.Content.appendSchemas(resp)
		if success == nil && strings.HasPrefix(status, "2") {
			success = res
		}
	}
	if success == nil {
		return r, req, resp, nil
	}
	if stream := success.Content["text/event-stream"]; stream != nil {
		r.sse, r.events = true, sseEvents(stream.ItemSchema)
		if p, ok := r.events["message"]; ok {
			r.response = p
			delete(r.events, "message")
		}
	} else {
		content := success.Content
		if media := content["application/protobuf"]; media != nil {
			r.protobufMessage = media.ProtobufMessage
			content = maps.Clone(content)
			delete(content, "application/protobuf")
		}
		r.response = content.shape()
	}
	return r, req, resp, nil
}

// sseEvents returns the data payload of each event in a text/event-stream
// itemSchema: each oneOf or anyOf branch, or the schema itself, is one event
// named by its event property's const, by default "message".
func sseEvents(item any) map[string]schemaShape {
	m, _ := item.(map[string]any)
	branches := []any{m}
	if list, ok := m["oneOf"].([]any); ok {
		branches = list
	} else if list, ok := m["anyOf"].([]any); ok {
		branches = list
	}
	events := map[string]schemaShape{}
	for _, b := range branches {
		bm, _ := b.(map[string]any)
		props, _ := bm["properties"].(map[string]any)
		name := "message"
		if ev, ok := props["event"].(map[string]any); ok {
			if c, ok := ev["const"].(string); ok {
				name = c
			}
		}
		payload := noSchema
		if data, ok := props["data"].(map[string]any); ok {
			if s, ok := data["contentSchema"]; ok {
				payload = newSchemaShape(canonicalSchema(s))
			}
		}
		events[name] = payload
	}
	return events
}

// oasPathItem holds the operations of one path.
type oasPathItem struct {
	Get                  *oasOperation            `json:"get"`
	Put                  *oasOperation            `json:"put"`
	Post                 *oasOperation            `json:"post"`
	Delete               *oasOperation            `json:"delete"`
	Options              *oasOperation            `json:"options"`
	Head                 *oasOperation            `json:"head"`
	Patch                *oasOperation            `json:"patch"`
	Trace                *oasOperation            `json:"trace"`
	Query                *oasOperation            `json:"query"`
	AdditionalOperations map[string]*oasOperation `json:"additionalOperations"`
	Parameters           []*oasParameter          `json:"parameters"`
}

// operations yields each operation with its upper-case HTTP method.
func (p *oasPathItem) operations() iter.Seq2[string, *oasOperation] {
	return func(yield func(string, *oasOperation) bool) {
		for method, op := range map[string]*oasOperation{
			"GET": p.Get, "PUT": p.Put, "POST": p.Post, "DELETE": p.Delete, "OPTIONS": p.Options,
			"HEAD": p.Head, "PATCH": p.Patch, "TRACE": p.Trace, "QUERY": p.Query,
		} {
			if op != nil && !yield(method, op) {
				return
			}
		}
		for method, op := range p.AdditionalOperations {
			if op != nil && !yield(strings.ToUpper(method), op) {
				return
			}
		}
	}
}

type oasOperation struct {
	OperationID string                  `json:"operationId"`
	Parameters  []*oasParameter         `json:"parameters"`
	RequestBody *oasRequestBody         `json:"requestBody"`
	Responses   map[string]*oasResponse `json:"responses"`
}

type oasComponents struct {
	Schemas       map[string]any             `json:"schemas"`
	Parameters    map[string]*oasParameter   `json:"parameters"`
	RequestBodies map[string]*oasRequestBody `json:"requestBodies"`
	Responses     map[string]*oasResponse    `json:"responses"`
}

// oasReference is the $ref of a Reference Object to a component.
type oasReference struct {
	Ref string `json:"$ref"`
}

func (r *oasReference) reference() string { return r.Ref }

type oasParameter struct {
	oasReference

	Name     string     `json:"name"`
	In       string     `json:"in"`
	Required bool       `json:"required"`
	Schema   any        `json:"schema"`
	Content  oasContent `json:"content"`
}

type oasRequestBody struct {
	oasReference

	Content oasContent `json:"content"`
}

type oasResponse struct {
	oasReference

	Content oasContent `json:"content"`
}

type oasMediaType struct {
	ProtobufMessage string `json:"x-protobuf-message"`
	Schema          any    `json:"schema"`
	ItemSchema      any    `json:"itemSchema"`
}

// oasContent is a Content Object, keyed by media type.
type oasContent map[string]*oasMediaType

// shape describes c: the schema of a lone JSON media type, otherwise every
// media type's schema and item schema.
func (c oasContent) shape() schemaShape {
	if len(c) == 0 {
		return noSchema
	}
	if j := c["application/json"]; j != nil && len(c) == 1 && j.ItemSchema == nil {
		return newSchemaShape(canonicalSchema(j.Schema))
	}
	all := make(map[string]any, len(c))
	for mt, m := range c {
		e := map[string]any{}
		if m.Schema != nil {
			e["schema"] = canonicalSchema(m.Schema)
		}
		if m.ItemSchema != nil {
			e["itemSchema"] = canonicalSchema(m.ItemSchema)
		}
		all[strings.ToLower(mt)] = e
	}
	return newSchemaShape(all)
}

// appendSchemas appends the schema and item schema of each media type in c.
func (c oasContent) appendSchemas(out []any) []any {
	for _, m := range c {
		out = append(out, m.Schema, m.ItemSchema)
	}
	return out
}

// resolveRef follows Reference Objects to components of kind, such as
// "responses", until it reaches a definition.
func resolveRef[P interface{ reference() string }](components map[string]P, v P, kind string) (P, error) {
	for range len(components) + 1 {
		ref := v.reference()
		if ref == "" {
			return v, nil
		}
		name, ok := strings.CutPrefix(ref, "#/components/"+kind+"/")
		next, found := components[name]
		if !ok || !found {
			var zero P
			return zero, fmt.Errorf("unresolved reference %q", ref)
		}
		v = next
	}
	var zero P
	return zero, fmt.Errorf("reference cycle through %q", v.reference())
}

// errNoWorkTree reports that the output is outside a Git work tree, so there
// is no release to compare with.
var errNoWorkTree = errors.New("not in a Git work tree")

// releaseBaseline reads documents from the most recent tag reachable from HEAD.
type releaseBaseline struct {
	dir string // Existing directory that Git commands and paths are relative to.
	tag string
}

// findBaseline returns errNoWorkTree when dir is outside a Git work tree. A work tree
// must have the release history: a shallow clone or a missing tag is an error
// rather than a skipped check.
func findBaseline(dir string) (*releaseBaseline, error) {
	for {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			break
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, fmt.Errorf("no existing ancestor of %s", dir)
		}
		dir = parent
	}
	b := &releaseBaseline{dir: dir}
	shallow, err := b.git("rev-parse", "--is-shallow-repository")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return nil, errNoWorkTree
		}
		return nil, err
	}
	if strings.TrimSpace(string(shallow)) == "true" {
		return nil, errors.New("compare with the previous release tag: the clone is shallow; fetch the full history and tags (git fetch --unshallow --tags, or actions/checkout fetch-depth: 0)")
	}
	tag, err := b.git("describe", "--tags", "--abbrev=0", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("compare with the previous release tag: %w; fetch tags with git fetch --tags", err)
	}
	b.tag = strings.TrimSpace(string(tag))
	return b, nil
}

// surface parses the document released at path, or returns an error wrapping
// fs.ErrNotExist when the tag lacks it.
func (b *releaseBaseline) surface(path string, parse func([]byte) (*apiSurface, error)) (*apiSurface, error) {
	rel, err := filepath.Rel(b.dir, path)
	if err != nil {
		return nil, err
	}
	// Paths are relative to the command's directory; -z keeps them unquoted.
	entry, err := b.git("ls-tree", "-z", "-l", b.tag, "--", filepath.ToSlash(rel))
	if err != nil {
		return nil, err
	}
	if len(entry) == 0 {
		return nil, fmt.Errorf("%s:%s: %w", b.tag, rel, fs.ErrNotExist)
	}
	meta, _, _ := strings.Cut(string(entry), "\t")
	fields := strings.Fields(meta)
	if len(fields) != 4 || fields[1] != "blob" {
		return nil, fmt.Errorf("%s:%s is not a file", b.tag, rel)
	}
	if size, err := strconv.ParseInt(fields[3], 10, 64); err != nil || size > maxBaselineSize {
		return nil, fmt.Errorf("%s:%s has unsupported size %q", b.tag, rel, fields[3])
	}
	data, err := b.git("cat-file", "blob", fields[2])
	if err != nil {
		return nil, err
	}
	s, err := parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s:%s: %w", b.tag, rel, err)
	}
	return s, nil
}

func (b *releaseBaseline) git(args ...string) ([]byte, error) {
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = b.dir
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(stdout, maxBaselineSize+1))
	if err == nil && len(data) > maxBaselineSize {
		err = errors.New("output too large")
	}
	if err != nil {
		_ = cmd.Process.Kill()
	}
	if werr := cmd.Wait(); err == nil && werr != nil {
		err = werr
	}
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return data, nil
}
