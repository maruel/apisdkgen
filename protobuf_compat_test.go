// Tests for released protobuf compatibility from OpenAPI components.

package apisdkgen

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

const protobufTestPackage = "stats.v1"

func TestProtobufSurface(t *testing.T) {
	t.Parallel()
	t.Run("checkCompatibility", func(t *testing.T) {
		t.Parallel()
		const old = `{
		"Item": {
			"x-protobuf-message": "Item",
			"x-protobuf-reserved": [5, 8],
			"properties": {
				"value": {"x-protobuf-name": "x", "x-protobuf-number": 1, "x-protobuf-type": "int32"}
			}
		},
		"Other": {"type": "object"}
	}`
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name, current string
			}{
				{"add an empty message", strings.Replace(old, `"Other": {"type": "object"}`, `"Other": {"x-protobuf-message": "Other"}`, 1)},
				{"add a field", strings.Replace(old, `"value":`, `"extra": {"x-protobuf-name": "y", "x-protobuf-number": 9, "x-protobuf-type": "string"}, "value":`, 1)},
				{"remove and reserve a field", `{"Item": {"x-protobuf-message": "Item", "x-protobuf-reserved": [8, 1, 5]}}`},
				{"match protobuf names", strings.NewReplacer(`"Item":`, `"Payload":`, `"value":`, `"data":`).Replace(old)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					base := testProtobufSurface(t, protobufTestPackage, old)
					cur := testProtobufSurface(t, protobufTestPackage, tc.current)
					if err := base.checkCompatibility(&cur); err != nil {
						t.Fatal(err)
					}
				})
			}
			t.Run("add protobuf to a JSON release", func(t *testing.T) {
				t.Parallel()
				base := testProtobufSurface(t, "", `{"Item": {"type": "object"}}`)
				cur := testProtobufSurface(t, protobufTestPackage, old)
				if err := base.checkCompatibility(&cur); err != nil {
					t.Fatal(err)
				}
			})
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name, pkg, current, want string
			}{
				{"renumber a field", protobufTestPackage, strings.Replace(old, `"x-protobuf-number": 1`, `"x-protobuf-number": 2`, 1), "Item.x changed number from 1 to 2"},
				{"reuse a field number", protobufTestPackage, strings.Replace(old, `"x-protobuf-name": "x"`, `"x-protobuf-name": "y"`, 1), "Item.x was removed without reserving number 1"},
				{"remove a field", protobufTestPackage, `{"Item": {"x-protobuf-message": "Item", "x-protobuf-reserved": [5, 8]}}`, "Item.x was removed without reserving number 1"},
				{"change a scalar type", protobufTestPackage, strings.Replace(old, `"int32"`, `"uint32"`, 1), "Item.x changed type"},
				{"replace scalar with Timestamp", protobufTestPackage, strings.Replace(old, `"int32"`, `".google.protobuf.Timestamp"`, 1), "Item.x changed type"},
				{"change a field label", protobufTestPackage, strings.Replace(old, `"int32"`, `"int32", "x-protobuf-label": "optional"`, 1), "Item.x changed type"},
				{"drop a reserved number", protobufTestPackage, strings.Replace(old, `[5, 8]`, `[5]`, 1), "Item no longer reserves number 8"},
				{"change package", "stats.v2", old, "package changed from"},
				{"remove package", "", `{"Item": {"type": "object"}}`, "cannot remove"},
				{"remove message", protobufTestPackage, `{"Other": {"x-protobuf-message": "Other"}}`, "protobuf message Item was removed"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					base := testProtobufSurface(t, protobufTestPackage, old)
					cur := testProtobufSurface(t, tc.pkg, tc.current)
					if err := base.checkCompatibility(&cur); err == nil || !strings.Contains(err.Error(), tc.want) {
						t.Fatalf("checkCompatibility() = %v, want an error containing %q", err, tc.want)
					}
				})
			}
			t.Run("change the referenced message", func(t *testing.T) {
				t.Parallel()
				const components = `{
				"Item": {
					"x-protobuf-message": "Item",
					"properties": {
						"value": {"x-protobuf-name": "x", "x-protobuf-number": 1, "x-protobuf-type": ".stats.v1.First"}
					}
				},
				"First": {"x-protobuf-message": "First"},
				"Second": {"x-protobuf-message": "Second"}
			}`
				base := testProtobufSurface(t, protobufTestPackage, components)
				cur := testProtobufSurface(t, protobufTestPackage, strings.Replace(components, ".stats.v1.First", ".stats.v1.Second", 1))
				if err := base.checkCompatibility(&cur); err == nil || !strings.Contains(err.Error(), "Item.x changed type") {
					t.Fatalf("checkCompatibility() = %v, want a message type change", err)
				}
			})
			t.Run("replace Timestamp with Duration", func(t *testing.T) {
				t.Parallel()
				old := strings.Replace(old, `"int32"`, `".google.protobuf.Timestamp"`, 1)
				base := testProtobufSurface(t, protobufTestPackage, old)
				cur := testProtobufSurface(t, protobufTestPackage, strings.Replace(old, ".google.protobuf.Timestamp", ".google.protobuf.Duration", 1))
				if err := base.checkCompatibility(&cur); err == nil || !strings.Contains(err.Error(), "Item.x changed type") {
					t.Fatalf("checkCompatibility() = %v, want a message type change", err)
				}
			})
		})
	})
}

func TestParseProtobufSurface(t *testing.T) {
	t.Parallel()
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, pkg, components, want string
		}{
			{"invalid package", "stats..v1", `{}`, "invalid x-protobuf-package"},
			{"qualified component name", protobufTestPackage, `{"Item": {"x-protobuf-message": "stats.v1.Item"}}`, "invalid x-protobuf-message"},
			{"missing package", "", `{"Item": {"x-protobuf-message": "Item"}}`, "requires x-protobuf-package"},
			{"invalid message name", protobufTestPackage, `{"Item": {"x-protobuf-message": true}}`, "invalid x-protobuf-message"},
			{"duplicate message name", protobufTestPackage, `{"Item": {"x-protobuf-message": "Item"}, "Other": {"x-protobuf-message": "Item"}}`, "duplicate protobuf message Item"},
			{"fractional reservation", protobufTestPackage, `{"Item":{"x-protobuf-message":"Item","x-protobuf-reserved":[1.5]}}`, "invalid reserved number"},
			{"invalid label", protobufTestPackage, `{"Item":{"x-protobuf-message":"Item","properties":{"count":{"x-protobuf-number":1,"x-protobuf-name":"count","x-protobuf-type":"int64","x-protobuf-label":"required"}}}}`, "invalid x-protobuf-label"},
			{"missing number", protobufTestPackage, `{"Item": {"x-protobuf-message": "Item", "properties": {"value": {"x-protobuf-name": "x", "x-protobuf-type": "int32"}}}}`, "property value has incomplete protobuf metadata"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var defs map[string]any
				if err := json.Unmarshal([]byte(tc.components), &defs); err != nil {
					t.Fatal(err)
				}
				if _, err := parseProtobufSurface(tc.pkg, defs); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("parseProtobufSurface() = %v, want an error containing %q", err, tc.want)
				}
			})
		}
	})
}

func testProtobufSurface(t *testing.T, pkg, components string) protobufSurface {
	var defs map[string]any
	if err := json.Unmarshal([]byte(components), &defs); err != nil {
		t.Fatal(err)
	}
	s, err := parseProtobufSurface(pkg, defs)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
