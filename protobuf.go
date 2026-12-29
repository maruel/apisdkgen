// Protobuf field validation, wire metadata and SDK response graph selection.

package apisdkgen

import (
	"encoding"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/maruel/protobuf"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/maruel/apisdkgen/apispec"
)

// protobufProperty describes the proto3 declaration of one JSON property.
type protobufProperty struct {
	Number int    `json:"x-protobuf-number,omitzero"`
	Name   string `json:"x-protobuf-name,omitempty"`
	Type   string `json:"x-protobuf-type,omitempty"`
	Label  string `json:"x-protobuf-label,omitempty"`
}

// protobufMessage pairs wire numbers with the SDK's JSON property names.
type protobufMessage struct {
	Type   reflect.Type
	Fields []protobufField
}

type protobufField struct {
	GoName   string
	Number   int
	Name     string
	Type     reflect.Type
	Kind     protoreflect.Kind
	Repeated bool
	OmitZero bool

	stringZero *string // Text of Go zero for an opted-in string scalar.
}

func (p *protobufField) configure[C ~string](cfg *apispec.Config[C], field *jsonField, f *protobuf.FieldDescription) error {
	sf := &field.field
	t := sf.Type
	if f.Repeated {
		t = t.Elem()
		if t.Kind() == reflect.Pointer {
			return fmt.Errorf("%s: repeated protobuf elements cannot be null", sf.Name)
		}
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if textScalar(t) && !hasSpecial(cfg.SpecialTypes, t) && !hasSpecial(cfg.SpecialTypes, sf.Type) {
		// A named string also has StringKind without a tag, but the
		// encoder would then bypass the text codec.
		if !slices.Contains(strings.Split(sf.Tag.Get("protobuf"), ","), "text") {
			return fmt.Errorf("%s: %s requires the protobuf text tag option", sf.Name, t)
		}
		zero, err := sdkStringZero(t)
		if err != nil {
			return err
		}
		v := reflect.New(t)
		if sf.Type.Kind() == reflect.Pointer {
			// JSON must keep a present pointer to zero, as protobuf does.
			z, ok := reflect.TypeAssert[interface{ IsZero() bool }](v)
			if field.omitZero && ok && z.IsZero() || field.omitEmpty && zero == "" {
				return fmt.Errorf("%s: JSON would omit a present pointer to zero", sf.Name)
			}
		}
		u, _ := reflect.TypeAssert[encoding.TextUnmarshaler](v)
		if err := u.UnmarshalText([]byte{}); err != nil || !v.Elem().IsZero() {
			return fmt.Errorf("%s: %s must decode empty protobuf text to Go zero", sf.Name, t)
		}
		p.stringZero = &zero
		return nil
	}
	// Narrow and platform-sized integers cannot decode the full range
	// of their declared protobuf types.
	if slices.Contains([]reflect.Kind{reflect.Int, reflect.Int8, reflect.Int16, reflect.Uint, reflect.Uint8, reflect.Uint16}, t.Kind()) {
		return fmt.Errorf("%s: %s needs a fixed-width 32-bit or 64-bit integer for protobuf", sf.Name, t)
	}
	// Time and Duration have built-in mappings. A custom mapping for a
	// pointer or slice containing either would override its JSON shape.
	builtin := t == apidtoTimeType || t == apidtoDurationType
	if sf.Type != t && lookupSpecial(cfg, sf.Type) != nil || !builtin && lookupSpecial(cfg, t) != nil {
		return fmt.Errorf("%s: unsupported protobuf mapping for %s", sf.Name, sf.Type)
	}
	if builtin && f.ImportedName == "" {
		return fmt.Errorf("%s: %s requires the protobuf message tag option", sf.Name, t)
	}
	return nil
}

func (f *protobufField) isTime() bool {
	return slices.Contains(protobufTimeTypes, f.Type)
}

func (f *protobufField) kotlinProtobufScalar() (zero, read string) {
	if f.stringZero != nil {
		zero = nativeStringLiteral(*f.stringZero, Kotlin)
		return zero, "reader.readString(wire).ifEmpty { " + zero + " }"
	}
	switch f.Type {
	case reflect.TypeFor[float64]():
		return "0.0", "reader.readDouble(wire)"
	case reflect.TypeFor[int64]():
		return "0L", "reader.readInt64(wire)"
	case reflect.TypeFor[uint64]():
		return "0L", "reader.readCounter(wire)"
	default:
		return `""`, "reader.readString(wire)"
	}
}

func (f *protobufField) swiftProtobufValue(field string) (typ, zero string, wire int, read string) {
	kind := f.Type.Kind()
	switch {
	case f.stringZero != nil:
		zero = nativeStringLiteral(*f.stringZero, Swift)
		read = "try reader.optionalString() ?? " + zero
		switch {
		case f.Repeated:
			return "[String]", "[]", 2, field + ".append(" + read + ")"
		case kind == reflect.Pointer:
			return "String?", "nil", 2, field + " = " + read
		default:
			return "String", zero, 2, field + " = " + read
		}
	case f.Repeated:
		name := typeName(f.Type.Elem())
		return "[" + name + "]", "[]", 2, field + ".append(try " + name + ".decodeProtobuf(reader.bytes()))"
	case kind == reflect.Int64:
		return "Int", "0", 0, field + " = try reader.integer(signed: true)"
	case kind == reflect.Uint64:
		return "Int", "0", 0, field + " = try reader.integer()"
	case kind == reflect.Float64:
		return "Double", "0", 1, field + " = try reader.double()"
	case f.OmitZero:
		return "String?", "nil", 2, field + " = try reader.optionalString()"
	default:
		return "String", `""`, 2, field + " = try reader.string()"
	}
}

// protobufTimeTypes share the seconds and nanoseconds decoder.
//
// Immutable.
var protobufTimeTypes = []reflect.Type{apidtoTimeType, apidtoDurationType}

func protobufHasField(messages []protobufMessage, types ...reflect.Type) bool {
	for i := range messages {
		for j := range messages[i].Fields {
			if slices.Contains(types, messages[i].Fields[j].Type) {
				return true
			}
		}
	}
	return false
}

// protobufResponseMessages selects the graphs that all three SDKs can
// decode. Schema-only roots need no client code.
func protobufResponseMessages(routes []apispec.Route, messages map[reflect.Type]protobufMessage) ([]protobufMessage, error) {
	var out []protobufMessage
	seen := map[reflect.Type]sdkVisitState{}
	var visit func(reflect.Type) error
	visit = func(t reflect.Type) error {
		switch seen[t] {
		case sdkVisitActive:
			return fmt.Errorf("recursive protobuf response %s", t)
		case sdkVisitComplete:
			return nil
		}
		seen[t] = sdkVisitActive
		msg := messages[t]
		for _, f := range msg.Fields {
			switch {
			case f.Type == reflect.TypeFor[string](), f.stringZero != nil && (!f.OmitZero || f.Type.Kind() == reflect.Pointer):
			case f.stringZero != nil:
				return fmt.Errorf("%s.%s: use a pointer with omitempty to preserve string scalar presence in protobuf responses", t, f.Name)
			case f.OmitZero:
				return fmt.Errorf("%s.%s: only string fields support omission in protobuf responses", t, f.Name)
			case f.Type == reflect.TypeFor[int64]() && f.Kind == protoreflect.Int64Kind:
			case f.isTime(), f.Type == reflect.TypeFor[uint64](), f.Type == reflect.TypeFor[float64]():
			case f.Repeated && messages[f.Type.Elem()].Type != nil:
				if err := visit(f.Type.Elem()); err != nil {
					return err
				}
			default:
				return fmt.Errorf("%s.%s: unsupported protobuf response field type %s", t, f.Name, f.Type)
			}
		}
		out = append(out, msg)
		seen[t] = sdkVisitComplete
		return nil
	}
	for i := range routes {
		if r := &routes[i]; r.ProtobufResponse {
			if err := visit(r.Resp); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
