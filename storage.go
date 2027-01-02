// Storage schema generation and comparison with the release in the previous Git tag.

package apisdkgen

import (
	"cmp"
	"encoding"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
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
func NewStorageSchema(path string, spec apispec.Storage) StorageSchema { //nolint:gocritic // Keep the value API during the storage schema migration.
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
//   - a field: removal; a changed type, such as the key type of a map or the
//     length of a byte array; no longer accepting null.
//
// The schema states what the reader accepts, as described by [apispec.JSON]
// and [apispec.TOML], so no field is required and adding a field never breaks.
// A pointer admits null even when its element's explicit schema does not, so
// turning that pointer into a value breaks. Descriptions, defaults, examples,
// and key order never count.
//
// Constraints do not count, as described by [API.Generate]. Go fails to decode
// some values outside new limits, such as a number beyond a sized integer, so
// tighten a type only when no stored value exceeds it.
//
// A file absent from the tag is unreleased and may change freely. Ship a
// breaking change as a new storage version: copy the directory of the
// released version, such as data/v1, to the next one, such as data/v2, and
// keep the released one for the readers of data written in it. For a schema in
// a directory named v<N>, an unreleased version fails when a lower released
// version is gone from the work tree, since that is a rename; remove a version
// only after a release ships its successor. [apispec.Storage.Cache] exempts
// data that readers discard on a version mismatch. [time.Time] is rejected in an
// unreleased version unless the tag holds a higher one: the schema then
// describes older data that predates [apidto.Time].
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
		return "", fmt.Errorf("storage schema %s: invalid storage specification: %w", s.path, err)
	}
	content, times, err := s.render()
	if err != nil {
		return "", fmt.Errorf("storage schema %s: %w", s.path, err)
	}
	base, err := findBaseline(filepath.Dir(s.path))
	if errors.Is(err, errNoWorkTree) {
		// Without a release to compare with, no rule about it applies.
		return content, nil
	}
	if err != nil {
		return "", err
	}
	old, err := base.surface(s.path, parseStorageSurface)
	if errors.Is(err, fs.ErrNotExist) {
		siblings, err := s.siblings(base)
		if err != nil {
			return "", err
		}
		if err := s.checkReplaced(base.tag, siblings); err != nil {
			return "", err
		}
		if slices.ContainsFunc(siblings, func(v storageSibling) bool { return v.newer }) {
			// The schema describes data older than a released version.
			return content, nil
		}
		return content, s.checkTimes(times, nil)
	}
	if err != nil {
		return "", err
	}
	if err := s.checkTimes(times, old); err != nil {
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
func (s *StorageSchema) render() (string, []timeUse, error) {
	types, specials, times, err := s.walkTypes()
	if err != nil {
		return "", nil, err
	}
	var pkgs []string
	for _, t := range types {
		pkgs = append(pkgs, t.PkgPath())
	}
	cfg := &apispec.Config[string]{SDKPackagePaths: pkgs, SpecialTypes: specials}
	docs, err := loadDocsInDir(filepath.Dir(s.path), cfg, types)
	if err != nil {
		return "", nil, fmt.Errorf("loading docs: %w", err)
	}
	docs.storage = s.spec.Format
	defs, err := docs.definitions(types)
	if err != nil {
		return "", nil, err
	}
	data, err := json.Marshal(&jsonSchemaDocument[*jsonSchema]{Schema: jsonSchemaDialect, Defs: defs}, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return "", nil, err
	}
	return string(data) + "\n", times, nil
}

// checkReplaced rejects an unreleased storage version that replaced a lower
// released one: the released version is in the tag but not in the work tree.
func (s *StorageSchema) checkReplaced(tag string, siblings []storageSibling) error {
	if s.spec.Cache {
		return nil
	}
	var gone []string
	for _, v := range siblings {
		if v.newer {
			continue
		}
		if _, err := os.Stat(v.path); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		gone = append(gone, v.path)
	}
	if len(gone) != 0 {
		return fmt.Errorf("storage schema %s: unreleased, while %s released in %s is gone; copy the released version instead of renaming it, and remove it only after a release ships its successor", s.path, strings.Join(gone, ", "), tag)
	}
	return nil
}

// storageSibling is another released version of a storage schema.
type storageSibling struct {
	path  string
	newer bool
}

// siblings lists the other versions of the schema that the tag holds, or none
// when its directory is not named v<N>.
func (s *StorageSchema) siblings(b *releaseBaseline) ([]storageSibling, error) {
	dir := filepath.Dir(s.path)
	cur, ok := storageVersion(filepath.Base(dir))
	if !ok {
		return nil, nil
	}
	parent, err := filepath.Rel(b.dir, filepath.Dir(dir))
	if err != nil {
		return nil, err
	}
	// Names are relative to b.dir; -z keeps them unquoted.
	out, err := b.git("ls-tree", "-z", "--name-only", b.tag, "--", filepath.ToSlash(parent)+"/")
	if err != nil {
		return nil, err
	}
	var found []storageSibling
	for name := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		v, ok := storageVersion(name[strings.LastIndexByte(name, '/')+1:])
		if !ok || v == cur {
			continue
		}
		released := name + "/" + filepath.Base(s.path)
		if entry, err := b.git("ls-tree", "-z", "--name-only", b.tag, "--", released); err != nil {
			return nil, err
		} else if len(entry) != 0 {
			found = append(found, storageSibling{path: filepath.Join(b.dir, filepath.FromSlash(released)), newer: v > cur})
		}
	}
	return found, nil
}

// storageVersion parses a storage version directory name, such as v2.
func storageVersion(name string) (int, bool) {
	digits, ok := strings.CutPrefix(name, "v")
	if !ok || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	v, err := strconv.Atoi(digits)
	return v, err == nil
}

// checkTimes rejects each use of time.Time that the released schema old,
// nil when unreleased, does not hold.
func (s *StorageSchema) checkTimes(times []timeUse, old *apiSurface) error {
	for _, u := range times {
		if old != nil {
			if def, ok := old.types[u.def]; ok {
				if _, ok := def.fields[u.field]; ok || u.field == "" {
					continue
				}
			}
		}
		return fmt.Errorf("storage schema %s: %s: time.Time is only for released storage versions; store apidto.Time", s.path, u)
	}
	return nil
}

// jsonBuiltins holds the schema of each type that encoding/json/v2 encodes
// natively despite its methods. It reads null into either natively, without
// calling their methods.
// json.RawMessage is an alias of jsontext.Value.
//
// time.Time remains for the storage versions released with it; apidto.Time
// replaces it.
var jsonBuiltins = []apispec.SpecialType{
	{Type: timeType, JSONSchema: `{"type":"string","format":"date-time"}`},
	{Type: reflect.TypeFor[jsontext.Value](), JSONSchema: `{}`},
}

// walkTypes returns each named type that the spec's format reads from its
// roots, the explicit schemas, and each use of time.Time. The explicit
// schemas are the SpecialTypes entries and, for JSON, the built-in schemas
// they do not replace. The walk stops at each explicit schema. Any other type
// whose custom codec the format would call, an interface, and an anonymous
// struct need one.
func (s *StorageSchema) walkTypes() ([]reflect.Type, []apispec.SpecialType, []timeUse, error) {
	spec := &s.spec
	specials := slices.Clone(spec.SpecialTypes)
	for _, m := range spec.Schemas {
		specials = append(specials, apispec.SpecialType{Type: m.Type, JSONSchema: m.JSONSchema})
	}
	if spec.Format == apispec.JSON {
		specials = withDefaults(specials, jsonBuiltins)
	}
	specials = slices.Concat(specials, apidtoTimeTypes)
	seen := map[reflect.Type]struct{}{}
	names := map[string]reflect.Type{}
	var order []reflect.Type
	var times []timeUse
	// at locates t: the definition and field that hold it.
	var walk func(t reflect.Type, at timeUse) error
	walk = func(t reflect.Type, at timeUse) error {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t == timeType && !slices.Contains(times, at) {
			times = append(times, at)
		}
		if _, ok := seen[t]; ok {
			return nil
		}
		seen[t] = struct{}{}
		if t.Name() != "" && t.PkgPath() != "" {
			at = timeUse{def: typeName(t)}
		}
		if t == durationType {
			return errors.New("time.Duration has no storage form; store apidto.Duration")
		}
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
			for i := range fields {
				f := &fields[i]
				if err := walk(f.field.Type, timeUse{def: typeName(t), field: f.name}); err != nil {
					return fmt.Errorf("%s.%s: %w", typeName(t), f.field.Name, err)
				}
			}
		case reflect.Array, reflect.Slice:
			if err := walk(t.Elem(), at); err != nil {
				return err
			}
		case reflect.Map:
			if err := checkMapKey(t); err != nil {
				return err
			}
			if err := walk(t.Key(), at); err != nil {
				return err
			}
			if err := walk(t.Elem(), at); err != nil {
				return err
			}
		default:
			// Scalars hold no other type.
		}
		if t.Name() != "" && t.PkgPath() != "" {
			if prior, ok := names[typeName(t)]; ok {
				return fmt.Errorf("type name %q is shared by %s and %s", typeName(t), prior, t)
			}
			names[typeName(t)] = t
			order = append(order, t)
		}
		return nil
	}
	for i, t := range spec.Types {
		if hasSpecial(specials, t) {
			return nil, nil, nil, fmt.Errorf("types[%d]: %s has its own schema; list the types that hold it", i, t)
		}
		if err := walk(t, timeUse{}); err != nil {
			return nil, nil, nil, err
		}
	}
	return order, specials, times, nil
}

