# Pending apisdkgen release notes

- The TypeScript client validates every JSON response, as it did SSE payloads: a response with a missing required field or a value of the wrong type rejects the call with a `TypeError` that names the field, such as `missing required field: Turn.startedAt`. Such a response used to reach the caller, with `undefined` in the field. A validated response holds only the fields that the SDK declares.
- TypeScript: a custom type with `TSSource` in a JSON response now needs `TSValidate`, and a recursive slice or map type in one is rejected, as in SSE payloads.
