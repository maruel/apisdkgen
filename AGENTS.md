# apisdkgen

Install Go, Python 3.12 or later and uv. Run scripts with `python3` and ruff with `uv run --locked`.

Independent Go generator of API SDKs and storage schemas. Keep project-specific CLI entry points in consumer repositories. Run `make fix`, `make verify`, and `make test` after changes. Do not import consumers from this module; specifications and output paths belong to them.

Mandatory: Run `make git-hooks` to install git hooks before making any change.

When a change affects SDK users or API consumers, record the outcome and any upgrade
steps in [RELEASE_NOTES.md](RELEASE_NOTES.md) in the same change.

## File index

[AGENTS_INDEX.md](AGENTS_INDEX.md) maps source files to their topics; nested
`AGENTS_INDEX.md` files cover large subdirectories. Read it to choose which files to open
before you list directories or search the repository.
