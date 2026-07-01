<div align="center">

# go-speckit

**A faithful Go port of [GitHub Spec Kit](https://github.com/github/spec-kit) — the `specify` CLI for Spec-Driven Development.**

Define _what_ to build before building it, with any AI coding agent — as a single static binary.

</div>

---

`go-speckit` is a 1:1 Go port of the Python `spec-kit` CLI, built as a **drop-in
replacement**: it ships the same `specify` command, the same 30+ agent
integrations, workflows, extensions, presets, and bundles, and produces
**byte-for-byte identical** project scaffolding — but as a single
statically-linked binary with no runtime dependencies.

- **Same behavior, no interpreter.** One binary; all scaffolding assets are
  embedded via `go:embed`, so `specify init` works fully offline.
- **Every command group:** `init`, `check`, `version`, `self`, `integration`,
  `extension`, `preset`, `workflow`, `bundle`.
- **Verified parity.** Automated tests diff the Go output against fixtures
  captured from the reference Python tool.

## Install

Requires [Go 1.26+](https://go.dev/dl/):

```bash
git clone https://github.com/sorins/go-speckit.git
cd go-speckit
make install          # installs `specify` into ~/.local/bin
```

Other options — prebuilt binaries, `go install`, air-gapped — are in the
[Installation Guide](docs/installation.md).

## Quick start

```bash
specify init my-project --integration copilot
```

Then, in your AI coding agent, drive the Spec → Plan → Tasks → Implement flow
with the `/speckit.*` commands. See the [Quick Start](docs/quickstart.md).

## Documentation

- [Installation](docs/installation.md) · [Quick Start](docs/quickstart.md) · [Upgrade](docs/upgrade.md)
- [What is Spec-Driven Development?](docs/concepts/sdd.md)
- **Reference:** [Overview](docs/reference/overview.md) · [Core](docs/reference/core.md) · [Integrations](docs/reference/integrations.md) · [Workflows](docs/reference/workflows.md) · [Extensions](docs/reference/extensions.md) · [Presets](docs/reference/presets.md) · [Bundles](docs/reference/bundles.md) · [Authentication](docs/reference/authentication.md)
- **Contributing:** [Local Development](docs/local-development.md) · [`CLAUDE.md`](CLAUDE.md) · [`PORTING.md`](PORTING.md)

## Build & test

```bash
make help        # list all targets
make build       # -> bin/specify
make test        # run the test suite
make parity      # run byte-parity tests vs Python golden fixtures
make check       # fmt-check + vet + test + race
```

## Relationship to upstream

This is an independent Go implementation that tracks the behavior of
[github/spec-kit](https://github.com/github/spec-kit). The Python project remains
the reference for methodology and CLI behavior; this port aims to match its
output exactly. See [`PORTING.md`](PORTING.md) for the port's phase history and
[known deviations](CLAUDE.md#known-deviations-intentional--documented).

## License

MIT — see [LICENSE](LICENSE). This port retains the upstream Spec Kit copyright.
