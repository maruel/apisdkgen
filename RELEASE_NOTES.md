# Pending apisdkgen release notes

- The TypeScript client validates every JSON response, as it did SSE payloads: a response with a missing required field or a value of the wrong type rejects the call with a `TypeError` that names the field, such as `missing required field: Turn.startedAt`. Such a response used to reach the caller, with `undefined` in the field. A validated response holds only the fields that the SDK declares.
- TypeScript: a custom type with `TSSource` in a JSON response now needs `TSValidate`, and a recursive slice or map type in one is rejected, as in SSE payloads.
- Swift: a one-shot stream, such as `events()`, ends with a `DecodingError` at an event it cannot decode, as its `Reconnecting` variant did. It used to skip the event silently.
- Kotlin and Swift reject a value of a `Discriminated` type that lacks the payload of its `kind`, as TypeScript did: Kotlin throws a `SerializationException` and Swift a `DecodingError.keyNotFound`. An unknown kind still decodes. Kotlin also rejects it when code constructs the value, so test fixtures must set the payload.
- An `omitempty` payload of a `Discriminated` type that can encode as an empty value is rejected for every language, not only TypeScript. Use `omitzero`.
