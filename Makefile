# Format, verify, and test the standalone API SDK generator.
.DEFAULT_GOAL := help
.PHONY: custom-gcl fix git-hooks help test test-deps update-golden verify

help:
	@printf '  %-14s - %s\n' 'make verify' 'Run the static checks'
	@printf '  %-14s - %s\n' 'make test' 'Run Go and generated TypeScript, Kotlin, and Swift tests'
	@printf '  %-14s - %s\n' 'make test-deps' 'Install pinned SDK test dependencies'
	@printf '  %-14s - %s\n' 'make update-golden' 'Regenerate golden expectations and run the tests'
	@printf '  %-14s - %s\n' 'make fix' 'Apply lint fixes, format source, and refresh the file index'
	@printf '  %-14s - %s\n' 'make git-hooks' 'Install Git hooks'

# The custom binary embeds three module plugins. Cache it by build inputs rather
# than mtime: golangci-lint builds it in a fresh temporary module each time.
custom-gcl:
	@set -eu; \
	version=$$(go list -m -f '{{.Version}}' github.com/golangci/golangci-lint/v2); \
	config=$$(sha256sum .custom-gcl.yml | cut -d' ' -f1); \
	key=$$(printf '%s\n' "$$config" "$$version" "$$(go env GOVERSION)" | sha256sum | cut -d' ' -f1); \
	if [ -x custom-gcl ] && [ -f .custom-gcl.sha ] && [ "$$key" = "$$(cat .custom-gcl.sha)" ]; then exit 0; fi; \
	go tool golangci-lint custom --version "$$version"; \
	printf '%s\n' "$$key" > .custom-gcl.sha

fix: custom-gcl
	@# The plugin fixes only within a file; the standalone fixer also moves code
	@# across files. It runs the version .custom-gcl.yml pins.
	@go run github.com/maruel/methodfilecheck/cmd/methodfilecheck@$$(awk '/maruel\/methodfilecheck$$/ {getline; print $$2}' .custom-gcl.yml) -fix ./...
	./custom-gcl run --show-stats=false --fix ./...
	go tool golangci-lint fmt
	@go tool shfmt -w scripts/*.sh scripts/hooks/*
	@python3 scripts/update_agents_file_index.py

verify: custom-gcl
	@go tool release check
	@go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
	./custom-gcl config verify
	./custom-gcl run ./...
	go mod tidy -diff
	go test -run '^$$' ./...
	@files=$$(git ls-files '*.sh' 'scripts/hooks/*'); [ -z "$$files" ] || go tool shfmt -l $$files
	@python3 scripts/lint_binaries.py
	@python3 scripts/update_agents_file_index.py --check
	@git diff --check

test-deps:
	@./scripts/install_test_deps.py

test update-golden: test-deps
	@set -eu; \
	classpath=; \
	while IFS= read -r jar; do classpath="$$classpath$(CURDIR)/.test-deps/$$jar:"; done < "$(CURDIR)/.test-deps/kotlin-jars"; \
	export PATH="$(CURDIR)/.test-deps/node_modules/.bin:$(CURDIR)/.test-deps/bin:$$PATH" \
	APISDKGEN_KOTLIN_CLASSPATH="$${classpath%:}" \
	APISDKGEN_KOTLIN_SERIALIZATION_PLUGIN="$(CURDIR)/.test-deps/kotlin/lib/kotlinx-serialization-compiler-plugin.jar"; \
	if [ "$@" = update-golden ]; then \
		go test -count=1 . -update; \
		packages=$$(go list -f '{{if ne .ImportPath .Module.Path}}{{.ImportPath}}{{end}}' ./...); \
		[ -z "$$packages" ] || go test -count=1 $$packages; \
	else \
		go test -count=1 ./...; \
	fi

git-hooks:
	@./scripts/install-git-hooks.sh
