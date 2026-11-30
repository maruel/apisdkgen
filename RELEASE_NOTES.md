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
