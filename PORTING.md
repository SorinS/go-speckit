# Porting spec-kit (Python) → Go

Faithful 1:1 port of `~/Dev/Python/spec-kit.git` (`src/specify_cli/`, ~34k LOC, 112 files)
to Go as a **drop-in replacement** for the `specify` CLI.

- Module: `github.com/sorins/go-speckit`
- Binary: `specify` (`cmd/specify`)
- CLI framework: **cobra**
- Reference oracle (Python tool) installed in scratchpad venv; golden outputs in `testdata/golden/`.
- Data assets (templates, commands, scripts, extensions, presets, workflows) are **embedded
  verbatim** via `go:embed` under `internal/assets/core_pack/` — not rewritten.

## Package mapping (Python → Go)

| Python | Go package |
|---|---|
| `__init__.py` (app/root) | `internal/cli` (root.go) + `cmd/specify` |
| `_console.py` | `internal/console` (banner, StepTracker, arrow-select) |
| `_utils.py` | `internal/util` |
| `_assets.py` | `internal/assets` (go:embed core_pack) |
| `_agent_config.py` | `internal/agents` (config derived from registry) |
| `_init_options.py` | `internal/initoptions` |
| `_invocation_style.py` | `internal/agents/invocation.go` |
| `_version.py` (self check/upgrade) | `internal/version` |
| `_github_http.py` | `internal/githubhttp` |
| `agents.py` | `internal/agents` |
| `shared_infra.py` | `internal/sharedinfra` |
| `catalogs.py` | `internal/catalogs` |
| `commands/init.py` | `internal/cli/init.go` |
| `commands/bundle/` | `internal/cli/bundle` |
| `integrations/` | `internal/integrations` |
| `integration_*.py` | `internal/integrations/...` |
| `workflows/` | `internal/workflows` |
| `bundler/` | `internal/bundler` |
| `presets/` | `internal/presets` |
| `extensions/` | `internal/extensions` |
| `authentication/` | `internal/authentication` |

## CLI surface (must match)
`init`, `check`, `version`, `self` (check/upgrade), `extension`, `integration`, `preset`,
`bundle`, `workflow`. Root shows banner when invoked with no subcommand.

## Phases / status
- [x] P0 Foundation: go.mod, git, dirs, embed core_pack (63 files), reference oracle + goldens
- [~] P1 Leaf utils: version ✓, invocation ✓, initoptions/util/githubhttp pending
- [~] P2 Console/UI: banner ✓ (exact parity), StepTracker ✓, Panel/markup ✓; arrow-select (raw input) pending
- [x] P3 Integration framework: Integration interface + Base + 4 format bases (scaffolding logic) ✓;
      20 per-agent overrides + 14 pure-config via NewFromMeta ✓; instance registry (For/All).
- [x] P4 Core commands: version ✓, check ✓, workflow ✓ (full command group).
- [x] P5 init ✓: shared_infra install, agent scaffolding, init-options, integration.json, workflow install,
      constitution, next-steps. SelectWithArrows (raw TTY). BYTE-PARITY verified vs golden (only known
      diff: speckit.manifest.json key order — Go embed sorts vs Python fs-order; functionally irrelevant).
- [x] P7 Workflows ✓: engine, expressions, 11 step types, catalog, command group.
- [~] P6 Integration mgmt commands + auth + self + catalogs (Phase 6A in progress).
- [ ] P8 Bundler: models, services (resolver/installer/packager/conflict/validator), commands (Phase 6C).
- [ ] P9 Presets + Extensions commands (Phase 6B).
- [~] P10 Authentication: github, azure_devops, http, config (Phase 6A in progress).
- [~] P11 self check/upgrade — check ported; upgrade adapted for Go binary distribution (Phase 6A).

### Verified parity so far
- version --features --json, no-args banner, version panel: exact.
- `specify init` scaffold trees for 17 agents across all 4 formats + copilot/hermes bespoke: byte-for-byte
  (sole exception: internal shared-manifest key ordering, documented above).
- Automated: internal/integrations/parity_test.go, internal/cli/init_parity_test.go.

- [x] P6 Integration mgmt + auth + self + catalogs (6A) ✓
- [x] P9 Extensions + Presets modules & command groups (6B) ✓; init --preset wired ✓
- [x] P8 Bundler subsystem + bundle command group (6C) ✓
- [x] ALL 9 top-level command groups implemented — no stubs remain.

### Verified parity (comprehensive)
- `specify init` scaffold trees: **32/32 testable agents byte-for-byte identical** to Python
  (all formats + all per-agent overrides), modulo the documented speckit.manifest.json key-order.
- init --preset lean: byte-identical. version --features --json / banner / version panel: exact.

### Remaining (Phase 7 cleanup)
- [~] Shared internal/pyyaml emitter to fix extensions.yml byte-parity (yaml.v3 sequence-indent +
      hook-event ordering vs PyYAML). In progress.
- [ ] Optional: CLI help-text cosmetic parity (cobra vs Rich/Typer decorative panels).
- [ ] speckit.manifest.json files-key order: cosmetic (Go embed sorts vs Python fs-order); leave sorted.

## Parity testing
`testdata/golden/` holds reference outputs. Compare Go output against Python tool for:
version/help text, `init` scaffolded trees (per agent × script-type × skills flag),
integration registry metadata, workflow catalog.
