// Generator entry point: Generate, Verify, TypeScript/Kotlin/Swift SDKs, OpenAPI, release compatibility checks

// Package apisdkgen generates API and storage contracts from Go types.
//
// An [API] holds typed [TypeScript], [Kotlin], and [Swift] client SDKs,
// API references, and OpenAPI documents generated from Go DTO types and route
// definitions. A [StorageSchema] is the JSON Schema of Go types persisted as
// JSON, read and written by encoding/json/v2, or TOML. Both reject changes that
// break what the most recent Git tag released.
//
// SDK specifications are defined by each package in an exported, immutable
// SDKAPI variable of type [apispec.Config] with that API's error-code type. A
// generation command of the consumer passes those specs and its storage
// schemas to [Generate] or [Verify] and chooses output paths.
//
// Generated [TypeScript] packages export versioned subpaths and are private;
// consumers own publishing. Kotlin packages target the JVM with Java 21. Their
// stream method returns a cold flow of decoded SSE frames and does not reconnect.
// Swift packages expose a product per version for macOS 13 and iOS 16 or later
// and use Apple Foundation networking APIs.
package apisdkgen

import (
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/maruel/apisdkgen/apispec"
)

type outputPaths struct {
	TypeScriptDir   string
	KotlinDir       string
	SwiftDir        string
	MarkdownFile    string
	OpenAPIFile     string
	ProtobufFile    string
	ProtobufPackage string
}

// validate checks emitter requirements after Config.Validate succeeds.
func (o *outputPaths) validate[C ~string](cfg *apispec.Config[C]) error {
	if o.KotlinDir != "" {
		for part := range strings.SplitSeq(cfg.KotlinPackage, ".") {
			if !isIdentifier(part) {
				return fmt.Errorf("KotlinPackage %q must be a nonempty dotted package name", cfg.KotlinPackage)
			}
		}
	}
	names := map[string]struct{}{}
	if o.TypeScriptDir != "" {
		for _, scope := range cfg.ClientScopes {
			names["/"+scope.Name] = struct{}{}
		}
	}
	nativeNames := map[string]struct{}{}
	if o.KotlinDir != "" {
		nativeNames["stream"] = struct{}{}
	}
	if hasTypedQueries(cfg) {
		nativeNames["queryPath"] = struct{}{}
	}

	handlerNames := map[string]struct{}{}
	for i := range cfg.Routes {
		route := &cfg.Routes[i]
		if err := o.validateRoute(route); err != nil {
			return fmt.Errorf("routes[%d] (%q): %w", i, route.Name, err)
		}
		if route.Query != nil {
			fields, err := routeQueryFields(cfg, route)
			if err == nil {
				err = o.validateQueryFields(cfg, fields)
			}
			if err != nil {
				return fmt.Errorf("routes[%d] (%q): %w", i, route.Name, err)
			}
		}
		// Scoped TypeScript factories have independent method namespaces.
		namespace := ""
		if scope := routeClientScope(cfg.ClientScopes, route.Path); scope != nil {
			namespace = scope.Name
		}
		if o.TypeScriptDir != "" {
			key := namespace + "/" + route.Name
			if _, ok := names[key]; ok {
				return fmt.Errorf("routes[%d] (%q): duplicate route name in client scope %q", i, route.Name, namespace)
			}
			names[key] = struct{}{}
			if route.IsSSE {
				name := routeTSSSEHandlersName(route)
				if _, ok := handlerNames[name]; ok {
					return fmt.Errorf("routes[%d] (%q): duplicate SSE handler type %q", i, route.Name, name)
				}
				handlerNames[name] = struct{}{}
			}
		}
		if o.KotlinDir != "" || o.SwiftDir != "" {
			methods := []string{route.Name}
			if route.IsSSE {
				methods = append(methods, route.Name+"Reconnecting")
			}
			for _, name := range methods {
				if _, ok := nativeNames[name]; ok {
					return fmt.Errorf("routes[%d] (%q): duplicate native method %q", i, route.Name, name)
				}
				nativeNames[name] = struct{}{}
			}
		}
	}
	return nil
}

