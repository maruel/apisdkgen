// Generic typed SDK and API reference generator helpers.

package apisdkgen

import (
	_ "embed"
	"fmt"
	"go/ast"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var identifierRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var pathParamRe = regexp.MustCompile(`\{(\w+)\}`)

// swiftReservedWords is the set of Swift keywords that require backtick escaping
// when used as property names.
var swiftReservedWords = map[string]struct{}{
	"init": {}, "deinit": {}, "class": {}, "struct": {}, "enum": {},
	"extension": {}, "protocol": {}, "var": {}, "let": {}, "func": {},
	"return": {}, "if": {}, "else": {}, "switch": {}, "case": {},
	"default": {}, "for": {}, "in": {}, "while": {}, "repeat": {},
	"do": {}, "try": {}, "catch": {}, "throw": {}, "throws": {},
	"import": {}, "typealias": {}, "where": {}, "guard": {},
	"defer": {}, "break": {}, "continue": {}, "fallthrough": {},
	"as": {}, "is": {}, "nil": {}, "true": {}, "false": {},
	"self": {}, "Self": {}, "super": {}, "static": {}, "operator": {},
	"type": {},
}

// nativeStringLiteral quotes data for Kotlin and Swift source. They use
// different Unicode escapes, and Kotlin interpolates dollar signs.
func nativeStringLiteral(s string, lang Language) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\' || lang == Kotlin && r == '$':
			b.WriteByte('\\')
			b.WriteRune(r)
		case unicode.IsControl(r) || r == '\u2028' || r == '\u2029':
			if lang == Kotlin {
				fmt.Fprintf(&b, "\\u%04x", r)
			} else {
				fmt.Fprintf(&b, "\\u{%x}", r)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// apidtoErrorSource documents the apidto error format types.
//
//go:embed apidto/error.go
var apidtoErrorSource []byte

// String enum extraction supports literals, local references, parentheses,
// concatenation, string min/max, string/named-string conversions, and inherited const specs.
// Imported expressions and numeric conversions require a consumer-provided
// literal declaration instead of silently producing incomplete enum metadata.
type stringConstDecl struct {
	expr ast.Expr
	typ  ast.Expr
	doc  string
}

type stringConstValue struct {
	value    string
	typeName string
}

// mergeType preserves the named type carried by supported string operands.
func (v *stringConstValue) mergeType(other stringConstValue) error {
	if v.typeName != "" && other.typeName != "" && v.typeName != other.typeName {
		return fmt.Errorf("incompatible string types %s and %s", v.typeName, other.typeName)
	}
	if v.typeName == "" {
		v.typeName = other.typeName
	}
	return nil
}

// TODO: loadDocsInDir in docregistry.go builds this resolver as a literal and
// fills declarations through its own walk of the const declarations, so the
// resolver's setup lives apart from its methods and TestLoadDocsInDir tests
// constant resolution through the registry. Move the walk into a constructor
// here, such as newStringConstResolver(fset, files, aliases) returning the
// resolver and the declaration order, and test it in support_test.go.
type stringConstResolver struct {
	aliases      map[string]struct{}
	declarations map[string]stringConstDecl
	values       map[string]stringConstValue
	active       map[string]struct{}
}

func (r *stringConstResolver) constantType(name string, visiting map[string]struct{}) string {
	if _, ok := visiting[name]; ok {
		return ""
	}
	visiting[name] = struct{}{}
	defer delete(visiting, name)
	d, ok := r.declarations[name]
	if !ok {
		return ""
	}
	if d.typ != nil {
		if ident, ok := ast.Unparen(d.typ).(*ast.Ident); ok {
			if _, ok := r.aliases[ident.Name]; ok {
				return ident.Name
			}
		}
		return ""
	}
	return r.expressionType(d.expr, visiting)
}

// expressionType recognizes the operators and calls that can retain a named
// string result. Comparisons and other constant builtins have nonstring results.
func (r *stringConstResolver) expressionType(expr ast.Expr, visiting map[string]struct{}) string {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return r.constantType(e.Name, visiting)
	case *ast.BinaryExpr:
		// Concatenation retains a named string type; comparisons yield bool.
		if e.Op == token.ADD {
			if name := r.expressionType(e.X, visiting); name != "" {
				return name
			}
			return r.expressionType(e.Y, visiting)
		}
	case *ast.CallExpr:
		if ident, ok := ast.Unparen(e.Fun).(*ast.Ident); ok {
			if _, ok := r.aliases[ident.Name]; ok {
				return ident.Name
			}
			// min/max retain a named argument type, even when it is not first.
			// Other constant builtins return unnamed strings, bools, or numbers.
			if ident.Name == "min" || ident.Name == "max" {
				for _, arg := range e.Args {
					if name := r.expressionType(arg, visiting); name != "" {
						return name
					}
				}
			}
		}
	}
	return ""
}

func (r *stringConstResolver) resolve(name string) (stringConstValue, error) {
	if v, ok := r.values[name]; ok {
		return v, nil
	}
	if _, ok := r.active[name]; ok {
		return stringConstValue{}, fmt.Errorf("cyclic reference to %s", name)
	}
	d, ok := r.declarations[name]
	if !ok {
		return stringConstValue{}, fmt.Errorf("unknown reference %s", name)
	}
	r.active[name] = struct{}{}
	defer delete(r.active, name)
	v, err := r.expression(d.expr)
	if err != nil {
		return stringConstValue{}, err
	}
	if d.typ != nil {
		ident, ok := ast.Unparen(d.typ).(*ast.Ident)
		if !ok {
			return stringConstValue{}, fmt.Errorf("unsupported type expression %T", d.typ)
		}
		if _, ok := r.aliases[ident.Name]; !ok && ident.Name != "string" {
			return stringConstValue{}, fmt.Errorf("unsupported type %s", ident.Name)
		}
		if v.typeName != "" && v.typeName != ident.Name {
			return stringConstValue{}, fmt.Errorf("incompatible string types %s and %s", ident.Name, v.typeName)
		}
		v.typeName = ident.Name
		if v.typeName == "string" {
			v.typeName = ""
		}
	}
	r.values[name] = v
	return v, nil
}

func (r *stringConstResolver) expression(expr ast.Expr) (stringConstValue, error) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			v, err := strconv.Unquote(e.Value)
			return stringConstValue{value: v}, err
		}
	case *ast.Ident:
		return r.resolve(e.Name)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			a, err := r.expression(e.X)
			if err != nil {
				return stringConstValue{}, err
			}
			b, err := r.expression(e.Y)
			if err != nil {
				return stringConstValue{}, err
			}
			if err := a.mergeType(b); err != nil {
				return stringConstValue{}, err
			}
			a.value += b.value
			return a, nil
		}
	case *ast.CallExpr:
		if ident, ok := ast.Unparen(e.Fun).(*ast.Ident); ok {
			_, alias := r.aliases[ident.Name]
			if (alias || ident.Name == "string") && len(e.Args) == 1 {
				v, err := r.expression(e.Args[0])
				if alias {
					v.typeName = ident.Name
				} else {
					v.typeName = ""
				}
				return v, err
			}
			if !alias && (ident.Name == "min" || ident.Name == "max") && len(e.Args) > 0 {
				best, err := r.expression(e.Args[0])
				if err != nil {
					return stringConstValue{}, err
				}
				for _, arg := range e.Args[1:] {
					next, err := r.expression(arg)
					if err != nil {
						return stringConstValue{}, err
					}
					if err := best.mergeType(next); err != nil {
						return stringConstValue{}, err
					}
					if ident.Name == "min" {
						best.value = min(best.value, next.value)
					} else {
						best.value = max(best.value, next.value)
					}
				}
				return best, nil
			}
		}
	}
	return stringConstValue{}, fmt.Errorf("unsupported expression %T", expr)
}

