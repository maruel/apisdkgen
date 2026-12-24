# File index

Generated from first-line comments by `scripts/update_agents_file_index.py`. Do not edit below the heading.

- `.custom-gcl.yml`: Build the golangci-lint binary with the shared project linters.
- `.github/workflows/ci.yml`: Verify the standalone Go SDK generator on pushes and pull requests.
- `.github/workflows/release-start.yml`: Publish the Go module through the shared maruel/release workflow after push CI.
- `.golangci.yml`: Static analysis and formatting rules for the Go code.
- `AGENTS.md`: apisdkgen
- `Makefile`: Format, verify, and test the standalone API SDK generator.
- `README.md`: apisdkgen - Go API and storage contract generator
- `RELEASE_NOTES.md`: Pending apisdkgen release notes
- `apidto/apidto.go`: Shared contract types: millisecond Time and Duration, JSON/TOML/text codecs, ErrorResponse, request IDs
- `apidto/apidto_test.go`: Tests for the millisecond JSON, text and TOML codecs and the time package conversions.
- `apidto/error.go`: REST API error format, the server error that produces it, and the request ID middleware.
- `apidto/error_test.go`: Tests for the error response wire format and the server error.
- `apidto/negotiation.go`: HTTP request and success response media type negotiation.
- `apidto/negotiation_test.go`: HTTP fixtures for independent request and success response media type negotiation.
- `apisdkgen.go`: Generator entry point: Generate, Verify, TypeScript/Kotlin/Swift SDKs, OpenAPI, release compatibility checks
- `apisdkgen_test.go`: Tests for package generation, validation, verification, and release compatibility.
- `apispec/apispec.go`: Spec types: Config, Route, SSEEvent, error codes, SpecialType, Storage, encoding/json/v2 field rules
- `apispec/apispec_test.go`: Tests for API and storage specification validation.
- `compat.go`: API and storage schema comparison with the release in the previous Git tag.
- `compat_test.go`: Tests for OpenAPI compatibility rules and the previous-tag baseline.
- `docregistry.go`: Documentation registry and SDK output generation methods.
- `docregistry_test.go`: Tests for generated client behavior and JSON field selection.
- `genconfig.go`: SDK generation configuration and configured type helpers.
- `openapi.go`: OpenAPI 3.2 document generation for each API version.
- `pyproject.toml`: Locked Python development tools and repository script checks.
- `routedef.go`: Route definition and generated client method emitters.
- `scripts/check-staged.sh`: Checks staged Go and shell files without validating a different worktree snapshot.
- `scripts/install-git-hooks.sh`: Configures this checkout to run the repository's versioned Git hooks.
- `scripts/install_test_deps.py`: Install pinned compiler and runtime dependencies for generated SDK tests.
- `scripts/lint_binaries.py`: Lint git-tracked files for unexpected binary data and executable files.
- `scripts/update_agents_file_index.py`: AGENTS_INDEX.md generation, first-line topic validation
- `storage.go`: Storage schema generation and comparison with the release in the previous Git tag.
- `storage_test.go`: Tests for storage schema generation, verification, and release compatibility.
- `support.go`: Generic typed SDK and API reference generator helpers.
- `support_test.go`: Tests for string constant evaluation and doc link rewriting while loading Go source documentation.
