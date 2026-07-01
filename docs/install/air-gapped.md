# Enterprise / Air-Gapped Installation

The Go port makes air-gapped installation trivial: `specify` is a **single
static binary** with **no runtime dependencies**, and all scaffolding assets
(templates, scripts, workflows, bundled extensions and presets) are compiled
into the binary via `go:embed`. There is no PyPI, no wheel bundle, and no
dependency resolution to reproduce on the target.

## Step 1: Build on a connected machine

Build a binary for the same OS/arch as the air-gapped target (see
[Prebuilt Binaries](prebuilt.md)):

```bash
git clone https://github.com/sorins/go-speckit.git
cd go-speckit
make build-linux-amd64   # or the target you need; see `make help`
```

Alternatively, `make all` cross-compiles every supported platform at once.

## Step 2: Transfer the binary

Copy the single binary (e.g. `bin/specify.linux-amd64.bin`) to the target
machine via USB, network share, or other approved transfer method. That one
file is the entire installation.

## Step 3: Install on the air-gapped machine

```bash
install -m 0755 specify.linux-amd64.bin /usr/local/bin/specify
specify version
```

## Step 4: Initialize a project

No network access is required — bundled assets are used by default:

```bash
specify init my-project --integration copilot
```

> **Windows note:** Offline scaffolding requires PowerShell 7+ (`pwsh`), not
> Windows PowerShell 5.x (`powershell.exe`). Install from https://aka.ms/powershell.

## Git Credential Manager on Linux

If you're having issues with Git authentication on Linux, you can install Git
Credential Manager:

```bash
#!/usr/bin/env bash
set -e
echo "Downloading Git Credential Manager v2.6.1..."
wget https://github.com/git-ecosystem/git-credential-manager/releases/download/v2.6.1/gcm-linux_amd64.2.6.1.deb
echo "Installing Git Credential Manager..."
sudo dpkg -i gcm-linux_amd64.2.6.1.deb
echo "Configuring Git to use GCM..."
git config --global credential.helper manager
echo "Cleaning up..."
rm gcm-linux_amd64.2.6.1.deb
```