// valueSpecDoc returns the documentation of vs, declared in gen: its doc
// comment, the declaration's when vs is its only spec, or its line comment.
func valueSpecDoc(gen *ast.GenDecl, vs *ast.ValueSpec) string {
	switch {
	case vs.Doc != nil:
		return commentDoc(vs.Doc)
	case gen.Doc != nil && len(gen.Specs) == 1:
		return commentDoc(gen.Doc)
	}
	return commentDoc(vs.Comment)
}

// commentDoc returns the text of a Go comment group for SDK documentation,
// with its Go doc links in plain form; see [plainDocLinks]. A nil group yields
// "".
func commentDoc(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	return plainDocLinks(strings.TrimSpace(cg.Text()))
}

// docLinkRe matches the bracketed target of a Go doc link: an optional *, an
// optional package path, and an exported name with an optional member.
var docLinkRe = regexp.MustCompile(`\[\*?((?:[a-z][a-z0-9_]*(?:/[A-Za-z0-9_.-]+)*\.)?[A-Z][A-Za-z0-9_]*(?:\.[A-Z][A-Za-z0-9_]*)?)\]`)

// plainDocLinks rewrites each Go doc link of doc, such as [*InputExtension] or
// [pkg.Type.Field], as a code span without the *, `InputExtension`. Go doc
// links name Go declarations, which SDK documentation renders as literal
// brackets or as links in another syntax: KDoc and Markdown reference links
// read [Name], TSDoc uses {@link Name}, and Swift uses double backticks. A code
// span reads the same in OpenAPI Markdown, KDoc, TSDoc, and Swift.
//
// Like go doc, it rewrites a link only when punctuation, a space, or the
// text's edge surrounds it, so map[string]Value and Box[T] stay. It keeps
// Markdown links, [Text](url) and [Text][ref], and text already in a code span.
func plainDocLinks(doc string) string {
	var b strings.Builder
	last := 0
	for _, m := range docLinkRe.FindAllStringSubmatchIndex(doc, -1) {
		if !docLinkBoundary(doc, m[0]-1, true) || !docLinkBoundary(doc, m[1], false) {
			continue
		}
		b.WriteString(doc[last:m[0]])
		b.WriteString("`" + doc[m[2]:m[3]] + "`")
		last = m[1]
	}
	if last == 0 {
		return doc
	}
	b.WriteString(doc[last:])
	return b.String()
}

