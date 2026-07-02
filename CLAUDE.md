# go-speckit — Claude Code guide

Faithful **1:1 Go port** of the Python **spec-kit** CLI (GitHub Spec Kit). The goal is a
**drop-in replacement** for the `specify` command: byte-for-byte output parity is the standard,
not just functional equivalence.

- Module: `github.com/sorins/go-speckit` · Go 1.26 · binary: `specify` (`cmd/specify`)
- Reference (source of truth, **read-only, never modify**): `~/Dev/Python/spec-kit.git`
  (`src/specify_cli/`, ~34k LOC Python).
- Status & phase history: see `PORTING.md`.

## Build / test / run

```sh
# Go lives here; put it on PATH first (not on the default PATH):
export PATH="/opt/homebrew/bin:$PATH"

go build ./...                      # build everything
go test ./...                       # run all tests (incl. parity tests)
go vet ./...
gofmt -l .                          # should be empty (except generated registry_data.go)

go build -o /tmp/specify ./cmd/specify   # build the binary
/tmp/specify --help
/tmp/specify init myproj --integration claude --script sh --ignore-agent-tools
```

## Layout

```
cmd/specify/                 main entry (thin; delegates to internal/cli)
internal/
  cli/                       cobra root + init/version/check/self commands, command wiring (stubs.go)
  console/                   Rich-style banner, StepTracker, Panel, markup, SelectWithArrows (raw TTY)
  agents/                    integration registry METADATA (registry_data.go is GENERATED) + AGENT_CONFIG
  assets/                    go:embed of core_pack (templates, commands, scripts, extensions, presets, workflows)
  integrations/              Integration interface + Base + 4 format bases + 20 per-agent overrides + factory/registry
    manifest/ state/ catalog/ commands/   per-integration manifest, state/status, catalog, `integration` cmd group
  registrar/                 CommandRegistrar (frontmatter, command/skill rendering, register/unregister)
  sharedinfra/               .specify scripts+templates install, shared manifest, refresh policy
  workflows/                 engine, catalog, base + 11 step types (steps/), `workflow` cmd group
    expressions/             workflow expression/condition evaluator
  extensions/  presets/      subsystems + `extension` / `preset` cmd groups
  bundler/                   models, lib, services, commands_impl + `bundle` cmd group
  authentication/            GitHub + Azure DevOps auth, http open_url (OpenURL hook for catalogs)
  catalogs/                  shared catalog-stack base
  pyyaml/                    PyYAML-faithful block emitter (SafeDump) — for byte-exact YAML output
  util/ initoptions/ version/ githubhttp/   leaf helpers
testdata/golden/             reference outputs captured from the Python tool (parity targets)
```

## Conventions (important for faithful porting)

- **Every Go file cites its Python origin** in a doc comment (e.g. `// ports src/specify_cli/_utils.py`).
- **No inheritance in Go**: Python's `IntegrationBase` + format subclasses → a Go `Integration`
  interface + `Base` struct + format-base structs. Methods needing virtual dispatch (e.g. `Setup`
  calling `CommandFilename`) take an explicit `self Integration` arg. Per-agent overrides live in
  `internal/integrations/<key>.go` and self-register via `init()` → `RegisterOverride`.
- **Data assets are embedded, not rewritten** — read them through `assets.CorePack()` (an `fs.FS`),
  not the OS filesystem. `core_pack/` mirrors the Python wheel's force-include layout.
- **Byte-exact serialization**: JSON manifests/configs and YAML files are emitted to match Python
  (`json.dumps(indent=2)`, insertion-ordered keys, PyYAML block style). Use `internal/pyyaml.SafeDump`
  for YAML that must match PyYAML (yaml.v3 differs: it indents sequences and sorts keys). Preserve
  key order and escaping exactly.
- **Rich rendering** is applied only on a TTY (matches Rich stripping ANSI when piped).

## Verifying parity (how to check a change didn't drift)

Install the reference Python tool once (needs Python 3.13 + `uv`):
```sh
uv venv --python 3.13 /tmp/uvenv && uv pip install --python /tmp/uvenv/bin/python ~/Dev/Python/spec-kit.git
```
Then diff Go output vs `/tmp/uvenv/bin/specify` for the same command. `init` is the primary target:
run both `init ... --integration <agent> --script sh --ignore-agent-tools` in temp dirs (with an
isolated `HOME`) and diff the `.specify/` trees, normalizing timestamps
(`installed_at`/`updated_at`). Automated parity tests: `internal/integrations/parity_test.go`,
`internal/cli/init_parity_test.go`, `internal/extensions/extyml_parity_test.go`.

## Known deviations (intentional / documented)

- `.specify/integrations/speckit.manifest.json` — the `files` map **key ordering** differs (Go
  `embed.FS` enumerates sorted; Python used non-deterministic `rglob`/`iterdir` order). Keys and
  hashes are identical; order is functionally irrelevant.
- **Rich table/panel/help wrapping** — Rich wraps to 80 columns when piped; the Go renderers use
  full width. The **data is identical**; only visual wrapping differs (e.g. `integration list`,
  cobra help vs Typer/Rich help panels). Not yet matched (cosmetic, high-effort).
- `self upgrade` — the upgrade *mechanism* is adapted for a Go binary (Python upgrades a pip/uv
  install); `self check` behavior is faithful.

## Platform support

Primary targets are **macOS and Linux** (amd64/arm64), verified end-to-end. **Windows** compiles,
links, and runs (`make build-windows-amd64` → a PE32+ exe), and the Windows-specific runtime paths
are handled — `chmod` no-ops, default script type is `ps`, manifest keys are `filepath.ToSlash`'d
so scaffold output stays byte-identical, and ANSI colors are enabled via
`ENABLE_VIRTUAL_TERMINAL_PROCESSING` (`internal/console/vt_windows.go`). Two Windows caveats remain:
the interactive agent/script picker falls back to a **numbered line-input prompt** instead of the
arrow-key selector (raw-mode console input is Unix-only — see the `//go:build` split across
`internal/console/tty_*.go` and `select_raw_*.go`), and symlink-based command registration
(extension `link_outputs` / dev mode) needs Windows Developer Mode. Windows is **not
hardware-tested** — no Windows CI/machine was available during the port.

## Gotchas

- `go` is at `/opt/homebrew/bin` — export PATH first or invoke it absolutely.
- `internal/agents/registry_data.go` is **generated** from the Python registry; don't hand-edit —
  regenerate if the 34-integration metadata changes.
- Tests that scaffold must use a hermetic `HOME` (`t.Setenv`) — some integrations (e.g. `hermes`)
  write to `~/.hermes`. On macOS resolve `t.TempDir()` symlinks (`/var`→`/private/var`) before
  comparing against a manifest's resolved project root.
