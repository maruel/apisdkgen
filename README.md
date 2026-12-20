# apisdkgen - Go API and storage contract generator

[![Go Reference](https://pkg.go.dev/badge/github.com/maruel/apisdkgen.svg)](https://pkg.go.dev/github.com/maruel/apisdkgen)

Generate typed TypeScript, Kotlin, and Swift SDKs and an API reference from Go
DTOs and route definitions, and a JSON Schema for Go types persisted as JSON or
TOML.

Define an `apispec.Config` for each API version, then register the versions in
one generated package from your application's generation command:

```go
api := apisdkgen.NewAPI("sdk/voicegateway", "VoiceGatewaySDK",
    apisdkgen.NewVersion("v1", "voicegateway/api/v1", v1.SDKAPI),
    apisdkgen.NewVersion("v2", "voicegateway/api/v2", v2.SDKAPI),
)
err := api.Generate()
```

The SDKs describe what a server sends and receives when it encodes and decodes
JSON with `encoding/json/v2` and its default options; serve them with it. The
`apispec` package documentation states the field, presence, and null rules,
and the forms of `apidto.Time` and `apidto.Duration`, the times and
durations. Clients decode errors in the format of `apidto.ErrorResponse`
unless a version configures another error model. Its message never holds the
cause; its request ID, from `apidto.RequestIDHandler`, matches the server log
and the `requestId` of the generated client errors.

`Generate` and `Verify` reject a change that breaks a version released in the
most recent Git tag reachable from HEAD, comparing each version's
`API.<version>.openapi.json` with the released one, unless the version lists
the break in `apispec.Config.AcceptBreaks`. A shallow clone or a clone
without tags fails, like the default `actions/checkout`; set `fetch-depth: 0`
on it.

Describe each persisted format with an `apispec.Storage` and write its schema
beside the package that declares the types:

```go
schema := apisdkgen.NewStorageSchema("data/v1/schema.json", apispec.Storage{
    Format: apispec.JSON,
    Types:  []reflect.Type{reflect.TypeFor[v1.Record]()},
})
err := schema.Generate()
```

`Generate` and `Verify` reject a schema that no longer accepts data written by
the release in the previous tag, such as a removed field or a changed field
type. Ship such a change as a new storage version: copy `data/v1` to `data/v2`
and keep `data/v1` for the data written in it. An unreleased `data/v2` fails
while a released `data/v1` is gone, since that is a rename; set
`apispec.Storage.Cache` for data that readers discard on a version mismatch.
A JSON schema describes what `encoding/json/v2` reads and writes with
its default options; read and write the files with it. `apispec.JSON` states
its null rules.

A generation command usually handles every API and schema of a repository and
offers a check mode for CI:

```go
apis := []apisdkgen.API{api}
schemas := []apisdkgen.StorageSchema{schema}
if *check {
    return apisdkgen.Verify(apis, schemas)
}
return apisdkgen.Generate(apis, schemas)
```

Both process every entry and return all failures together.

See the [Go documentation](https://pkg.go.dev/github.com/maruel/apisdkgen)
for the generator and specification contracts.

Run `make test-deps` to install pinned TypeScript, Kotlin, Swift (on Linux),
and JVM libraries in the ignored `.test-deps` directory. The installer needs
Java, Node/npm, Python 3, and GnuPG. It verifies the swift.org toolchain
signature and supports Ubuntu and Debian on x86_64 and aarch64. The toolchain
needs the system libraries listed on swift.org; on Ubuntu, install
`libcurl4-openssl-dev`, which CI installs before `make test-deps`.
`make test` installs missing dependencies, sets the compiler paths and Kotlin
classpath, and runs the complete suite without the Go test cache. Kotlin compiler
and runtime versions are owned by `kotlin-dependencies.json`, which supplies both
the generated package manifests and the test installer. The Swift
transport fixture runs on Linux.

Generated-output tests compare complete results with golden files in
`testdata/golden`. To update expectations after an intentional output change:

```sh
make update-golden
git diff -- testdata/golden
```

Review the golden diff, then run `make test`.

`make update-golden` uses the same installed compilers and runtime dependencies
as `make test`. The complete typed-error SDK fixture compiles its generated
TypeScript, Kotlin, and Swift clients and types alongside the golden comparisons.
