# Pending apisdkgen release notes

- Removed `Config.SpecialTypes`, `Storage.SpecialTypes` and `apispec.SpecialType`.
  Migrate SDK string declarations to `Config.StringTypes`, opaque values to
  `Config.JSONValues`, hand-written codecs to `Config.ClientSources` and
  persisted schemas to `Storage.Schemas`. Remove the corresponding
  `SpecialTypes` entries in the same change. Duplicate declarations fail validation.
- Regenerate OpenAPI to get the fully qualified message name in
  `x-protobuf-message` on each `application/protobuf` success response.
  Compatibility checks require this name to resolve to a declared message.
  At route registration, call `Route.ProtobufMessage` with the result of
  `apispec.ProtobufPackage` for the same SDK name and version. After successful
  binary encoding, pass that name to `apidto.SetProtobufHeaders` to send
  the matching `Protobuf-Message` header. Regenerate the TypeScript, Kotlin and
  Swift SDKs to validate the header before decoding. A protobuf success must
  include exactly one matching header. Browsers need `Protobuf-Message` exposed
  through CORS for cross-origin requests. JSON and errors omit it.
- SDKs infer strings for scalars with `encoding.TextMarshaler` and a pointer
  implementing `encoding.TextUnmarshaler`. Remove their SDK `SpecialTypes`
  entries when JSON and text encode the same string for every value.
  Use the protobuf `text` option. An absent value decodes to the text of
  Go zero. For pointers whose type implements `IsZero`, use `omitempty`
  instead of `omitzero` to preserve an explicit nonempty zero string.
  Storage mappings are unchanged.
- `apidto.Time` and `apidto.Duration` support the standard protobuf
  Timestamp and Duration codecs in Go, TypeScript, Kotlin and Swift. Tag
  both types with the `message` option and regenerate the SDKs. Decoders merge
  message fragments before rounding to the nearest millisecond, with ties
  away from zero. REST JSON uses numeric seconds independently of ProtoJSON.
- Set `apispec.Route.ProtobufResponse` on a negotiated GET to offer a
  registered response as `application/protobuf`. The server must support
  this media type. Enable `preferProtobuf` in TypeScript client options or
  the Kotlin or Swift initializer to prefer it with JSON fallback. Clients
  choose the decoder from the response Content-Type and read errors as JSON.
  Existing clients default to JSON. Signed 64-bit response fields use plain int64
  encoding. The TypeScript decoder reuses one reader for nested messages
  and retains the same integer precision limits as JSON.
- Set `apispec.Config.ProtobufRoots` to generate an optional
  `API.<version>.proto` alongside OpenAPI. The protobuf package combines the
  lowercased SDK name and version. Tag each JSON field in the
  selected DTO graphs with a stable `protobuf` field number. Use fixed-width
  32-bit or 64-bit integer fields.
  OpenAPI records each field number in `x-protobuf-number` alongside the
  protobuf name, type and optional or repeated label.
  Reserve retired numbers in `ProtobufReserved`. Generation and verification
  reject incompatible changes against the previous Git tag. Fields with
  explicit SDK mappings are unsupported. Selecting roots alone leaves
  HTTP responses and SDK behavior unchanged.
