// Storage schema generation and comparison with the release in the previous Git tag.

package apisdkgen

import (
	"bytes"
	"cmp"
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/maruel/apisdkgen/apispec"
)

// StorageSchema is the JSON Schema 2020-12 document of one persisted format.
type StorageSchema struct {
	path string
	spec apispec.Storage
}

// NewStorageSchema constructs the schema written at path, such as
// data/v1/schema.json, for spec. The directory of path must hold the Go source
// that declares the types' documentation and string enum constants; a type
// declared elsewhere is described without them. The caller must not mutate
// spec after construction.
func NewStorageSchema(path string, spec apispec.Storage) StorageSchema {
	return StorageSchema{path: filepath.Clean(path), spec: spec}
}

// Generate writes the schema unless the file already holds it. The schema's
// $defs holds one definition per named type, keyed by its Go name, so two
// reachable types must not share a name.
//
// Inside a Git work tree, Generate first compares the schema with the file in
// the most recent tag reachable from HEAD, like [API.Generate], and fails on a
// change that stops the new reader from accepting data that the released
// writer produced. These changes break:
//   - a definition: removal; a changed kind among enum, object, and other; a
//     removed enum value; a changed definition of another schema, such as an
//     array or a map.
//   - a field: removal; a changed type, including its constraints such as the
//     bounds of a sized integer, the length of an array, the key type of a
//     map, and the whole explicit schema of a built-in type or a
//     SpecialTypes entry; no longer accepting null.
//
// The schema states what the reader accepts, as described by [apispec.JSON]
// and [apispec.TOML], so no field is required and adding a field never breaks.
// A pointer admits null even when its element's explicit schema does not, so
// turning that pointer into a value breaks. Descriptions, defaults, examples,
// and key order never count.
// A file absent from the tag is unreleased and may change freely; removing a
// released file is not reported. Ship a breaking change as a new storage
// version.
func (s *StorageSchema) Generate() error {
	content, err := s.prepare()
	if err != nil {
		return err
	}
	return writeOutput(s.path, content)
}

// Verify reports a missing or changed schema without writing it. It applies
// the release comparison described by [StorageSchema.Generate].
func (s *StorageSchema) Verify() error {
	content, err := s.prepare()
	if err != nil {
		return fmt.Errorf("generate for verification: %w", err)
	}
	out := &verifyOutput{expected: map[string]struct{}{}}
	if err := out.checkFile(s.path, content); err != nil {
		return err
	}
	if len(out.differences) != 0 {
		return fmt.Errorf("storage schema is stale:\n%s", strings.Join(out.differences, "\n"))
	}
	return nil
}

// prepare renders the schema and rejects breaking changes to its release.
func (s *StorageSchema) prepare() (string, error) {
	if err := s.spec.Validate(); err != nil {
		return "", fmt.Errorf("invalid storage specification: %w", err)
	}
	content, err := s.render()
	if err != nil {
		return "", fmt.Errorf("storage schema %s: %w", s.path, err)
	}
	base, err := findBaseline(filepath.Dir(s.path))
	if errors.Is(err, errNoWorkTree) {
		return content, nil
	}
	if err != nil {
		return "", err
	}
	old, err := base.surface(s.path, parseStorageSurface)
	if errors.Is(err, fs.ErrNotExist) {
		return content, nil
	}
	if err != nil {
		return "", err
	}
	cur, err := parseStorageSurface([]byte(content))
	if err != nil {
		return "", err
	}
	if breaks := old.breaks(cur); len(breaks) != 0 {
		return "", fmt.Errorf("breaking changes to %s released in %s; ship them as a new storage version:\n%s", s.path, base.tag, strings.Join(breaks, "\n"))
	}
	return content, nil
}

// render emits the definitions with the SDK's Go type mapping. The package of
// every walked type counts as an SDK package, so each gets a definition.
//
// TODO: a JSON root's definition rejects a top-level null, but
// encoding/json/v2 reads null into a root as its zero value, so the schema
// states less than the reader accepts. No consumer writes a null root.
// Decide whether the document should describe roots as nullable, for example
// with a root schema per Types entry, and how the release comparison treats
// that change.
func (s *StorageSchema) render() (string, error) {
	types, specials, err := s.walkTypes()
	if err != nil {
		return "", err
	}
	pkgs := map[string]struct{}{}
	for _, t := range types {
		pkgs[t.PkgPath()] = struct{}{}
	}
	cfg := &apispec.Config[string]{SDKPackagePaths: pkgs, SpecialTypes: specials}
	docs, err := loadDocsInDir(filepath.Dir(s.path), cfg, types)
	if err != nil {
		return "", fmt.Errorf("loading docs: %w", err)
	}
	docs.storage = s.spec.Format
	defs, err := docs.definitions(types)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(&jsonSchemaDocument[*jsonSchema]{Schema: jsonSchemaDialect, Defs: defs}); err != nil {
		return "", err
	}
	return b.String(), nil
}

