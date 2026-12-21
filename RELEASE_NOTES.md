# Pending apisdkgen release notes

- Building now requires Go 1.27.5 or later.
- `apidto.FromTime`, `apidto.Now`, and `apidto.FromDuration` round to the
  nearest millisecond, as reading does, instead of truncating. A converted time
  may be up to half a millisecond after the original.
- A storage schema in an unreleased `v<N>` directory now fails while a lower
  version released in the previous tag is gone from the work tree: a new
  storage version is a copy of the released one, not a rename. Remove the old
  version only after a release ships its successor. Set
  `apispec.Storage.Cache` for data that readers discard on a version mismatch.
- Compatibility checks accept a field or response that moves from an inline
  schema into a named type that admits the same values, such as a `string`
  field becoming `type Kind string`.
- Compatibility checks compare types, no longer their constraints, in API
  requests, API responses, and storage. Adding, tightening, or loosening an
  enum, a length, a pattern, a string format, numeric bounds or sizes, or limits
  on items and map keys does not break. Remove such entries from
  `AcceptBreaks`. If a server starts to reject values it accepted, or stored
  values exceed the new limits, ship a new version yourself. A removed enum
  value and a changed type, such as `map[string]T` becoming `map[int64]T`,
  still break.
- A storage schema below a released version, such as a restored `data/v3`
  beside a released `data/v4`, may hold `time.Time`.
- Regenerate TypeScript, Kotlin, and Swift SDKs to send `Accept: application/json`
  on unary calls and `Content-Type: application/json` when sending a JSON
  payload. Header arguments override these values case-insensitively.
- OpenAPI now documents HTTP 406 on every route by default and HTTP 415
  on routes with a request body (`Req`). Audit existing routes before
  regenerating OpenAPI. Set `SkipContentNegotiation: true` in each
  `apispec.Route` that does not enforce negotiation. If you used the
  unreleased `NegotiateContent: true` field, remove it.
- To enforce negotiation on the server, call `apidto.Negotiate` after
  authorization and before dispatch. Clients should send a supported
  `Content-Type` on payloads and include an offered success media type in
  `Accept` to avoid 415 and 406 responses. Missing headers retain the first offered format.
  HTTP parameter names containing stars are literal, and quoted parameter
  values honor HTTP backslash escapes.
