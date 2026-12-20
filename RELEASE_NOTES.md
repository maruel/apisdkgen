# Pending apisdkgen release notes

- Building now requires Go 1.27.5 or later.
- A storage schema in an unreleased `v<N>` directory now fails while a lower
  version released in the previous tag is gone from the work tree: a new
  storage version is a copy of the released one, not a rename. Remove the old
  version only after a release ships its successor. Set
  `apispec.Storage.Cache` for data that readers discard on a version mismatch.
- Compatibility checks accept a field or response that moves from an inline
  schema into a named type that admits the same values, such as a `string`
  field becoming `type Kind string`. A narrower named type still breaks.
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
