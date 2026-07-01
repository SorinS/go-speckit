# Local Development Guide

This guide shows how to iterate on the `specify` CLI locally. `go-speckit` is a
faithful Go port of [GitHub Spec Kit](https://github.com/github/spec-kit); the
authoritative build/test conventions live in [`CLAUDE.md`](../CLAUDE.md) and the
phase history in [`PORTING.md`](../PORTING.md).

> Scripts have both Bash (`.sh`) and PowerShell (`.ps1`) variants. The CLI
> auto-selects based on OS unless you pass `--script sh|ps`.

## 1. Prerequisites

- [Go 1.26+](https://go.dev/dl/). On macOS with Homebrew, Go lives at
  `/opt/homebrew/bin` — put it on your `PATH` first:
  ```bash
  export PATH="/opt/homebrew/bin:$PATH"
  ```

## 2. Clone and Switch Branches

```bash
git clone https://github.com/sorins/go-speckit.git
cd go-speckit
git checkout -b your-feature-branch
```

## 3. Run the CLI Directly (Fastest Feedback)

Run straight from source without installing:

```bash
go run ./cmd/specify --help
go run ./cmd/specify init demo-project --integration claude --ignore-agent-tools --script sh
```

## 4. Build and Install

```bash
make build      # -> bin/specify
make install    # -> ~/.local/bin/specify (override with PREFIX=...)

# or point make run at the native binary
make run ARGS="init demo --integration copilot --ignore-agent-tools --script sh"
```

Run `make help` to see every target.

## 5. Test, Vet, Format

```bash
make test        # go test ./...
make test-race   # with the race detector
make vet         # go vet ./...
make fmt         # gofmt -w -s
make fmt-check   # verify formatting (CI gate)
make check       # fmt-check + vet + test + test-race (full suite)
```

## 6. Byte-Parity Testing

This port's standard is **byte-for-byte output parity** with the reference
Python tool. Automated parity tests compare the Go output against captured
golden fixtures under `testdata/golden/`:

```bash
make parity      # runs the *Parity tests across integrations/cli/extensions
```

To diff against the *live* Python tool, install the reference oracle and compare
manually:

```bash
make parity-oracle          # installs the Python spec-kit into /tmp/uvenv
# then diff Go vs Python output for the same command, e.g.:
/tmp/uvenv/bin/specify init a --integration claude --script sh --ignore-agent-tools
go run ./cmd/specify        init b --integration claude --script sh --ignore-agent-tools
diff -r a/.specify b/.specify   # normalize timestamps in *.manifest.json / workflow-registry.json
```

Keep the Python repo (`~/Dev/Python/spec-kit.git`) pristine — it is the
read-only source of truth you diff against.

## 7. Project Layout

```
cmd/specify/        binary entry point
internal/
  cli/              cobra root + init/version/check/self + command wiring
  console/          banner, StepTracker, Panel, markup, arrow selector
  agents/           integration registry metadata (registry_data.go is GENERATED)
  assets/           go:embed of core_pack (templates, scripts, extensions, presets, workflows)
  integrations/     Integration interface + Base + format bases + per-agent overrides
  registrar/        command/skill rendering + registration
  sharedinfra/      .specify scripts+templates install
  workflows/        engine, catalog, steps, `workflow` command group
  extensions/ presets/ bundler/   subsystems + their command groups
  authentication/ catalogs/ pyyaml/   auth, catalog stack, PyYAML-faithful emitter
  util/ initoptions/ version/ githubhttp/   leaf helpers
testdata/golden/    reference outputs captured from the Python tool
```

See [`CLAUDE.md`](../CLAUDE.md) for the porting conventions (Python-origin
comments, the no-inheritance `Integration` interface, embedded assets, byte-exact
serialization).

## 8. Scaffold a Built-In Integration

Create the skeleton for a new built-in integration:

```bash
specify integration scaffold my-agent --type markdown
specify integration scaffold my-agent --type toml
specify integration scaffold my-agent --type yaml
specify integration scaffold my-agent --type skills
```

The scaffold does not register the integration automatically — review the
generated files, then add the per-agent override (if any) under
`internal/integrations/<key>.go` and its `init()` → `RegisterOverride` call.
Integration metadata lives in `internal/agents` (`registry_data.go` is
generated from the reference registry — do not hand-edit).

## 9. Testing Script Permission Logic

After running an `init`, check that shell scripts are executable on POSIX systems:

```bash
ls -l .specify/scripts/bash | grep .sh
# Expect owner execute bit (e.g. -rwxr-xr-x)
```

On Windows you will instead use the `.ps1` scripts (no chmod needed).

## 10. Using a Temporary Workspace

When testing `init --here` in a dirty directory, create a temp workspace:

```bash
mkdir /tmp/spec-test && cd /tmp/spec-test
go run /path/to/go-speckit/cmd/specify init --here --integration claude --ignore-agent-tools --script sh
```

## 11. Modules and Cleanup

```bash
make mod-tidy    # go mod tidy
make mod-verify  # verify + ensure go.mod/go.sum are tidy (CI gate)
make clean       # remove bin/ and clear the build cache
```

## 12. Common Issues

| Symptom | Fix |
|---------|-----|
| `command not found: go` | `export PATH="/opt/homebrew/bin:$PATH"` (or install Go 1.26+) |
| Scripts not executable (Linux) | Re-run init or `chmod +x .specify/scripts/bash/*.sh` |
| Git commands unavailable | Install the git extension with `specify extension add git` |
| Wrong script type downloaded | Pass `--script sh` or `--script ps` explicitly |
| A parity test fails | Re-capture the golden from the Python oracle only if the Python behavior genuinely changed; otherwise fix the Go output |
| TLS errors on corporate network | Configure your environment's certificate store or proxy. The `--skip-tls` flag is deprecated and has no effect. |

## 13. Next Steps

- Run through the [Quick Start](quickstart.md) using your modified CLI
- Run `make check` and `make parity` before opening a PR
