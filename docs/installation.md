# Installation Guide

> **About this build:** `go-speckit` is a faithful Go port of
> [GitHub Spec Kit](https://github.com/github/spec-kit). It ships the same
> `specify` CLI and produces the same project scaffolding, but as a single
> statically-linked binary with no runtime dependencies.

## Prerequisites

- **Linux, macOS, or Windows** (PowerShell scripts are supported without WSL)
- AI coding agent: [Claude Code](https://www.anthropic.com/claude-code), [GitHub Copilot](https://code.visualstudio.com/), [CodeBuddy CLI](https://www.codebuddy.cn/docs/cli/installation), [Gemini CLI](https://github.com/google-gemini/gemini-cli), [Pi Coding Agent](https://pi.dev), [Oh My Pi](https://www.npmjs.com/package/@oh-my-pi/pi-coding-agent), or any of the 30+ [supported integrations](reference/integrations.md)
- [Go 1.26+](https://go.dev/dl/) — only to build the binary; the resulting binary needs nothing at runtime
- [Git](https://git-scm.com/downloads) _(optional — required only when the git extension is enabled)_

## Installation

`specify` is distributed as source and built into a single binary. Choose one of:

### Build and install from source (recommended)

```bash
git clone https://github.com/sorins/go-speckit.git
cd go-speckit
make install            # builds and installs `specify` into ~/.local/bin
```

Override the destination with `PREFIX` (e.g. `make install PREFIX=/usr/local`).
Make sure the target `bin` directory is on your `PATH`. See the
[Install from Source](install/from-source.md) guide for details, including the
`go install github.com/sorins/go-speckit/cmd/specify@latest` alternative.

### Prebuilt binary

Cross-compile a static binary for any platform and copy it onto your `PATH` —
see [Prebuilt Binaries](install/prebuilt.md).

### Enterprise / Air-Gapped

A single static binary with embedded assets makes offline installs trivial —
see the [Air-Gapped Installation](install/air-gapped.md) guide.

### Specify Integration

Interactive terminals prompt you to choose a coding agent integration during initialization. Non-interactive sessions, such as CI or piped runs, default to GitHub Copilot unless you pass `--integration`.

You can proactively specify your coding agent integration during initialization:

```bash
specify init <project_name> --integration claude
specify init <project_name> --integration gemini
specify init <project_name> --integration copilot
specify init <project_name> --integration codebuddy
specify init <project_name> --integration pi
specify init <project_name> --integration omp
```

### Specify Script Type (Shell vs PowerShell)

All automation scripts have both Bash (`.sh`) and PowerShell (`.ps1`) variants.

Auto behavior:

- Windows default: `ps`
- Other OS default: `sh`
- Interactive mode: you'll be prompted unless you pass `--script`

Force a specific script type:

```bash
specify init <project_name> --script sh
specify init <project_name> --script ps
```

### Ignore Agent Tools Check

If you prefer to get the templates without checking for the right tools:

```bash
specify init <project_name> --integration claude --ignore-agent-tools
```

## Verification

After installation, run the following command to confirm the correct version is installed:

```bash
specify version
```

**Stay current:** Run `specify self check` periodically to learn whether a newer release is available — it is read-only and never modifies your installation. When you are ready to upgrade, follow the [Upgrade Guide](./upgrade.md).

After initialization, you should see the following commands available in your coding agent:

- `/speckit.specify` - Create specifications
- `/speckit.plan` - Generate implementation plans
- `/speckit.tasks` - Break down into actionable tasks
- `/speckit.implement` - Execute implementation tasks
- `/speckit.analyze` - Validate cross-artifact consistency
- `/speckit.clarify` - Identify and resolve ambiguities
- `/speckit.checklist` - Generate quality checklists
- `/speckit.constitution` - Create or update project principles
- `/speckit.converge` - Assess codebase against artifacts and append remaining tasks
- `/speckit.taskstoissues` - Convert tasks to issues

Scripts are installed into a variant subdirectory matching the chosen script type:

- `.specify/scripts/bash/` — contains `.sh` scripts (default on Linux/macOS)
- `.specify/scripts/powershell/` — contains `.ps1` scripts (default on Windows)

## Troubleshooting

### Enterprise / Air-Gapped Installation

See the [Enterprise / Air-Gapped Installation](install/air-gapped.md) guide for transferring a binary to a disconnected environment.

### Git Credential Manager on Linux

If you're having issues with Git authentication on Linux, see the [Air-Gapped Installation guide](install/air-gapped.md#git-credential-manager-on-linux) for Git Credential Manager setup instructions.