// timeUse locates a time.Time in a storage schema: a definition and, when
// the definition is a struct, the JSON name of its field holding it.
type timeUse struct {
	def, field string
}

func (u timeUse) String() string {
	if u.field == "" {
		return u.def
	}
	return u.def + "." + u.field
}

var (
	// timeType is the type that SDKs reject for apidto.Time.
	timeType = reflect.TypeFor[time.Time]()
	// durationType is the type that storage rejects for apidto.Duration:
	// encoding/json/v2 cannot encode it without a format option, and TOML
	// would store nanoseconds.
	durationType = reflect.TypeFor[time.Duration]()
)

// hasSpecial reports whether specials holds an entry for t.
func hasSpecial(specials []apispec.SpecialType, t reflect.Type) bool {
	return slices.ContainsFunc(specials, func(e apispec.SpecialType) bool { return e.Type == t })
}

// customCodec reports whether format encodes or decodes t, or a pointer to t,
// with its own methods: for JSON, the methods that encoding/json/v2 calls;
// go-toml/v2 calls only text codecs by default.
func customCodec(format apispec.Format, t reflect.Type) bool {
	if format == apispec.JSON {
		return jsonMarshals(t) || implementsAny(t, reflect.TypeFor[encoding.TextUnmarshaler](), reflect.TypeFor[json.Unmarshaler](), reflect.TypeFor[json.UnmarshalerFrom]())
	}
	return implementsAny(t, reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]())
}

