# linuxaid-cli

> **Part of [Linuxaid](https://github.com/obmondo/linuxaid) by [Obmondo](https://obmondo.com)**

[![Ask DeepWiki](https://deepwiki.com/badge.svg)](https://deepwiki.com/Obmondo/linuxaid-cli)

A Linux system management toolkit that automates Puppet-based configuration management and system updates across Obmondo-managed infrastructure. The project provides two command-line applications for initial provisioning and ongoing system maintenance.

## Installation

### Quick Install (Recommended)

The easiest way to install `linuxaid-install` is using the installation script:

```bash
curl -sSL https://raw.githubusercontent.com/Obmondo/linuxaid-cli/main/install.sh | bash
```

This script will:

- Detect your system architecture (amd64, arm64, armv7)
- Download the latest release from GitHub
- Verify the checksum for security
- Install the `linuxaid-install` binary to `/usr/local/bin`
- Automatically run the installation tool

### Build from Source

If you prefer to build from source:

```bash
make build
```

This produces two binaries: `linuxaid-install` and `linuxaid-cli`.

## Applications

### linuxaid-install

Initial system provisioning tool that installs and configures the Puppet agent (openvox-agent). Obmondo customers authenticate with the `TOKEN` environment variable; opensource users can run it without a token.

**Usage:**

```bash
# Obmondo customers
TOKEN='your-token' linuxaid-install --certname web01.example --puppet-server your.openvoxserver.com --environment master

# Opensource users (no token required)
linuxaid-install --certname web01.example --puppet-server your.openvoxserver.com --environment master

# Masterless nodes (e.g. Kubernetes), which run `linuxaid-cli run-openvox --apply` themselves:
# install the openvox agent and write a server-less puppet.conf
linuxaid-install --certname node01.example --masterless
```

### linuxaid-cli

System management CLI for Puppet-managed nodes with commands for automated maintenance operations.

**Commands:**

- `system-update` - Executes distribution-specific package updates with service window coordination
- `run-openvox` - Runs Puppet agent with connectivity checks and status reporting
- `security-scan` - Scans a server once for known vulnerabilities and weak configuration and mails the report; needs no Obmondo account

**Usage:**

```bash
linuxaid-cli system-update --certname web01.example --no-reboot
linuxaid-cli run-openvox --certname web01.example
linuxaid-cli security-scan
```

## Features

- **Automated Puppet Agent Management**: Complete lifecycle management including installation, configuration, and execution
- **Remote Logging**: gRPC-based streaming of command execution output to Obmondo API
- **Service Window Coordination**: Integrates with Obmondo backend for maintenance window management
- **Multi-Distribution Support**: `linuxaid-install` supports Ubuntu (22.04, 24.04, 26.04), RHEL, CentOS Stream, Rocky Linux, and Oracle Linux (8 and 9), SUSE Linux Enterprise 15, and TurrisOS out of the box (Debian and Ubuntu 20.04 require installing `openvox-agent` manually before running `linuxaid-install --masterless`; AlmaLinux is not supported; `system-update` supports Ubuntu, Debian, RHEL, CentOS Stream, Rocky Linux, SLES, and TurrisOS)

## Configuration

Configuration uses a three-tier precedence system via Viper:

1. Command-line flags (highest priority)
2. Environment variables
3. Default values

## Global Flags

These flags are available for both `linuxaid-install` and `linuxaid-cli`:

- `--certname` / `CERTNAME` - Certificate name (defaults to the machine's FQDN)
- `--debug` / `DEBUG` - Enable debug logging
- `--puppet-server` / `PUPPET_SERVER` - Puppet server hostname (for `linuxaid-install`, required when no `TOKEN` is set, unless `--masterless`; for `linuxaid-cli`, overrides the customer settings)

## `linuxaid-install` Specific Flags

- `--environment` / `-E` / `OPENVOX_ENVIRONMENT` - Openvox environment to install (Linuxaid release version, default `master`)
- `--masterless` - Set up a masterless node, which runs `linuxaid-cli run-openvox --apply` itself: install the openvox agent if it is missing and write a server-less `puppet.conf`. There is no confirmation, puppet server, certificate or agent run, and the node is marked opensource

## `linuxaid-cli` Command-Specific Flags

### system-update

- `--no-reboot` / `NO_REBOOT` - Disable automatic reboot after updates
- `--skip-openvox` / `SKIP_OPENVOX` - Skip Puppet agent run
- `--security-exporter-url` / `SECURITY_EXPORTER_URL` - URL of the security exporter (default: `http://127.254.254.254:63396`)

The Openvox environment for the run is not a flag: an automatic service window pins the Linuxaid
tag its update cycle runs with, and the update uses that tag so every server in the group updates
to the same release. Adhoc windows pin no tag, so those runs use the environment set for the server
in Obmondo, falling back to `master` when the API cannot be reached.

### run-openvox

- `--environment` / `-E` - Openvox environment for this run only. Without it, the environment set for
  the server in Obmondo is used, falling back to `master` when the API cannot be reached. The value
  is never sent to Obmondo, so it applies to that single run
- `--tag` - Restrict this run to the given openvox tags (comma-separated), mapping to `puppet agent
  --tags`. Without it the agent applies the full catalog

### security-scan

Scans this server once and mails you what it found. It needs root, no Obmondo account, and Ubuntu, Debian,
RHEL, AlmaLinux, Rocky Linux, Oracle Linux or SLES on amd64 or arm64.

It asks for an email address, mails a code to it, and then installs the Wazuh agent. The agent sends the
host name, the operating system, the installed packages and the results of the configuration checks to
Obmondo, which stores them with your email address. It reads no logs, changes no settings and runs no
commands for the server it reports to. Once the report is mailed the agent is stopped, but it stays
installed until you remove it.

```bash
linuxaid-cli security-scan            # asks what it needs
linuxaid-cli security-scan status     # wait for the report after the command was interrupted
linuxaid-cli security-scan cleanup    # remove the agent
```

Without a terminal it takes two runs:

```bash
linuxaid-cli security-scan --yes --email admin@example.com
linuxaid-cli security-scan --yes --code 123456
```

- `--email` - Address the code and the report are mailed to
- `--code` - Code from the mail
- `--contact` - Allow Obmondo to contact you about the results
- `--yes` / `-y` - Do not ask for confirmation

The scan refuses a server that has Wazuh installed already, and one that Obmondo manages. `cleanup` only
removes the agent that the scan installed.

## Project Layout

```
cmd/linuxaid-cli/        cobra wiring for the agent binary: flags, and the Config built from them
cmd/linuxaid-install/    cobra wiring for the installer binary
internal/app/            the workflows: system-update, run-openvox, install, security-scan
internal/system/         the host itself: os-release, apt/yum/zypper, kernel and reboot, root check
internal/shell/          the one place commands are run; shelltest provides a Runner for tests
internal/puppet/         openvox agent lifecycle
internal/obmondo/        Obmondo API client
internal/securityscan/   the Wazuh agent and the account-less API of security-scan
internal/certs/          certname and customer id resolution
internal/config/         the Config for a run, assembled from flags and environment
internal/{disk,httpx,logger,prettyfmt,progress,provisioner,security,webtee}/
```

Three rules keep this from silting up again:

- **`cmd/` only wires things together.** Flags are parsed and a `config.Config` is built there;
  every workflow takes that Config as an argument. Nothing under `internal/` reads flags,
  environment variables, or a global viper instance to find out what it was asked to do.
- **Library code returns errors, it does not exit.** Only `main` decides the process exit code.
  This matters beyond testability: `system-update` re-enables the puppet agent in a deferred
  cleanup, and an `os.Exit` further down would skip it and leave the agent disabled on the node.
- **Commands go through `shell.Runner`.** Anything that shells out takes a Runner, so tests
  substitute `shelltest.Recorder` instead of needing a machine with apt and puppet on it.

## Release Management

Releases are managed via [Cocogitto](https://docs.cocogitto.io/) (`cog`) based on Conventional Commits history.

To cut a new release, simply run:

```bash
make release
```

This command will:

1. Verify you are on the `main` branch.
2. Fetch tags and pull the latest changes with rebase from both remotes (`github` and `origin`).
3. Automatically determine the version bump (`--auto`) based on conventional commits since the last tag (or specify a bump level, e.g. `make release --patch`, `make release --minor`, or `make release --major`).
4. Create the release commit and tag locally, and push the tag to **both** remotes (`github` and `origin`).
5. Pushing tags to the remotes automatically triggers GitHub Actions and Gitea workflows to build binaries and publish releases.

## Dependencies

- Cobra for CLI framework
- Viper for configuration management
- gRPC for remote logging
- Bitfield/script for shell command execution
