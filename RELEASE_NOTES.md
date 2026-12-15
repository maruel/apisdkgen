# Pending apisdkgen release notes

- A `SpecialTypes` entry whose `JSONSchema` repeats a member name or holds invalid UTF-8 now fails
  validation. v0.5.0 copied such a schema into OpenAPI documents and storage schemas. Remove the
  duplicate member.
- Go doc links in the Go comments that SDK and OpenAPI documentation copy,
  such as `[*InputExtension]` or `[Usage.FinishReason]`, become code spans
  without the `*`: `` `InputExtension` ``. They showed as literal brackets,
  which KDoc and Markdown read as reference links. Regenerate the SDKs.
- A string constant declared alone, `const StateFirst State = "first"`, keeps
  its doc comment in the generated SDKs. Only constants in a `const ( … )`
  block had one.