// jsonBuiltins holds the schema of each type that encoding/json/v2 encodes
// natively despite its methods. It reads null into either natively, without
// calling their methods.
// json.RawMessage is an alias of jsontext.Value.
var jsonBuiltins = []apispec.SpecialType{
	{Type: reflect.TypeFor[time.Time](), JSONSchema: `{"type":"string","format":"date-time"}`},
	{Type: reflect.TypeFor[jsontext.Value](), JSONSchema: `{}`},
}

// walkTypes returns each named type that the spec's format reads from its
// roots, and the explicit schemas: the SpecialTypes entries and, for JSON, the
// built-in schemas they do not replace. The walk stops at each explicit
// schema. Any other type whose custom codec the format would call, an
// interface, and an anonymous struct need one.
func (s *StorageSchema) walkTypes() ([]reflect.Type, []apispec.SpecialType, error) {
	spec := &s.spec
	specials := slices.Clone(spec.SpecialTypes)
	if spec.Format == apispec.JSON {
		for _, b := range jsonBuiltins {
			if !hasSpecial(specials, b.Type) {
				specials = append(specials, b)
			}
		}
	}
	seen := map[reflect.Type]struct{}{}
	names := map[string]reflect.Type{}
	var order []reflect.Type
	var walk func(reflect.Type) error
	walk = func(t reflect.Type) error {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if _, ok := seen[t]; ok {
			return nil
		}
		seen[t] = struct{}{}
		if hasSpecial(specials, t) {
			return nil
		}
		if customCodec(spec.Format, t) {
			return fmt.Errorf("%s has a custom marshaler or unmarshaler; give it a JSONSchema in SpecialTypes", t)
		}
		if spec.Format == apispec.TOML && t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return fmt.Errorf("byte slice %s has no TOML form; give it a JSONSchema in SpecialTypes", t)
		}
		switch t.Kind() {
		case reflect.Interface:
			return fmt.Errorf("interface type %s needs a JSONSchema in SpecialTypes", t)
		case reflect.Struct:
			if t.Name() == "" {
				return fmt.Errorf("anonymous struct %s needs a named type or a JSONSchema in SpecialTypes", t)
			}
			fields, err := storageFields(spec.Format, t)
			if err != nil {
				return err
			}
			for _, f := range fields {
				if err := walk(f.field.Type); err != nil {
					return fmt.Errorf("%s.%s: %w", t.Name(), f.field.Name, err)
				}
			}
		case reflect.Array, reflect.Slice:
			if err := walk(t.Elem()); err != nil {
				return err
			}
		case reflect.Map:
			if err := walk(t.Key()); err != nil {
				return err
			}
			if err := walk(t.Elem()); err != nil {
				return err
			}
		default:
			// Scalars hold no other type.
		}
		if t.Name() != "" && t.PkgPath() != "" {
			if prior, ok := names[t.Name()]; ok {
				return fmt.Errorf("type name %q is shared by %s and %s", t.Name(), prior, t)
			}
			names[t.Name()] = t
			order = append(order, t)
		}
		return nil
	}
	for i, t := range spec.Types {
		if hasSpecial(specials, t) {
			return nil, nil, fmt.Errorf("types[%d]: %s has its own schema; list the types that hold it", i, t)
		}
		if err := walk(t); err != nil {
			return nil, nil, err
		}
	}
	return order, specials, nil
}

// hasSpecial reports whether specials holds an entry for t.
func hasSpecial(specials []apispec.SpecialType, t reflect.Type) bool {
	return slices.ContainsFunc(specials, func(e apispec.SpecialType) bool { return e.Type == t })
}

// customCodec reports whether format encodes or decodes t, or a pointer to t,
// with its own methods: for JSON, the methods that encoding/json/v2 calls;
// go-toml/v2 calls only text codecs by default.
func customCodec(format apispec.Format, t reflect.Type) bool {
	codecs := []reflect.Type{reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]()}
	if format == apispec.JSON {
		codecs = append(codecs, reflect.TypeFor[encoding.TextAppender](), reflect.TypeFor[jsonv2.Marshaler](), reflect.TypeFor[jsonv2.MarshalerTo](), reflect.TypeFor[jsonv2.Unmarshaler](), reflect.TypeFor[jsonv2.UnmarshalerFrom]())
	}
	return slices.ContainsFunc(codecs, func(c reflect.Type) bool { return t.Implements(c) || reflect.PointerTo(t).Implements(c) })
}

// decodesOwnNull reports whether t is the exception to the null rule of
// [apispec.JSON]: a value whose UnmarshalJSON or UnmarshalJSONFrom method, on
// t or *t, receives the null. A built-in is decoded natively instead.
func decodesOwnNull(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return !hasSpecial(jsonBuiltins, t) && (p.Implements(reflect.TypeFor[jsonv2.Unmarshaler]()) || p.Implements(reflect.TypeFor[jsonv2.UnmarshalerFrom]()))
}

// storageFields returns the fields of struct t that format reads.
func storageFields(format apispec.Format, t reflect.Type) ([]schemaField, error) {
	if format == apispec.TOML {
		return tomlFields(t), nil
	}
	return jsonV2Fields(t)
}

