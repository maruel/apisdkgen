# Pending apisdkgen release notes

- Regenerated TypeScript, Kotlin, and Swift clients send `X-Request-ID` on every JSON call and
  `Idempotency-Key` on methods other than GET and HEAD. Kotlin and Swift also send
  `X-Request-ID` on each SSE connection; TypeScript cannot, since `EventSource` sets no
  headers. Callers can supply their own values.
  If you serve browser clients across origins, allow both headers in your CORS configuration
  before deploying regenerated clients.
- The TypeScript `APIError`, Kotlin `ApiException`, and Swift `ApiError` expose `requestId`: the
  `X-Request-ID` that the server echoed or, without one, that the call sent. Show it to users so
  that they can quote it. Browser clients across origins read the echoed header only if your CORS
  configuration exposes `X-Request-ID`.
- JSON storage schemas now follow the default field selection, null handling, and byte encoding
  of `encoding/json/v2`. Read and write stored files with its default options. Regenerate your
  schemas. Fixed-size byte arrays now encode as base64 strings. If that breaks compatibility
  with your last tag, ship a new storage version. The generator supplies schemas for `time.Time`, `json.RawMessage`, and
  `jsontext.Value`. Keep a `SpecialTypes` entry for those types only if you need a custom schema.
- Generated SDKs now describe what an `encoding/json/v2` server writes and reads with default
  options; serve your API with it before deploying regenerated clients. Slices and maps are never
  null, so their fields lose the null type in TypeScript, Kotlin, Swift, and OpenAPI. Generation
  rejects `omitempty` where v2 never omits the field, such as a bool, a number, or a struct with a
  required field: replace it with `omitzero`, which keeps the v1 wire output. Types with
  `MarshalJSONTo` or `AppendText` methods need a `SpecialTypes` entry.
- New package `apidto` holds times and durations with millisecond precision. In JSON and query
  parameters they are a number of seconds, such as `1700000000.123`; in TOML, a number of
  seconds such as `timeout = 1.5`. SDK DTOs reject `time.Time` and `time.Duration`: use
  `apidto.Time` and `apidto.Duration`, convert with `FromTime`, `AsTime`, `FromDuration`, and
  `AsDuration`, drop `SpecialTypes` entries for `time.Time`, and regenerate. TypeScript clients
  use `Date` and seconds, Kotlin `kotlin.time.Instant` and `Duration`, and Swift `Date` and
  `TimeInterval`. The wire changes from strings to numbers; acknowledge it in each released API
  version with `AcceptBreaks`. Storage rejects `time.Duration` and reads `time.Time` only where
  the previous tag already stores it; a new storage version uses the `apidto` types. Encode
  TOML with `toml.NewEncoder(w).EnableMarshalerInterface()` so that it writes numbers.
- `apidto` also holds the REST error format, generic in your error-code type `C`:
  `ErrorResponse[C]`, which encodes as
  `{"error":{"code":...,"message":...,"request_id":...},"details":{...}}` with `request_id` and
  `details` omitted when empty, and the server error `Error[C]` with `Status`, `Code`,
  `Message`, `Details`, and `Cause`. `e.Response(r.Header.Get("X-Request-ID"))` returns
  the body to write: its message is `Message` only, never the cause; log `e.Error()`, which
  includes the cause, with the request ID. Serve your API through `apidto.RequestIDHandler`: it
  keeps the client's `X-Request-ID` when it is 1 to 64 characters of printable ASCII without
  space, such as a UUID or base64, otherwise replaces it with a random ID, and echoes it in the
  response. A
  version with routes and no `ErrorModel.TypeName` now generates clients that decode
  `apidto.ErrorResponse[C]`, declared as `ErrorResponse` and `ErrorDetails` with the code typed by
  `C`; Swift `ApiError.details` now holds the details. Delete your own error envelope types,
  their `ExtraSeeds` entries, and your server error type, and use the `apidto` types instead:
  generation rejects another generated type named `ErrorResponse` or `ErrorDetails`. Client code
  that names a former body type of another name, such as `ErrorBody`, uses `ErrorDetails`. Set
  `ErrorModel.TypeName` to keep your own model. Generation rejects such a version when the
  package of `C` is missing from `SDKPackagePaths`: add it. Without `ErrorCodes`, that version
  used to type the code as a string.
- The compatibility check accepts a response-only schema, property, array item, or map value
  that changes from unconstrained (`{}`, or a description-only schema such as an `any` field or a
  `SpecialTypes` entry without `JSONSchema`) to any schema. Clients accepted any value there. For
  example, a time field of a response-only type that changes from `"any"` to `"number"` no longer
  breaks. The same change in a request type, a type used in both directions, or an unreferenced
  type still breaks. Delete the `AcceptBreaks` entries for these changes: the check fails on an
  entry that no longer occurs. A response-only schema may also drop an alternative, such as null:
  a route response that changes from `"Task[] | null"` to `"Task[]"` no longer breaks.
- `validate.gen.ts` declares only the helpers its SSE validators use, so it compiles under
  `noUnusedLocals`.
- `apispec.Config.AcceptBreaks` lets an API version take an intentional break: name the baseline
  tag and the exact break messages that the compatibility check prints. The check fails on an
  unlisted break or on a listed break that no longer occurs. It ignores the list whenever the tag
  is not the baseline, including a mistyped tag; delete the list once a newer tag is the
  baseline. Storage schemas have no such list; ship a new storage version instead.
- SDKs map `any` and `json.RawMessage` (`jsontext.Value`), and so `map[string]any`, without a
  `SpecialTypes` entry: `unknown` in TypeScript, `JsonElement` in Kotlin, and `JSONValue` in
  Swift. Delete your entries for these types unless you need another mapping. TypeScript code
  that read such a field as `any` must narrow the `unknown` value. A nullable field of these
  types is `unknown`, no longer `unknown | null`.
- SDKs map `int8`, `int16`, `uint`, `uint8`, `uint16`, `uint32`, and `float32`: a `number` in
  TypeScript; `Int`, `Long`, or `Float` in Kotlin; `Int` or `Float` in Swift. Delete your
  `SpecialTypes` entries for these types.
- Generation rejects a version with routes when no generated type has the name in
  `ErrorModel.TypeName`. Before, the TypeScript client imported a type that `types.gen.ts` did
  not declare. Seed the type with `ExtraSeeds`.
- `apisdkgen.Generate(apis, schemas)` and `apisdkgen.Verify(apis, schemas)` process every API
  and storage schema and return all failures together. Replace your own loops with them.
- Generated files start with `Code generated by apisdkgen. DO NOT EDIT.`. Regenerate, and
  update the documentation that names `gen-api-sdk`.
- Errors from storage specification validation now include the schema path.
- `apispec.Config.SDKPackagePaths` is now a `[]string`. Replace
  `map[string]struct{}{reflect.TypeFor[T]().PkgPath(): {}}` with
  `[]string{reflect.TypeFor[T]().PkgPath()}`.
