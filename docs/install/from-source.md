# Installing from Source

`go-speckit` is a single, statically-linked Go binary named `specify`. There is
no runtime interpreter and no package manager to configure — you build the
binary once and put it on your `PATH`.

> **Prerequisites:** [Go 1.26+](https://go.dev/dl/) and [Git](https://git-scm.com/downloads).
> Git is only required at runtime when the git extension is enabled.

## Clone and build

```bash
git clone https://github.com/sorins/go-speckit.git
cd go-speckit

# Build the native binary into ./bin/specify
make build

# ...or install it onto your PATH (defaults to ~/.local/bin)
make install
# Override the location with PREFIX:
make install PREFIX=/usr/local
```

`make install` runs `go build` under the hood, so it works anywhere the Go
toolchain is available. Make sure the target directory (e.g. `~/.local/bin`) is
on your `PATH`.

## Install with `go install`

If you have the Go toolchain configured with `$GOBIN`/`$GOPATH/bin` on your
`PATH`, you can install directly:

```bash
go install github.com/sorins/go-speckit/cmd/specify@latest
```

The resulting binary is named `specify`.

## Verify

```bash
specify version
specify check     # verify which coding-agent CLIs are installed
```

## Initialize a project

```bash
specify init <PROJECT_NAME> --integration copilot
```

Scaffolding uses assets bundled into the binary (`go:embed`), so no network
access is required — see [Air-Gapped Installation](air-gapped.md).

## Next steps

Head to the [Quick Start](../quickstart.md) to run your first Spec-Driven
Development workflow.