func (o *outputPaths) validateQueryFields[C ~string](cfg *apispec.Config[C], fields []queryField) error {
	for i := range fields {
		f := &fields[i]
		t := f.field.Type
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t == apidtoTimeType || t == apidtoDurationType {
			// Each SDK writes the seconds as text.
			continue
		}
		if m := lookupSpecial(cfg, t); m != nil {
			if o.TypeScriptDir != "" && !slices.Contains([]string{"boolean", "number", "string"}, m.TSType) ||
				o.KotlinDir != "" && !slices.Contains([]string{"Boolean", "Double", "Float", "Int", "Long", "String"}, m.KTType) ||
				o.SwiftDir != "" && !slices.Contains([]string{"Bool", "Double", "Float", "Int", "String"}, m.SwiftType) {
				return fmt.Errorf("query field %q must map to a scalar in each selected language", f.name)
			}
			continue
		}
		switch t.Kind() {
		case reflect.Bool, reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		default:
			return fmt.Errorf("query field %q has nonscalar type %s", f.name, t)
		}
	}
	return nil
}

func (o *outputPaths) validateRoute(route *apispec.Route) error {
	parameters := map[string]struct{}{}
	for _, name := range extractPathParams(route.Path) {
		parameters[name] = struct{}{}
	}
	for _, name := range route.QueryParams {
		parameters[name] = struct{}{}
	}
	reserved := []string{}
	if o.TypeScriptDir != "" && !route.IsSSE {
		reserved = append(reserved, "signal")
		if route.ProtobufResponse {
			reserved = append(reserved, "protobufResponses")
		}
	}
	if route.Query != nil {
		reserved = append(reserved, "query")
		if o.TypeScriptDir != "" {
			reserved = append(reserved, "search")
		}
		if o.SwiftDir != "" && route.IsSSE {
			reserved = append(reserved, "queryURL")
		}
	}
	if route.Req != nil {
		reserved = append(reserved, "req")
	}
	if route.HeadersArg {
		reserved = append(reserved, "headers")
	}
	if route.IsSSE && o.TypeScriptDir != "" {
		reserved = append(reserved, "handlers")
	}
	if route.IsSSE && len(route.SSEEvents) != 0 && (o.KotlinDir != "" || o.SwiftDir != "") {
		reserved = append(reserved, "lastEventID", "onEventID")
		for _, event := range route.SSEEvents {
			if _, ok := parameters[event.Handler]; ok {
				return fmt.Errorf("SSE handler %q conflicts with a route parameter", event.Handler)
			}
			if slices.Contains(reserved, event.Handler) {
				return fmt.Errorf("SSE handler %q conflicts with a generated argument", event.Handler)
			}
		}
	}
	for _, name := range reserved {
		if _, ok := parameters[name]; ok {
			return fmt.Errorf("parameter %q conflicts with a generated argument", name)
		}
	}
	for i, event := range route.SSEEvents {
		if event.Handler == "onMessage" || event.Handler == "onError" {
			return fmt.Errorf("SSEEvents[%d]: handler %q is invalid or duplicated", i, event.Handler)
		}
	}
	return nil
}

// Language selects a generated client language.
type Language string

const (
	// Kotlin generates a Kotlin JVM package.
	Kotlin Language = "Kotlin"
	// Swift generates a Swift package.
	Swift Language = "Swift"
	// TypeScript generates a TypeScript package.
	TypeScript Language = "TypeScript"
)

// Version describes one typed API specification in a generated package.
type Version struct {
	name          string
	kotlinPackage string
	acceptBreaks  apispec.AcceptedBreaks
	render        func(*outputPaths, *preparedOutput) error
}

// NewVersion constructs one version from its name, Go source directory, and specification.
// Version names use v followed by a positive major number, such as v1 or v2.
// Each version's Kotlin package namespace must be distinct within the API.
// The caller must not mutate maps, slices, or referenced values in config after
// construction; Generate and Verify read that immutable specification each time.
func NewVersion[C ~string](version, sourceDir string, config apispec.Config[C]) Version {
	src := &versionSource[C]{name: version, sourceDir: sourceDir, config: config}
	return Version{name: version, kotlinPackage: config.KotlinPackage, acceptBreaks: config.AcceptBreaks, render: src.render}
}

