# Pending apisdkgen release notes

- A `SpecialTypes` entry whose `JSONSchema` repeats a member name or holds invalid UTF-8 now fails
  validation. v0.5.0 copied such a schema into OpenAPI documents and storage schemas. Remove the
  duplicate member.