// docLinkBoundary reports whether the rune that ends before i, or starts at
// i when !before, lets a link sit there: the text's edge, a space, or
// punctuation other than a backtick. After a link, (, [, and : mark Markdown
// links and link definitions instead.
func docLinkBoundary(doc string, i int, before bool) bool {
	var r rune
	if before {
		if i < 0 {
			return true
		}
		r, _ = utf8.DecodeLastRuneInString(doc[:i+1])
	} else {
		if i >= len(doc) {
			return true
		}
		r, _ = utf8.DecodeRuneInString(doc[i:])
		if strings.ContainsRune("([:", r) {
			return false
		}
	}
	return r != '`' && (unicode.IsSpace(r) || unicode.IsPunct(r))
}

// formatBlockDoc formats a doc string as a /** ... */ block comment with the given indent.
// Returns an empty string when doc is empty.
//
// It escapes "/*" as "/\*" and "*/" as "*\/": "*/" would end the comment, and
// Kotlin nests block comments, so "/*" would leave it unterminated. Both
// escapes render as the original text in KDoc and TSDoc Markdown.
func formatBlockDoc(doc, indent string) string {
	if doc == "" {
		return ""
	}
	// Escape openers first: escaping "*/" first turns "*/*" into "*\/*",
	// which still contains "/*".
	doc = strings.ReplaceAll(strings.ReplaceAll(doc, "/*", `/\*`), "*/", `*\/`)
	lines := strings.Split(doc, "\n")
	// Drop trailing empty lines.
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) == 1 {
		return indent + "/** " + lines[0] + " */\n"
	}
	var b strings.Builder
	b.WriteString(indent + "/**\n")
	for _, l := range lines {
		if l == "" {
			b.WriteString(indent + " *\n")
		} else {
			b.WriteString(indent + " * " + l + "\n")
		}
	}
	b.WriteString(indent + " */\n")
	return b.String()
}

// formatSwiftDoc formats a doc string as Swift triple-slash documentation comments.
// Returns an empty string when doc is empty.
func formatSwiftDoc(doc, indent string) string {
	if doc == "" {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(doc), "\n")
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	for _, l := range lines {
		if l == "" {
			b.WriteString(indent + "///\n")
		} else {
			b.WriteString(indent + "/// " + l + "\n")
		}
	}
	return b.String()
}

// aliasInfo describes a Go named-string type and its constant values,
// extracted from Go source files by loadDocs.
type aliasInfo struct {
	name      string          // e.g. "Harness"
	constants []aliasConstant // enum values
}

// shortName returns the const name with the type prefix stripped
// (e.g. "HarnessClaude" → "Claude"). Used for Kotlin/Swift.
func (a *aliasInfo) shortName(c aliasConstant) string { return strings.TrimPrefix(c.name, a.name) }

// writeTS writes a type alias with its const values.
func (a *aliasInfo) writeTS(b *strings.Builder, open bool) {
	if len(a.constants) > 0 {
		// Emit union type for exhaustiveness checking.
		fmt.Fprintf(b, "export type %s =\n", a.name)
		for i, c := range a.constants {
			if i > 0 {
				b.WriteString("\n")
			}
			fmt.Fprintf(b, "  | %q", c.value)
		}
		if open {
			b.WriteString("\n  | (string & {});\n")
		} else {
			b.WriteString(";\n")
		}
	} else {
		fmt.Fprintf(b, "export type %s = string;\n", a.name)
	}
	if len(a.constants) > 0 {
		b.WriteString("/**\n")
		b.WriteString(" * Supported values.\n")
		b.WriteString(" */\n")
	}
	for _, c := range a.constants {
		fmt.Fprintf(b, "export const %s = %q;\n", c.name, c.value)
	}
}

// aliasConstant is a single enum value for a string type alias.
type aliasConstant struct {
	name  string // const name from Go source, e.g. "HarnessClaude"
	value string // wire value, e.g. "claude"
	doc   string // source documentation, when present
}
