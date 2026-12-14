# versionlock

Sends a project's lockfiles to [VersionLock](https://versionlock.com), which
tells you which dependencies have known vulnerabilities, are outdated or have
reached end of life. In CI it can fail the job on vulnerable dependencies.
On a server, `versionlock host` does the same for its operating system,
system packages, services and containers.

```sh
export VERSIONLOCK_TOKEN=vls_…   # the site's token, from its page in VersionLock
versionlock push --fail-on high
```

```
versionlock: sending 2 files to https://versionlock.com/api/v1, scope deployed
  composer.lock
  web/themes/custom/site/package-lock.json
versionlock: snapshot d5337948-ec74-4963-843d-eac3c871e9ee queued
versionlock: done: 239 packages
  composer.lock: 173 packages (php/composerlock)
  web/themes/custom/site/package-lock.json: 66 packages (javascript/packagelockjson)
versionlock: open findings: 0 critical, 1 high, 0 medium, 0 low, 0 unknown
  high     GHSA-xxxx-xxxx-xxxx  some/package 1.2.0, fixed in 1.2.2  Summary of the advisory
versionlock: failing: 1 open finding at high or above (--fail-on high)
```

## What it sends

The lockfiles VersionLock parses, and the runtimes you name. Nothing else.
VersionLock parses the files and does not keep them.

- PHP: `composer.lock`
- JavaScript: `package-lock.json`, `npm-shrinkwrap.json`, `yarn.lock`, `pnpm-lock.yaml`, `bun.lock`
- Python: `poetry.lock`, `Pipfile.lock`, `uv.lock`, `pdm.lock`, `pylock.toml`, `requirements*.txt`
- Ruby `Gemfile.lock`, Go `go.mod`, Rust `Cargo.lock`, .NET `packages.lock.json`, Elixir `mix.lock`, Dart `pubspec.lock`
- Java: `pom.xml`, `gradle.lockfile`
- SBOMs: CycloneDX (`bom.json`, `*.cdx.json`) and SPDX (`*.spdx.json`)
- GitHub Actions: the workflows in `.github/workflows`, for the actions they use

An action pinned to a release tag (`@v4.1.2`) is checked against GitHub's
advisories. A floating tag (`@v4`) is reported only when every `v4` release is
affected. A commit SHA is read as the release in its comment
(`@<sha> # v4.1.2`, as Dependabot and Renovate pin); without one, a commit or a
branch cannot be placed among the releases and is an unknown version.

Without file names it sends every lockfile in the project's folder, and its
`.github/workflows`. With
`-r` it looks in subfolders too, but not in hidden folders, `node_modules`,
`vendor`, `testdata` or `fixtures`, nor in the folders `composer.json`
installs packages into (`extra.installer-paths`, such as Drupal core and
contrib modules): those lockfiles describe how the packages are built, not
what the site runs. A folder only for custom types, such as Drupal's
`web/themes/custom`, holds the project's own code and is looked in.

A snapshot is the site's whole state in its scope: a package missing from it
is a package removed. Send every lockfile of the site at once.

## Install

