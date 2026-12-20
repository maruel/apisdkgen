# Format, verify, and test the standalone API SDK generator.
.DEFAULT_GOAL := help
.DELETE_ON_ERROR:

GCL := custom-gcl$(if $(filter Windows_NT,$(OS)),.exe)

.PHONY: fix git-hooks help test test-deps update-golden verify

help:
	@printf '  %-14s - %s\n' 'make verify' 'Run the static checks'
	@printf '  %-14s - %s\n' 'make test' 'Run Go and generated TypeScript, Kotlin, and Swift tests'
	@printf '  %-14s - %s\n' 'make test-deps' 'Install pinned SDK test dependencies'
	@printf '  %-14s - %s\n' 'make update-golden' 'Regenerate golden expectations and run the tests'
	@printf '  %-14s - %s\n' 'make fix' 'Apply lint fixes, format source, and refresh the file index'
	@printf '  %-14s - %s\n' 'make git-hooks' 'Install Git hooks'

# Build the linter with its plugins.
$(GCL): .custom-gcl.yml Makefile go.mod
	@version=$$(go list -m -f '{{.Version}}' github.com/golangci/golangci-lint/v2) && \
		go tool golangci-lint custom --version "$$version"

fix: $(GCL)
	@go mod tidy
	@# The standalone fixer can move methods across files.
	@go run github.com/maruel/methodfilecheck/cmd/methodfilecheck@$$(awk '/maruel\/methodfilecheck$$/ {getline; print $$2}' .custom-gcl.yml) -fix ./...
	@./$(GCL) run --show-stats=false --fix ./...
	@./$(GCL) fmt
	@uv run --locked ruff check --quiet --fix scripts
	@uv run --locked ruff format scripts >/dev/null
	@go tool shfmt -w $$(git ls-files '*.sh' 'scripts/hooks/*')
	@python3 scripts/update_agents_file_index.py

# custom-gcl run also checks the gofmt and goimports formatters configured in
# .golangci.yml.
verify: $(GCL)
	@go tool release check
	@go mod tidy -diff
	@go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
	@./$(GCL) config verify
	@./$(GCL) run --show-stats=false ./...
	@uv run --locked ruff check --quiet scripts
	@uv run --locked ruff format --check --quiet scripts
	@go tool shfmt -d $$(git ls-files '*.sh' 'scripts/hooks/*')
	@python3 scripts/lint_binaries.py
	@python3 scripts/update_agents_file_index.py --check

test-deps:
	@python3 scripts/install_test_deps.py

test: test-deps
	go test ./...

# Only the root package defines -update.
update-golden: test-deps
	go test -count=1 . -update
	go test -count=1 $$(go list -f '{{if ne .ImportPath .Module.Path}}{{.ImportPath}}{{end}}' ./...)

git-hooks:
	@./scripts/install-git-hooks.sh