// jsonV2Fields returns the fields that encoding/json/v2 reads into struct t,
// as described by [apispec.JSON]: a breadth-first search through embedded
// structs, where an embedded struct already seen contributes its own fields
// but not those it embeds.
func jsonV2Fields(t reflect.Type) ([]schemaField, error) {
	queue := []jsonV2QueueEntry{{t, nil, true}}
	seen := map[reflect.Type]struct{}{t: {}}
	var all []jsonV2Candidate
	for i := 0; i < len(queue); i++ {
		e := queue[i]
		for sf := range e.typ.Fields() {
			tag, _ := sf.Tag.Lookup("json")
			if tag == "-" || (!sf.IsExported() && !sf.Anonymous) {
				continue
			}
			name, opts := parseJSONTag(tag)
			index := append(slices.Clone(e.index), sf.Index...)
			if slices.Contains(opts, "embed") || (sf.Anonymous && name == "") {
				base := sf.Type
				if base.Kind() == reflect.Pointer && base.Name() == "" {
					base = base.Elem()
				}
				if base.Kind() != reflect.Struct {
					return nil, fmt.Errorf("%s.%s: embedded %s holds unknown members; storage schemas support only embedded structs", e.typ, sf.Name, base)
				}
				if base != sf.Type && !sf.IsExported() {
					return nil, fmt.Errorf("%s.%s: encoding/json/v2 cannot allocate an unexported embedded pointer to read its fields; embed it by value or export it", e.typ, sf.Name)
				}
				if e.visit {
					_, ok := seen[base]
					queue = append(queue, jsonV2QueueEntry{base, index, !ok})
				}
				seen[base] = struct{}{}
				continue
			}
			if slices.Contains(opts, "string") {
				return nil, fmt.Errorf("%s.%s: json option string is not supported; use an explicit string wire field", e.typ, sf.Name)
			}
			f := jsonV2Candidate{schemaField{field: sf, owner: e.typ, name: name, optional: true, nullable: true}, index, name != ""}
			if f.name == "" {
				f.name = sf.Name
			}
			all = append(all, f)
		}
	}
	slices.SortStableFunc(all, func(a, b jsonV2Candidate) int {
		return cmp.Or(strings.Compare(a.name, b.name), cmp.Compare(len(a.index), len(b.index)), compareBool(b.tagged, a.tagged))
	})
	var out []jsonV2Candidate
	for len(all) != 0 {
		n := 1
		for n < len(all) && all[n].name == all[0].name {
			n++
		}
		if n == 1 || len(all[0].index) != len(all[1].index) || all[0].tagged != all[1].tagged {
			out = append(out, all[0])
		}
		all = all[n:]
	}
	slices.SortFunc(out, func(a, b jsonV2Candidate) int { return slices.Compare(a.index, b.index) })
	fields := make([]schemaField, len(out))
	for i := range out {
		fields[i] = out[i].schemaField
	}
	return fields, nil
}

// jsonV2QueueEntry is a struct that [jsonV2Fields] visits: the root or an
// embedded struct at index, whose own embedded structs it visits only if
// visit is set.
type jsonV2QueueEntry struct {
	typ   reflect.Type
	index []int
	visit bool
}

// jsonV2Candidate is a field that [jsonV2Fields] keeps unless another field
// of its name dominates it.
type jsonV2Candidate struct {
	schemaField

	index  []int
	tagged bool // The tag names the field.
}

// compareBool orders false before true.
func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	default:
		return -1
	}
}

// tomlFields returns the fields that go-toml/v2 decodes into struct t, as
// described by [apispec.TOML], in the order its decoder registers them.
func tomlFields(t reflect.Type) []schemaField {
	var out []schemaField
	names := map[string]struct{}{}
	active := map[reflect.Type]struct{}{}
	var add func(reflect.Type)
	add = func(owner reflect.Type) {
		if _, ok := active[owner]; ok {
			return
		}
		active[owner] = struct{}{}
		defer delete(active, owner)
		var embedded []reflect.Type
		for f := range owner.Fields() {
			tag, tagged := f.Tag.Lookup("toml")
			if tagged && tag == "-" {
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			if f.Anonymous {
				base := f.Type
				if base.Kind() == reflect.Pointer {
					base = base.Elem()
				}
				if base.Kind() != reflect.Struct {
					continue
				}
				if name == "" {
					embedded = append(embedded, base)
					continue
				}
			} else if !f.IsExported() {
				continue
			}
			if name == "" {
				name = f.Name
			}
			if _, ok := names[name]; ok {
				continue
			}
			names[name] = struct{}{}
			out = append(out, schemaField{field: f, owner: owner, name: name, optional: true})
		}
		for _, base := range embedded {
			add(base)
		}
	}
	add(t)
	return out
}

// jsonSchemaDocument is a storage schema whose definitions are of type S.
type jsonSchemaDocument[S any] struct {
	Schema string       `json:"$schema"`
	Defs   map[string]S `json:"$defs"`
}