Download the archive for your system from the
[releases](https://github.com/VersionLock/versionlock/releases), or:

```sh
curl -fsSL https://raw.githubusercontent.com/VersionLock/versionlock/main/scripts/install.sh | VERSION=1.0.0 sh
go install github.com/VersionLock/versionlock/cmd/versionlock@latest
```

`install.sh` checks the archive against the release's `checksums.txt`.
`VERSION` takes a release, `1` or `1.2` for the newest 1.x or 1.2.x, or
`latest`, the default.

## `versionlock push`

| Flag | Default | |
|---|---|---|
| `--fail-on` | `none` | Exit 1 when open findings reach `critical`, `high`, `medium`, `low` or `any`. |
| `--scope` | `deployed` | `deployed`: what the site runs now, after a deploy. `repository`: what the code on a branch says. |
| `--wait` | `1m` | How long to wait for the result. `0` sends and stops. |
| `-r`, `--recursive` | | Look for lockfiles in subfolders too. |
| `--root` | `.` | The project's folder; paths are sent relative to it. |
| `--runtime` | | A runtime as `product=version`, such as `php=8.3.14`. Repeatable. Products are [endoflife.date](https://endoflife.date) slugs. |
| `--platform` | | The site's framework or CMS, such as `drupal=11.2.5`. |
| `--json` | | Print the API's result on stdout. |
| `--summary` | `$GITHUB_STEP_SUMMARY` | Append a Markdown summary to this file. |
| `--dry-run` | | Print the snapshot and send nothing. |
| `--url` | `https://versionlock.com/api/v1` | The API address. |

`VERSIONLOCK_TOKEN` holds the token; it is never read from a flag, so it does
not show in process lists. `VERSIONLOCK_URL`, `VERSIONLOCK_SCOPE` and
`VERSIONLOCK_FAIL_ON` set the defaults of their flags.

| Exit code | |
|---|---|
| 0 | Sent, and under `--fail-on`. |
| 1 | Open findings at or above `--fail-on`. |
| 2 | Nothing sent: a flag, the token or a file is wrong, or `host` cannot tell the operating system. |
| 3 | VersionLock refused the snapshot or could not process it. |
| 4 | `--fail-on` was set and no result came within `--wait`. |

The CLI retries a network error, 429 and 5xx, after `Retry-After` when there
is one. It sends the token only over https (or to `localhost`) and never
follows a redirect.

## `versionlock host`

Run on a server, it sends what the server runs as the snapshot of a host:
a host is added in VersionLock like a site, and has its own token.

```sh
export VERSIONLOCK_TOKEN=vls_…   # the host's token, from its page in VersionLock
versionlock host
```

```
versionlock: sending debian 12.8, 412 packages and 5 services to https://versionlock.com/api/v1
  php8.3: php 8.3.14
  php7.4: php 7.4.33
  nginx: nginx 1.22.1
  db: mariadb 10.6.20
  db: ubuntu 22.04
versionlock: snapshot 0b6f2c1e-3a54-4d8e-9a77-1c2e5f8d9b40 queued
```

It sends:

- **The operating system** and its version, from `/etc/os-release`, as
  [endoflife.date](https://endoflife.date) names it: `debian 12.8`,
  `ubuntu 24.04`, `rocky-linux 9.5`.
- **The system's packages**, names and versions, on Debian and Ubuntu
  (`dpkg-query`, by source package), Alpine (`/lib/apk/db/installed`), Rocky
  Linux and AlmaLinux (`rpm`). VersionLock checks them against the
  distribution's own advisories in [OSV](https://osv.dev). Other systems (Red
  Hat Enterprise Linux, Fedora, FreeBSD) get their end of life checked only.
- **Installed services**: the version each of these answers with, when it is
  installed: PHP (every `php8.3`, `php7.4`… side by side), nginx, Apache,
  MariaDB, MySQL, PostgreSQL (every server), Redis, Valkey, Node.js, Python,
  Docker and Podman.
- **Running containers**, from Docker's or Podman's API: each container's
  name and image, the versions the image states in its `*_VERSION` variables
  (`PHP_VERSION`, `MARIADB_VERSION`, `NODE_VERSION` and others) or else in
  its tag, and the container's own operating system. Of a container's
  environment only those variables are looked at, and only the version in
  them is sent: the passwords that sit beside them never leave the machine.

It sends no file, no configuration and no host name. Reading the packages
and the programs needs no root. The containers need access to the runtime's
socket: the `docker` group for Docker, root for rootful Podman, or the user's
own socket for rootless Podman.

| Flag | Default | |
|---|---|---|
| `--fail-on` | `none` | As for `push`. |
| `--wait` | `1m` | How long to wait for the result. `0` sends and stops. |
| `--no-containers` | | Do not read the running containers. |
| `--socket` | | A container runtime's socket. Repeatable. Without it, the usual places of Podman (rootful and this user's) and Docker are tried. |
| `--json`, `--dry-run`, `--url` | | As for `push`. |

### Every day, with systemd

```sh
install -m 0755 versionlock /usr/local/bin/versionlock
install -d -m 0700 /etc/versionlock
printf 'VERSIONLOCK_TOKEN=%s\n' 'vls_…' > /etc/versionlock/host.env
chmod 0600 /etc/versionlock/host.env
```

`/etc/systemd/system/versionlock-host.service`:

```ini
[Unit]
Description=Send this server's snapshot to VersionLock
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
EnvironmentFile=/etc/versionlock/host.env
ExecStart=/usr/local/bin/versionlock host --wait 0
DynamicUser=yes
# With Docker, to read its containers:
#SupplementaryGroups=docker
# With rootful Podman, remove DynamicUser above: its socket is root's.
ProtectSystem=strict
ProtectHome=read-only
PrivateTmp=yes
NoNewPrivileges=yes
```

`/etc/systemd/system/versionlock-host.timer`:

```ini
[Unit]
Description=Send this server's snapshot to VersionLock every day

[Timer]
OnCalendar=daily
RandomizedDelaySec=1h
Persistent=true

[Install]
WantedBy=timers.target
```

```sh
systemctl daemon-reload
systemctl enable --now versionlock-host.timer
systemctl start versionlock-host.service && journalctl -u versionlock-host.service -n 20
```

On Debian and Ubuntu, this sends a snapshot after every upgrade too,
`/etc/apt/apt.conf.d/99versionlock`:

```
DPkg::Post-Invoke { "systemctl start --no-block versionlock-host.service || true"; };
```

Without systemd (Alpine, FreeBSD), from cron:

```
17 4 * * * root sh -c 'set -a; . /etc/versionlock/host.env; exec /usr/local/bin/versionlock host --wait 0'
```

## GitHub Actions

```yaml
- uses: actions/checkout@v5
- uses: VersionLock/versionlock@v1
  with:
    token: ${{ secrets.VERSIONLOCK_TOKEN }}
    fail-on: high
    runtime: |
      php=8.3.14
```

The job summary lists the findings. Inputs: `token`, `fail-on`, `scope`,
`wait`, `root`, `recursive`, `files` and `runtime` (one per line),
`platform`, `url`, and `version`: the CLI release, by default `1`, the newest
1.x, which the action looks up in GitHub's API with the job's token. `1.2`
takes the newest 1.2.x and `latest` the newest of all; pin one, such as
`1.0.0`, for repeatable builds.

## GitLab CI

```yaml
include:
  - remote: https://raw.githubusercontent.com/VersionLock/versionlock/v1.0.2/gitlab/versionlock.gitlab-ci.yml

versionlock:
  extends: .versionlock
  variables:
    VERSIONLOCK_FAIL_ON: high
    VERSIONLOCK_ARGS: -r --runtime php=8.3.14
```

Set `VERSIONLOCK_TOKEN` as a masked CI/CD variable. To let a slow result pass,
add `allow_failure: {exit_codes: [4]}`.

## Developing

`make check` runs gofmt, vet and the tests; `make dist VERSION=1.2.3` builds
the release archives. `testdata/contract` holds the snapshot API's fixtures,
kept in step with VersionLock's own: the tests check the client, its error
codes and its lockfile discovery against them. A tag `v1.2.3` publishes a
release and moves `v1` to it, which `uses: VersionLock/versionlock@v1`
follows. A new major also sets the action's default `version` to it: the
release refuses a tag whose major is not that default.

## License

MIT
