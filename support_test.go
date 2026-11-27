// Tests for string constant evaluation while loading Go source documentation.

package apisdkgen

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/maruel/apisdkgen/apispec"
)

func TestLoadDocsInDir(t *testing.T) {
	t.Parallel()
	cfg := apispec.Config[string]{
		SDKPackagePaths: map[string]struct{}{reflect.TypeFor[State]().PkgPath(): {}},
		ExtraSeeds:      []reflect.Type{reflect.TypeFor[State]()},
	}
	load := func(t *testing.T, source string) (*docRegistry[string], error) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "types.go"), []byte("package fixture\n"+source+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return loadDocsInDir(dir, &cfg)
	}
	const state = "type State string\n"
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			source string
			want   []aliasConstant
		}{
			{"mixed and nested builtins", state + `const (prefix = min("middle", "first"); StateFirst = min("last", (State)(prefix)); StateLast = max("last", min(StateFirst, State("middle"))))`, []aliasConstant{{name: "StateFirst", value: "first"}, {name: "StateLast", value: "last"}}},
			{"variadic builtin type retention", state + `const StateFirst = min("z", State("m"), "a")`, []aliasConstant{{name: "StateFirst", value: "a"}}},
			{"unrelated builtin results", state + `const (StateFirst State = "first"; IsFirst = min(StateFirst, State("last")) == "first"; Length = len(StateFirst); Small = min(1, 2); Sum = real(complex(1, 2)) + imag(complex(3, 4)))`, []aliasConstant{{name: "StateFirst", value: "first"}}},
			{"parenthesized declaration and type", "type State (string)\n" + `const StateFirst (State) = "first"`, []aliasConstant{{name: "StateFirst", value: "first"}}},
			{"unrelated boolean comparison", state + `const (StateFirst State = "first"; IsFirst = StateFirst == "first"; IsLater = StateFirst > "a")`, []aliasConstant{{name: "StateFirst", value: "first"}}},
			{"typed and inherited", state + `const (StateFirst State = "first"; StateAgain; Other = "untyped"; OtherAgain)`, []aliasConstant{{name: "StateFirst", value: "first"}, {name: "StateAgain", value: "first"}}},
			{"multiple values", state + `const (StateFirst, StateSecond State = "first", "second"; StateThird, StateFourth)`, []aliasConstant{{name: "StateFirst", value: "first"}, {name: "StateSecond", value: "second"}, {name: "StateThird", value: "first"}, {name: "StateFourth", value: "second"}}},
			{"inferred references and expressions", state + `const (StateFirst = State("first"); StateAgain = StateFirst; StateLast = StatePrefix + State("last"); StatePrefix = State("prefix-"))`, []aliasConstant{{name: "StateFirst", value: "first"}, {name: "StateAgain", value: "first"}, {name: "StateLast", value: "prefix-last"}, {name: "StatePrefix", value: "prefix-"}}},
			{"string helper and parenthesized conversion", state + `const (prefix string = "prefix-"; StateFirst = (State(prefix + "first")); Other = string(StateFirst))`, []aliasConstant{{name: "StateFirst", value: "prefix-first"}}},
			{"block reset and unrelated numeric constants", state + `const StateFirst State = "first"; const Other = 42; const OtherText = "untyped"`, []aliasConstant{{name: "StateFirst", value: "first"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				docs, err := load(t, tc.source)
				if err != nil {
					t.Fatal(err)
				}
				if diff := cmp.Diff(tc.want, docs.aliases[0].constants, cmp.AllowUnexported(aliasConstant{})); diff != "" {
					t.Fatalf("constants (-want +got):\n%s", diff)
				}
			})
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, source, want string }{
			{"inferred builtin imported argument", `const StateFirst = min(State("first"), external.Value)`, "string constant StateFirst: unsupported expression *ast.SelectorExpr"},
			{"inferred builtin numeric conversion", `const StateFirst = max(State("first"), State(65))`, "string constant StateFirst: unsupported expression *ast.BasicLit"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if _, err := load(t, state+tc.source); err == nil || err.Error() != tc.want {
					t.Fatalf("loadDocsInDir() = %v; want %q", err, tc.want)
				}
			})
		}
	})
}