// jsonMarshals reports whether encoding/json/v2 encodes t, or a pointer to t,
// with its own methods.
func jsonMarshals(t reflect.Type) bool {
	return implementsAny(t, reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextAppender](), reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.MarshalerTo]())
}

// implementsAny reports whether t or a pointer to t implements one of ifaces.
func implementsAny(t reflect.Type, ifaces ...reflect.Type) bool {
	return slices.ContainsFunc(ifaces, func(i reflect.Type) bool { return t.Implements(i) || reflect.PointerTo(t).Implements(i) })
}

// decodesOwnNull reports whether t is the exception to the null rule of
// [apispec.JSON]: a value whose UnmarshalJSON or UnmarshalJSONFrom method, on
// t or *t, receives the null. A built-in is decoded natively instead.
func decodesOwnNull(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return !hasSpecial(jsonBuiltins, t) && (p.Implements(reflect.TypeFor[json.Unmarshaler]()) || p.Implements(reflect.TypeFor[json.UnmarshalerFrom]()))
}

// storageFields returns the fields of struct t that format reads.
func storageFields(format apispec.Format, t reflect.Type) ([]schemaField, error) {
	if format == apispec.TOML {
		return tomlFields(t), nil
	}
	fields, err := jsonFields(t)
	if err != nil {
		return nil, err
	}
	out := make([]schemaField, len(fields))
	for i := range fields {
		f := &fields[i]
		out[i] = schemaField{jsonField: *f, optional: true, nullable: true}
	}
	return out, nil
}

