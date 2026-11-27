// Storage schema generation and comparison with the release in the previous Git tag.

package apisdkgen

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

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
//     map, and the whole JSONSchema of a SpecialTypes entry; no longer
//     accepting null.
//
// The schema states what the reader accepts. Both readers decode an absent
// key as its zero value, so no field is required and adding a field never
// breaks. encoding/json reads null into a field, element, or map value as nil
// or a no-op, so each admits null, except a non-interface value with a
// SpecialTypes entry: its UnmarshalJSON receives the null, so its explicit
// schema applies verbatim. A pointer to such a type, or an interface with an
// entry, admits null, since encoding/json sets it to nil without that call.
// Turning that pointer into a value therefore breaks. TOML has no null. Descriptions, defaults, examples, and key order
// never count.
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

// render emits the definitions with the SDK's Go type mapping. Every reached
// package counts as an SDK package, so every named type gets a definition.
func (s *StorageSchema) render() (string, error) {
	cfg := &apispec.Config[string]{SDKPackagePaths: storagePackages(s.spec.Types), SpecialTypes: s.spec.SpecialTypes}
	types, err := walkStorageTypes(cfg, s.spec.Format, s.spec.Types)
	if err != nil {
		return "", err
	}
	docs, err := loadDocsInDir(filepath.Dir(s.path), cfg, types)
	if err != nil {
		return "", fmt.Errorf("loading docs: %w", err)
	}
	docs.storage = s.spec.Format
	defs, err := schemaDefinitions(docs, types)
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

// storagePackages returns the package of every named type reachable from
// roots through any struct field, element, or key. It is a superset of the
// packages whose types a storage schema defines; only reached types are emitted.
func storagePackages(roots []reflect.Type) map[string]struct{} {
	pkgs := map[string]struct{}{}
	seen := map[reflect.Type]struct{}{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		if _, ok := seen[t]; ok {
			return
		}
		seen[t] = struct{}{}
		if t.PkgPath() != "" {
			pkgs[t.PkgPath()] = struct{}{}
		}
		switch t.Kind() {
		case reflect.Array, reflect.Pointer, reflect.Slice:
			walk(t.Elem())
		case reflect.Map:
			walk(t.Key())
			walk(t.Elem())
		case reflect.Struct:
			for f := range t.Fields() {
				walk(f.Type)
			}
		default:
			// Other kinds hold no other type.
		}
	}
	for _, t := range roots {
		walk(t)
	}
	return pkgs
}

// walkStorageTypes returns each named type that format reads from roots,
// stopping at SpecialTypes entries. A type whose custom codec format would
// call, an interface, and an anonymous struct need an entry instead.
func walkStorageTypes(cfg *apispec.Config[string], format apispec.Format, roots []reflect.Type) ([]reflect.Type, error) {
	seen := map[reflect.Type]struct{}{}
	names := map[string]reflect.Type{}
	var order []reflect.Type
	var walk func(reflect.Type) error
	walk = func(t reflect.Type) error {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if _, ok := seen[t]; ok || lookupSpecial(cfg, t) != nil {
			return nil
		}
		seen[t] = struct{}{}
		if customCodec(format, t) {
			return fmt.Errorf("%s has a custom marshaler or unmarshaler; give it a JSONSchema in SpecialTypes", t)
		}
		if format == apispec.TOML && t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return fmt.Errorf("byte slice %s has no TOML form; give it a JSONSchema in SpecialTypes", t)
		}
		switch t.Kind() {
		case reflect.Interface:
			return fmt.Errorf("interface type %s needs a JSONSchema in SpecialTypes", t)
		case reflect.Struct:
			if t.Name() == "" {
				return fmt.Errorf("anonymous struct %s needs a named type or a JSONSchema in SpecialTypes", t)
			}
			fields, err := schemaFields(cfg, format, t)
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
	for _, t := range roots {
		if err := walk(t); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// customCodec reports whether format encodes or decodes t, or a pointer to t,
// with its own methods. go-toml/v2 calls only text codecs by default.
func customCodec(format apispec.Format, t reflect.Type) bool {
	codecs := []reflect.Type{reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]()}
	if format == apispec.JSON {
		codecs = append(codecs, reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.Unmarshaler]())
	}
	return slices.ContainsFunc(codecs, func(c reflect.Type) bool { return t.Implements(c) || reflect.PointerTo(t).Implements(c) })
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
