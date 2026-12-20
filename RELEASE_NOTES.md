# Pending apisdkgen release notes

- Building now requires Go 1.27.5 or later.
- Regenerate TypeScript, Kotlin, and Swift SDKs to send `Accept: application/json`
  on unary calls and `Content-Type: application/json` when sending a JSON
  payload. Header arguments override these values case-insensitively.
- Services can opt in to request and success media type negotiation with
  `apidto.Negotiate` after authorization and before dispatch. Set
  `Route.NegotiateContent` for routes that enforce negotiation and regenerate
  OpenAPI. Callers of those routes should send a supported `Content-Type` on
  payloads and include an offered success media type in `Accept` to avoid
  415 and 406 responses. Missing headers retain the first offered format.
  HTTP parameter names containing stars are literal, and quoted parameter
  values honor HTTP backslash escapes.