// Generate generates every API, then every storage schema, as [API.Generate]
// and [StorageSchema.Generate] do. A failure does not stop the others; it
// returns every failure.
func Generate(apis []API, schemas []StorageSchema) error {
	var errs []error
	for i := range apis {
		if err := apis[i].Generate(); err != nil {
			errs = append(errs, fmt.Errorf("API %s: %w", apis[i].outputDir, err))
		}
	}
	for i := range schemas {
		if err := schemas[i].Generate(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Verify verifies every API, then every storage schema, as [API.Verify] and
// [StorageSchema.Verify] do, and returns every failure.
func Verify(apis []API, schemas []StorageSchema) error {
	var errs []error
	for i := range apis {
		if err := apis[i].Verify(); err != nil {
			errs = append(errs, fmt.Errorf("API %s: %w", apis[i].outputDir, err))
		}
	}
	for i := range schemas {
		if err := schemas[i].Verify(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// API describes a complete generated SDK package containing one or more versions.
type API struct {
	// Languages selects client languages. An empty slice generates every language.
	// API references are always generated.
	Languages []Language

	outputDir string
	name      string
	versions  []Version
}

// NewAPI constructs a package with one generator-owned output directory.
// Name is an identifier such as VoiceGatewaySDK and names its Swift package.
// All contents of outputDir are generated, including language package manifests.
// Each API must have its own non-overlapping output directory. The output contains
// API.<version>.md references, API.<version>.openapi.json OpenAPI 3.2 documents,
// optional API.<version>.proto schemas, and selected ts, kotlin, and swift packages.
func NewAPI(outputDir, name string, versions ...Version) API {
	return API{outputDir: filepath.Clean(outputDir), name: name, versions: slices.Clone(versions)}
}

// Generate prepares every version and manifest, then updates the package.
//
// With [apispec.Config.ProtobufRoots] configured, each version also emits API.<version>.proto.
// The proto3 package is the lowercased SDK name followed by the version.
// Released protobuf messages must remain present. Fields must keep their
// names, numbers, types and cardinality, or reserve their retired numbers.
// OpenAPI records the wire contract in x-protobuf-* extensions, including
// x-protobuf-number on each property. [apispec.Config.AcceptBreaks] cannot
// waive protobuf schema changes.
//
// Inside a Git work tree, preparation compares each version's OpenAPI document
// with the one in the most recent tag reachable from HEAD and fails on a change
// that breaks clients of that release. Method, path, and operationId identify
// an operation. These changes break:
//   - an operation: removal; a changed request body, response schema including
//     its array-ness, or SSE-ness; a removed, newly required, or retyped query
//     or other parameter; a new required parameter; a removed SSE event or a
//     changed event payload.
//   - a component schema: removal; a changed kind; a removed enum value; a
//     changed definition of another schema, such as an array, a map, or a
//     composition. An enum holds only type and enum, and an object only type
//     object, properties, and required; any other component is compared whole.
//   - a property: removal; a changed type.
//   - a request schema: becoming non-nullable; a property that becomes required
//     or stops accepting null; a new required property.
//   - a response schema: becoming nullable; a property that becomes optional or
//     may be null.
//
// Constraints do not count in any direction, whether they tighten or loosen: a
// string enum, a length, a pattern, a string format such as date-time, numeric
// bounds and sizes, and limits on items or map keys. They usually document
// limits that were implicit. The comparison cannot tell when a server starts to
// reject values it accepted; ship that as a new version. A removed enum value
// breaks, and so does a changed type, such as a number that becomes an integer
// or a map whose string keys become integers.
//
// An operation's response or event payload, a response schema, a property of a
// response schema, or an array item or map value within any of them, that was
// unconstrained may change to any schema, null included: clients accepted any
// value there. An unconstrained schema admits every value: {}, true, a schema
// that holds only annotations, as the any type and a SpecialTypes entry
// without JSONSchema render, or an anyOf that contains one of them.
//
// A component schema reached through $ref only from request bodies and
// parameters is a request schema; only from responses, including SSE events
// and errors, a response schema; otherwise, including schemas reached from
// neither, both, and it follows both rules. The directions of the released
// document apply. Descriptions, defaults, examples, and key order never count.
// A version absent from the tag is unreleased and may change freely. A
// released version absent from the API is not compared, so retiring it is not
// reported. The work tree must hold the tags and must not be a shallow clone.
// Ship a breaking change as a new version, or acknowledge it once in the
// AcceptBreaks field of [apispec.Config]. Outside a Git work tree there is no
// baseline and no comparison.
//
// Unchanged files and supported caches in selected language packages are preserved.
// Preparation errors leave existing output unchanged. Publication errors may leave
// incomplete output; fix the error and rerun Generate to rebuild the package.
// The generator owns the entire output directory; do not put handwritten files
// there. It preserves ts/node_modules, kotlin/.gradle, kotlin/.kotlin,
// kotlin/build, swift/.build, and swift/.swiftpm while their language remains
// selected. Removing a language removes its package and caches. Cache paths must
// be directories; cache symlinks are removed without being followed.
func (api *API) Generate() error {
	out, err := api.prepare()
	if err != nil {
		return err
	}
	if err := out.cleanDirectory(api.outputDir, api.outputDir, out.directories()); err != nil {
		return err
	}
	for _, path := range out.paths() {
		if err := writeOutput(path, out.files[path]); err != nil {
			return err
		}
	}
	return nil
}

// Verify reports missing, changed, and unexpected package entries without changing output.
// It applies the release comparison described by [API.Generate].
// The supported language-package caches described by [API.Generate] are ignored.
func (api *API) Verify() error {
	prepared, err := api.prepare()
	if err != nil {
		return fmt.Errorf("generate for verification: %w", err)
	}
	if info, err := os.Lstat(api.outputDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("SDK output is stale:\nchanged: %s", api.outputDir)
	}
	out := &verifyOutput{expected: prepared.directories()}
	for _, path := range prepared.paths() {
		if err := out.checkFile(path, prepared.files[path]); err != nil {
			return err
		}
	}
	dir := api.outputDir
	err = fs.WalkDir(os.DirFS(dir), ".", func(name string, entry fs.DirEntry, err error) error {
		path := filepath.Join(dir, name)
		if errors.Is(err, os.ErrNotExist) && path == dir {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() && isToolCache(name) {
			return filepath.SkipDir
		}
		if _, ok := out.expected[path]; ok {
			if _, file := prepared.files[path]; !file && entry.Type()&os.ModeSymlink != 0 {
				out.differences = append(out.differences, "changed: "+path)
			}
			return nil
		}
		out.differences = append(out.differences, "obsolete: "+path)
		if entry.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("read output directory %s: %w", dir, err)
	}
	if len(out.differences) != 0 {
		slices.Sort(out.differences)
		return fmt.Errorf("SDK output is stale:\n%s", strings.Join(out.differences, "\n"))
	}
	return nil
}

func (api *API) prepare() (*preparedOutput, error) {
	if api.outputDir == "" || api.outputDir == "." || filepath.Dir(api.outputDir) == api.outputDir {
		return nil, errors.New("output directory must be a non-root package directory")
	}
	if api.name == "" || len(api.name) > 214 {
		return nil, fmt.Errorf("invalid package name %q", api.name)
	}
	for i, c := range api.name {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (i == 0 || c < '0' || c > '9') {
			return nil, fmt.Errorf("invalid package name %q", api.name)
		}
	}
	if len(api.versions) == 0 {
		return nil, errors.New("at least one API version is required")
	}
	langs := api.Languages
	if len(langs) == 0 {
		langs = []Language{Kotlin, Swift, TypeScript}
	}
	for i, lang := range langs {
		if lang != Kotlin && lang != Swift && lang != TypeScript {
			return nil, fmt.Errorf("unknown language %q", lang)
		}
		if slices.Contains(langs[:i], lang) {
			return nil, fmt.Errorf("duplicate language %q", lang)
		}
	}
	versions := slices.Clone(api.versions)
	slices.SortFunc(versions, func(a, b Version) int { return strings.Compare(a.name, b.name) })
	packages := map[string]struct{}{}
	for i, version := range versions {
		if !validVersion(version.name) || version.render == nil {
			return nil, fmt.Errorf("invalid API version %q", version.name)
		}
		if i > 0 && versions[i-1].name == version.name {
			return nil, fmt.Errorf("duplicate API version %q", version.name)
		}
		if slices.Contains(langs, Kotlin) {
			if _, ok := packages[version.kotlinPackage]; ok {
				return nil, fmt.Errorf("duplicate Kotlin package %q", version.kotlinPackage)
			}
			packages[version.kotlinPackage] = struct{}{}
		}
	}
	p := &preparedPackage{api: api, versions: versions, langs: langs, out: &preparedOutput{files: map[string]string{}}}
	for _, version := range versions {
		paths := outputPaths{
			MarkdownFile:    filepath.Join(api.outputDir, "API."+version.name+".md"),
			OpenAPIFile:     api.openAPIFile(version.name),
			ProtobufFile:    api.protobufFile(version.name),
			ProtobufPackage: apispec.ProtobufPackage(api.name, version.name),
		}
		if slices.Contains(langs, TypeScript) {
			paths.TypeScriptDir = filepath.Join(api.outputDir, "ts", version.name)
		}
		if slices.Contains(langs, Kotlin) {
			paths.KotlinDir = filepath.Join(api.outputDir, "kotlin", "src", "main", "kotlin", filepath.FromSlash(strings.ReplaceAll(version.kotlinPackage, ".", "/")))
		}
		if slices.Contains(langs, Swift) {
			paths.SwiftDir = filepath.Join(api.outputDir, "swift", "Sources", api.name+strings.ToUpper(version.name))
		}
		if err := version.render(&paths, p.out); err != nil {
			return nil, fmt.Errorf("version %s: %w", version.name, err)
		}
	}
	if err := p.generateManifests(); err != nil {
		return nil, err
	}
	if err := p.checkCompatibility(); err != nil {
		return nil, err
	}
	return p.out, nil
}

func (api *API) openAPIFile(version string) string {
	return filepath.Join(api.outputDir, "API."+version+".openapi.json")
}

func (api *API) protobufFile(version string) string {
	return filepath.Join(api.outputDir, "API."+version+".proto")
}

// preparedPackage is the output of a package whose versions and languages
// prepare validated, sorted by version name.
type preparedPackage struct {
	api      *API
	versions []Version
	langs    []Language
	out      *preparedOutput
}

// checkCompatibility rejects breaking changes to each version whose OpenAPI
// document the most recent tag reachable from HEAD contains, except those the
// version accepts against that tag, and accepted breaks that no longer occur.
// It parses the prepared document rather than the emitter's value so that both
// sides of the comparison read the same JSON semantics.
func (p *preparedPackage) checkCompatibility() error {
	base, err := findBaseline(p.api.outputDir)
	if errors.Is(err, errNoWorkTree) {
		return nil
	}
	if err != nil {
		return err
	}
	var breaks, stale []string
	for _, version := range p.versions {
		var found []string
		path := p.api.openAPIFile(version.name)
		old, err := base.surface(path, parseSurface)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return fmt.Errorf("version %s: %w", version.name, err)
		default:
			cur, err := parseSurface([]byte(p.out.files[path]))
			if err != nil {
				return fmt.Errorf("version %s: %w", version.name, err)
			}
			if err := old.protobuf.checkCompatibility(&cur.protobuf); err != nil {
				return fmt.Errorf("version %s protobuf breaking change since %s: %w", version.name, base.tag, err)
			}
			found = old.breaks(cur)
		}
		var accepted []string
		if version.acceptBreaks.Tag == base.tag {
			accepted = version.acceptBreaks.Breaks
		}
		for _, b := range found {
			if !slices.Contains(accepted, b) {
				breaks = append(breaks, version.name+": "+b)
			}
		}
		for _, b := range accepted {
			if !slices.Contains(found, b) {
				stale = append(stale, version.name+": "+b)
			}
		}
	}
	var errs []error
	if len(breaks) != 0 {
		errs = append(errs, fmt.Errorf("breaking changes to versions released in %s; ship them as a new API version or accept them in AcceptBreaks:\n%s", base.tag, strings.Join(breaks, "\n")))
	}
	if len(stale) != 0 {
		errs = append(errs, fmt.Errorf("accepted breaks that no longer occur against %s; remove them from AcceptBreaks:\n%s", base.tag, strings.Join(stale, "\n")))
	}
	return errors.Join(errs...)
}

// generateManifests writes the package manifest of each selected language.
func (p *preparedPackage) generateManifests() error {
	if slices.Contains(p.langs, TypeScript) {
		if err := p.out.write(filepath.Join(p.api.outputDir, "ts", ".gitignore"), "/node_modules/\n"); err != nil {
			return err
		}
		exports := make(map[string]string, len(p.versions))
		for _, version := range p.versions {
			exports["./"+version.name+"/*"] = "./" + version.name + "/*.ts"
		}
		pkg := typeScriptPackage{Name: strings.ToLower(p.api.name), Private: true, Type: "module", Exports: exports}
		data, err := json.Marshal(pkg, jsontext.WithIndent("  "), json.Deterministic(true))
		if err != nil {
			return err
		}
		if err := p.out.write(filepath.Join(p.api.outputDir, "ts", "package.json"), string(data)+"\n"); err != nil {
			return err
		}
		if err := p.out.write(filepath.Join(p.api.outputDir, "ts", "tsconfig.json"), `{
  "compilerOptions": {
    "target": "ES2022",
    "module": "ESNext",
    "moduleResolution": "bundler",
    "strict": true,
    "noEmit": true,
    "lib": ["ES2022", "DOM"]
  },
  "include": ["v*/*.ts"]
}
`); err != nil {
			return err
		}
	}
	if slices.Contains(p.langs, Kotlin) {
		var deps kotlinDependencies
		if err := json.Unmarshal(kotlinDependencyData, &deps); err != nil {
			return fmt.Errorf("kotlin dependency metadata: %w", err)
		}
		if err := p.out.write(filepath.Join(p.api.outputDir, "kotlin", ".gitignore"), "/.gradle/\n/.kotlin/\n/build/\n"); err != nil {
			return err
		}
		if err := p.out.write(filepath.Join(p.api.outputDir, "kotlin", "settings.gradle.kts"), fmt.Sprintf(`// Code generated by apisdkgen. DO NOT EDIT.
pluginManagement {
    repositories {
        gradlePluginPortal()
        mavenCentral()
    }
    plugins {
        kotlin("jvm") version "%[1]s"
        kotlin("plugin.serialization") version "%[1]s"
    }
}

dependencyResolutionManagement {
    repositories {
        mavenCentral()
    }
}

rootProject.name = %[2]q
`, deps.Kotlin, p.api.name)); err != nil {
			return err
		}
		if err := p.out.write(filepath.Join(p.api.outputDir, "kotlin", "build.gradle.kts"), fmt.Sprintf(`// Code generated by apisdkgen. DO NOT EDIT.
plugins {
    `+"`java-library`"+`
    kotlin("jvm")
    kotlin("plugin.serialization")
}

kotlin {
    jvmToolchain(21)
}

dependencies {
    api("com.squareup.okhttp3:okhttp:%[1]s")
    implementation("com.squareup.okhttp3:okhttp-sse:%[1]s")
    api("org.jetbrains.kotlinx:kotlinx-serialization-json:%[2]s")
    api("org.jetbrains.kotlinx:kotlinx-coroutines-core:%[3]s")
}
`, deps.OkHTTP, deps.Serialization, deps.Coroutines)); err != nil {
			return err
		}
	}
	if slices.Contains(p.langs, Swift) {
		if err := p.out.write(filepath.Join(p.api.outputDir, "swift", ".gitignore"), "/.build/\n/.swiftpm/\n"); err != nil {
			return err
		}
		var b strings.Builder
		b.WriteString("// swift-tools-version: 5.9\n// Code generated by apisdkgen. DO NOT EDIT.\nimport PackageDescription\n\nlet package = Package(\n")
		fmt.Fprintf(&b, "    name: %q,\n", p.api.name)
		b.WriteString("    platforms: [.macOS(.v13), .iOS(.v16)],\n    products: [\n")
		for _, version := range p.versions {
			name := p.api.name + strings.ToUpper(version.name)
			fmt.Fprintf(&b, "        .library(name: %q, targets: [%q]),\n", name, name)
		}
		b.WriteString("    ],\n    targets: [\n")
		for _, version := range p.versions {
			name := p.api.name + strings.ToUpper(version.name)
			fmt.Fprintf(&b, "        .target(name: %q),\n", name)
		}
		b.WriteString("    ]\n)\n")
		if err := p.out.write(filepath.Join(p.api.outputDir, "swift", "Package.swift"), b.String()); err != nil {
			return err
		}
	}
	return nil
}

// kotlinDependencyData pins the generated package and its compiler/runtime tests together.
//
//go:embed kotlin-dependencies.json
var kotlinDependencyData []byte

type kotlinDependencies struct {
	Kotlin        string `json:"kotlin"`
	OkHTTP        string `json:"okhttp"`
	Okio          string `json:"okio"`
	Coroutines    string `json:"coroutines"`
	Serialization string `json:"serialization"`
}

type typeScriptPackage struct {
	Name    string            `json:"name"`
	Private bool              `json:"private"`
	Type    string            `json:"type"`
	Exports map[string]string `json:"exports"`
}

func validVersion(name string) bool {
	if len(name) < 2 || name[0] != 'v' || name[1] < '1' || name[1] > '9' {
		return false
	}
	for _, c := range name[2:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// preparedOutput owns the complete file set before publishing any changes.
type preparedOutput struct{ files map[string]string }

func (out *preparedOutput) write(path, content string) error {
	path = filepath.Clean(path)
	if _, ok := out.files[path]; ok {
		return fmt.Errorf("duplicate output file %s", path)
	}
	out.files[path] = content
	return nil
}
func (out *preparedOutput) paths() []string {
	paths := make([]string, 0, len(out.files))
	for path := range out.files {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return paths
}

func (out *preparedOutput) directories() map[string]struct{} {
	dirs := map[string]struct{}{}
	for path := range out.files {
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			dirs[dir] = struct{}{}
			if filepath.Dir(dir) == dir || dir == "." {
				break
			}
		}
	}
	return dirs
}

// cleanDirectory removes obsolete entries and replaces unsafe output kinds before writing.
func (out *preparedOutput) cleanDirectory(root, dir string, dirs map[string]struct{}) error {
	info, err := os.Lstat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect output %s: %w", dir, err)
	}
	if err == nil && !info.IsDir() {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("replace output directory %s: %w", dir, err)
		}
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create output directory %s: %w", dir, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read output directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if _, ok := dirs[path]; ok {
			if err := out.cleanDirectory(root, path, dirs); err != nil {
				return err
			}
			continue
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() && isToolCache(rel) {
			continue
		}
		if _, ok := out.files[path]; ok && entry.Type().IsRegular() {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove obsolete output %s: %w", path, err)
		}
	}
	return nil
}

func isToolCache(path string) bool {
	return slices.Contains([]string{"kotlin/.gradle", "kotlin/.kotlin", "kotlin/build", "swift/.build", "swift/.swiftpm", "ts/node_modules"}, filepath.ToSlash(path))
}

type verifyOutput struct {
	expected    map[string]struct{}
	differences []string
}

func (out *verifyOutput) checkFile(path, content string) error {
	path = filepath.Clean(path)
	out.expected[path] = struct{}{}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		out.differences = append(out.differences, "changed: "+path)
		return nil
	}
	got, err := readOutput(path, len(content))
	switch {
	case errors.Is(err, os.ErrNotExist):
		out.differences = append(out.differences, "missing: "+path)
	case err != nil:
		return fmt.Errorf("read %s: %w", path, err)
	case string(got) != content:
		out.differences = append(out.differences, "changed: "+path)
	}
	return nil
}

// writeOutput replaces path with content unless it already holds it.
func writeOutput(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	previous, err := readOutput(path, len(content))
	if err == nil && string(previous) == content {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read output %s: %w", path, err)
	}
	if err == nil {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("replace output %s: %w", path, err)
		}
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write output %s: %w", path, err)
	}
	return nil
}

// readOutput bounds comparison reads to the expected length plus one mismatch byte.
func readOutput(path string, size int) ([]byte, error) {
	// #nosec G304 -- The caller compares only paths in its prepared generated package.
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(size)+1))
	return data, errors.Join(err, f.Close())
}

// versionSource is the specification of one API version and the Go source
// directory that documents its types.
type versionSource[C ~string] struct {
	name      string
	sourceDir string
	config    apispec.Config[C]
}

// render validates the specification and writes the selected outputs of the
// version.
func (v *versionSource[C]) render(output *outputPaths, sink *preparedOutput) error {
	if err := v.config.Validate(); err != nil {
		return fmt.Errorf("invalid API specification: %w", err)
	}
	cfg := v.config
	cfg.SpecialTypes = slices.Concat(withDefaults(cfg.SpecialTypes, jsonValueTypes), apidtoTimeTypes)
	if err := output.validate(&cfg); err != nil {
		return fmt.Errorf("invalid API specification: %w", err)
	}
	types, err := walkSDKTypes(&cfg, sdkSeedTypes(&cfg))
	if err != nil {
		return fmt.Errorf("loading docs: %w", err)
	}
	docs, err := loadDocsInDir(v.sourceDir, &cfg, types)
	if err != nil {
		return fmt.Errorf("loading docs: %w", err)
	}
	if docs.queryOnly, err = queryOnlyTypes(&cfg, types); err != nil {
		return fmt.Errorf("loading docs: %w", err)
	}

	if err := docs.validateSDKTypes(output); err != nil {
		return fmt.Errorf("invalid SDK types: %w", err)
	}

	doc, err := newOpenAPIDocument(docs, types)
	if err != nil {
		return fmt.Errorf("OpenAPI document: %w", err)
	}
	if len(cfg.ProtobufRoots) != 0 || len(cfg.ProtobufReserved) != 0 {
		src, responses, err := doc.protobufSchema(types, output.ProtobufPackage)
		if err != nil {
			return fmt.Errorf("protobuf schema: %w", err)
		}
		docs.protobufPackage = output.ProtobufPackage
		docs.protobufResponses = responses
		if err := sink.write(output.ProtobufFile, src); err != nil {
			return err
		}
	}
	if err := doc.write(output.OpenAPIFile, v.name, sink); err != nil {
		return fmt.Errorf("OpenAPI document: %w", err)
	}

	for i := range cfg.SpecialTypes {
		special := &cfg.SpecialTypes[i]
		name := typeName(special.Type)
		if output.TypeScriptDir != "" && special.TSSource != "" {
			if err := sink.write(filepath.Join(output.TypeScriptDir, "custom."+name+".gen.ts"), "// Code generated by apisdkgen. DO NOT EDIT.\n"+strings.TrimRight(special.TSSource, "\r\n")+"\n"); err != nil {
				return err
			}
		}
		if output.KotlinDir != "" && special.KotlinSource != "" {
			if err := sink.write(filepath.Join(output.KotlinDir, "Custom"+name+".kt"), "// Code generated by apisdkgen. DO NOT EDIT.\npackage "+cfg.KotlinPackage+"\n\n"+strings.TrimRight(special.KotlinSource, "\r\n")+"\n"); err != nil {
				return err
			}
		}
		if output.SwiftDir != "" && special.SwiftSource != "" {
			if err := sink.write(filepath.Join(output.SwiftDir, "Custom"+name+".swift"), "// Code generated by apisdkgen. DO NOT EDIT.\n"+strings.TrimRight(special.SwiftSource, "\r\n")+"\n"); err != nil {
				return err
			}
		}
	}

	if output.TypeScriptDir != "" {
		if err := docs.generateTSTypes(output.TypeScriptDir, sink); err != nil {
			return err
		}
		if err := docs.generateTS(output.TypeScriptDir, sink); err != nil {
			return err
		}
		if err := docs.generateTSValidate(output.TypeScriptDir, sink); err != nil {
			return err
		}
	}
	if output.KotlinDir != "" {
		if err := docs.generateKotlin(output.KotlinDir, sink); err != nil {
			return err
		}
	}
	if output.SwiftDir != "" {
		if err := docs.generateSwift(output.SwiftDir, sink); err != nil {
			return err
		}
	}
	if output.MarkdownFile != "" {
		if err := docs.generateMarkdownDoc(output.MarkdownFile, sink); err != nil {
			return err
		}
	}
	return nil
}
