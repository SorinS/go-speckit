# Prebuilt Binaries

Because `specify` is a single static binary with no runtime dependencies, you
can build (or download) a binary for a target platform and simply run it — no
interpreter, virtual environment, or package manager required.

## Cross-compile all platforms

From a checkout of the repository:

```bash
make all
```

This produces stripped, static binaries under `bin/` for every supported
platform:

| Platform        | Artifact                          |
| --------------- | --------------------------------- |
| linux/amd64     | `bin/specify.linux-amd64.bin`     |
| linux/arm64     | `bin/specify.linux-arm64.bin`     |
| windows/amd64   | `bin/specify.windows-amd64.exe`   |
| darwin/amd64    | `bin/specify.darwin-amd64.bin`    |
| darwin/arm64    | `bin/specify.darwin-arm64.bin`    |

Build a single target instead with, for example:

```bash
make build-linux-amd64
```

## Install a binary

Copy the binary for your platform onto your `PATH` and rename it to `specify`:

```bash
install -m 0755 bin/specify.darwin-arm64.bin ~/.local/bin/specify
specify version
```

The binaries are built with `CGO_ENABLED=0`, so they are fully static and can be
copied to any machine of the same OS/arch — including minimal container images
and air-gapped hosts.

## Next steps

See [Air-Gapped Installation](air-gapped.md) for transferring a binary to a
disconnected environment, or the [Quick Start](../quickstart.md) to begin.
