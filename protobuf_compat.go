// Released-schema compatibility checks for the protobuf metadata in OpenAPI.

package apisdkgen

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type protobufSurface struct {
	pkg      string
	messages map[string]*protobufMessageSurface
}

func (s *protobufSurface) checkCompatibility(cur *protobufSurface) error {
	if s.pkg == "" {
		return nil
	}
	if cur.pkg == "" {
		return fmt.Errorf("cannot remove released protobuf package %q", s.pkg)
	}
	if s.pkg != cur.pkg {
		return fmt.Errorf("protobuf package changed from %q to %q", s.pkg, cur.pkg)
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(s.messages)) {
		cm := cur.messages[name]
		if cm == nil {
			errs = append(errs, fmt.Errorf("protobuf message %s was removed", name))
			continue
		}
		if err := s.messages[name].checkCompatibility(s.pkg, name, cm); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

type protobufMessageSurface struct {
	fields   map[string]protobufProperty
	reserved []int
}

func (m *protobufMessageSurface) checkCompatibility(pkg, name string, cur *protobufMessageSurface) error {
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(m.fields)) {
		old := m.fields[key]
		next, ok := cur.fields[key]
		field := pkg + "." + name + "." + key
		switch {
		case !ok:
			if !slices.Contains(cur.reserved, old.Number) {
				errs = append(errs, fmt.Errorf("protobuf field %s was removed without reserving number %d", field, old.Number))
			}
		case old.Number != next.Number:
			errs = append(errs, fmt.Errorf("protobuf field %s changed number from %d to %d", field, old.Number, next.Number))
		case old.Type != next.Type || old.Label != next.Label:
			errs = append(errs, fmt.Errorf("protobuf field %s changed type, cardinality, or presence", field))
		}
	}
	for _, n := range m.reserved {
		if !slices.Contains(cur.reserved, n) {
			errs = append(errs, fmt.Errorf("protobuf message %s no longer reserves number %d", name, n))
		}
	}
	return errors.Join(errs...)
}

// parseProtobufSurface reads only components that declare a protobuf message.
// The protobuf names in the extensions identify the contract independently of
// the JSON schema names and properties.
func parseProtobufSurface(pkg string, schemas map[string]any) (protobufSurface, error) {
	if pkg != "" && !protoreflect.FullName(pkg).IsValid() {
		return protobufSurface{}, fmt.Errorf("invalid x-protobuf-package %q", pkg)
	}
	s := protobufSurface{pkg: pkg, messages: make(map[string]*protobufMessageSurface)}
	for _, name := range slices.Sorted(maps.Keys(schemas)) {
		def, _ := schemas[name].(map[string]any)
		raw, ok := def["x-protobuf-message"]
		if !ok {
			continue
		}
		msg, ok := raw.(string)
		if !ok || !protoreflect.Name(msg).IsValid() {
			return protobufSurface{}, fmt.Errorf("schema %s has an invalid x-protobuf-message", name)
		}
		if pkg == "" {
			return protobufSurface{}, fmt.Errorf("protobuf message %s requires x-protobuf-package", msg)
		}
		if s.messages[msg] != nil {
			return protobufSurface{}, fmt.Errorf("duplicate protobuf message %s", msg)
		}
		m, err := parseProtobufMessage(def)
		if err != nil {
			return protobufSurface{}, fmt.Errorf("protobuf message %s: %w", msg, err)
		}
		s.messages[msg] = m
	}
	return s, nil
}

func parseProtobufMessage(def map[string]any) (*protobufMessageSurface, error) {
	props, ok := def["properties"].(map[string]any)
	if !ok && def["properties"] != nil {
		return nil, errors.New("invalid protobuf properties")
	}
	m := &protobufMessageSurface{fields: make(map[string]protobufProperty, len(props))}
	if raw, ok := def["x-protobuf-reserved"]; ok {
		nums, ok := raw.([]any)
		if !ok {
			return nil, errors.New("invalid x-protobuf-reserved")
		}
		for _, v := range nums {
			n := protobufNumber(v)
			if n == 0 {
				return nil, fmt.Errorf("invalid reserved number %v", v)
			}
			m.reserved = append(m.reserved, n)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(props)) {
		prop, _ := props[key].(map[string]any)
		var f protobufProperty
		f.Number = protobufNumber(prop["x-protobuf-number"])
		f.Name, _ = prop["x-protobuf-name"].(string)
		f.Type, _ = prop["x-protobuf-type"].(string)
		if raw, ok := prop["x-protobuf-label"]; ok {
			f.Label, _ = raw.(string)
			if f.Label != "repeated" && f.Label != "optional" {
				return nil, fmt.Errorf("property %s has invalid x-protobuf-label", key)
			}
		}
		if f.Name == "" || f.Type == "" || f.Number <= 0 {
			return nil, fmt.Errorf("property %s has incomplete protobuf metadata", key)
		}
		if _, ok := m.fields[f.Name]; ok {
			return nil, fmt.Errorf("duplicate protobuf field %s", f.Name)
		}
		m.fields[f.Name] = f
	}
	return m, nil
}

// protobufNumber returns zero for an invalid number in decoded JSON.
func protobufNumber(v any) int {
	n, _ := v.(float64)
	if n < 1 || n > float64(protowire.MaxValidNumber) || n != float64(int(n)) {
		return 0
	}
	return int(n)
}