// jsonField is a struct field that encoding/json/v2 reads and writes.
type jsonField struct {
	field     reflect.StructField
	owner     reflect.Type // The struct that declares the field.
	index     []int        // The path from the searched struct, for reflect.Type.FieldByIndex.
	name      string       // The JSON object member name.
	omitEmpty bool
	omitZero  bool
}

// queryOptional reports whether a client may leave f out of a query string:
// f is a pointer or has the omitempty or omitzero option.
func (f *jsonField) queryOptional() bool {
	return f.field.Type.Kind() == reflect.Pointer || f.omitEmpty || f.omitZero
}

// jsonFields returns the fields that encoding/json/v2 reads and writes for
// struct t, as described by [apispec.JSON]: a breadth-first search through
// embedded structs, where an embedded struct already seen contributes its own
// fields but not those it embeds. It rejects what encoding/json/v2 rejects
// and the options that change a field's encoding.
func jsonFields(t reflect.Type) ([]jsonField, error) {
	queue := []jsonFieldQueueEntry{{t, nil, true}}
	seen := map[reflect.Type]struct{}{t: {}}
	var all []jsonFieldCandidate
	for i := 0; i < len(queue); i++ {
		e := queue[i]
		names := map[string]string{}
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
					return nil, fmt.Errorf("%s.%s: embedded %s holds unknown members; embed only structs", e.typ, sf.Name, base)
				}
				if base != sf.Type && !sf.IsExported() {
					return nil, fmt.Errorf("%s.%s: encoding/json/v2 cannot allocate an unexported embedded pointer to read its fields; embed it by value or export it", e.typ, sf.Name)
				}
				if e.visit {
					_, ok := seen[base]
					queue = append(queue, jsonFieldQueueEntry{base, index, !ok})
				}
				seen[base] = struct{}{}
				continue
			}
			for _, o := range opts {
				if o == "string" || strings.HasPrefix(o, "format:") {
					return nil, fmt.Errorf("%s.%s: json option %s is not supported; use an explicit wire field or a SpecialTypes entry", e.typ, sf.Name, o)
				}
			}
			f := jsonFieldCandidate{jsonField{field: sf, owner: e.typ, index: index, name: cmp.Or(name, sf.Name), omitEmpty: slices.Contains(opts, "omitempty"), omitZero: slices.Contains(opts, "omitzero")}, name != ""}
			if prior, ok := names[f.name]; ok {
				return nil, fmt.Errorf("%s: fields %s and %s share the JSON name %q", e.typ, prior, sf.Name, f.name)
			}
			names[f.name] = sf.Name
			all = append(all, f)
		}
	}
	slices.SortStableFunc(all, func(a, b jsonFieldCandidate) int {
		return cmp.Or(strings.Compare(a.name, b.name), cmp.Compare(len(a.index), len(b.index)), compareBool(b.tagged, a.tagged))
	})
	var out []jsonField
	for len(all) != 0 {
		n := 1
		for n < len(all) && all[n].name == all[0].name {
			n++
		}
		if n == 1 || len(all[0].index) != len(all[1].index) || all[0].tagged != all[1].tagged {
			out = append(out, all[0].jsonField)
		}
		all = all[n:]
	}
	slices.SortFunc(out, func(a, b jsonField) int { return slices.Compare(a.index, b.index) })
	return out, nil
}

// jsonFieldQueueEntry is a struct that [jsonFields] visits: the root or an
// embedded struct at index, whose own embedded structs it visits only if
// visit is set.
type jsonFieldQueueEntry struct {
	typ   reflect.Type
	index []int
	visit bool
}

// jsonFieldCandidate is a field that [jsonFields] keeps unless another field
// of its name dominates it.
type jsonFieldCandidate struct {
	jsonField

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
