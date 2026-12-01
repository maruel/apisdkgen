# Pending apisdkgen release notes

- Regenerated TypeScript, Kotlin, and Swift clients send `X-Request-ID` on every call and
  `Idempotency-Key` on methods other than GET and HEAD. Callers can supply their own values.
  If you serve browser clients across origins, allow both headers in your CORS configuration
  before deploying regenerated clients.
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
- New package `apitime` holds times and durations with millisecond precision. In JSON and query
  parameters they are a number of seconds, such as `1700000000.123`; in TOML, a number of
  seconds such as `timeout = 1.5`. SDK DTOs reject `time.Time` and `time.Duration`: use
  `apitime.Time` and `apitime.Duration`, convert with `FromTime`, `AsTime`, `FromDuration`, and
  `AsDuration`, drop `SpecialTypes` entries for `time.Time`, and regenerate. TypeScript clients
  use `Date` and seconds, Kotlin `kotlin.time.Instant` and `Duration`, and Swift `Date` and
  `TimeInterval`. The wire changes from strings to numbers; acknowledge it in each released API
  version with `AcceptBreaks`. Storage rejects `time.Duration` and reads `time.Time` only where
  the previous tag already stores it; a new storage version uses the `apitime` types. Encode
  TOML with `toml.NewEncoder(w).EnableMarshalerInterface()` so that it writes numbers.
- `validate.gen.ts` declares only the helpers its SSE validators use, so it compiles under
  `noUnusedLocals`.
- `apispec.Config.AcceptBreaks` lets an API version take an intentional break: name the baseline
  tag and the exact break messages that the compatibility check prints. The check fails on an
  unlisted break or on a listed break that no longer occurs. It ignores the list whenever the tag
  is not the baseline, including a mistyped tag; delete the list once a newer tag is the
  baseline. Storage schemas have no such list; ship a new storage version instead.
