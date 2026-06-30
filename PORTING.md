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
- [x] P3 Integration registry: 34 integration configs + AGENT_CONFIG (generated, faithful). Base-class
      behavior (Markdown/Toml/Yaml/Skills scaffolding logic) pending in P5/P6.
- [~] P4 Core commands: version ✓ (incl. --features --json, exact parity), check ✓; self/extension/
      integration/preset/bundle/workflow stubbed with faithful help text
- [ ] P5 init: assets install (shared_infra), agent scaffolding, init-options
- [ ] P6 Integration mgmt commands (add/switch/upgrade/use/info/status/migrate)
- [ ] P7 Workflows: engine, expressions, 11 step types, catalog, commands
- [ ] P8 Bundler: models, services (resolver/installer/packager/conflict/validator), commands
- [ ] P9 Presets + Extensions commands
- [ ] P10 Authentication: github, azure_devops, http, config
- [ ] P11 self check/upgrade (rethink upgrade for Go binary distribution)
- [ ] P12 Parity verification: golden-file diffs of `init` output trees per flag matrix

## Parity testing
`testdata/golden/` holds reference outputs. Compare Go output against Python tool for:
version/help text, `init` scaffolded trees (per agent × script-type × skills flag),
integration registry metadata, workflow catalog.
