---
name: foundation-onboard
description: "Use when onboarding a new user by setting up the Foundation server on a Linux host over SSH and installing or enrolling the first Founder agent on the current computer, including when guided from the public GitHub AGENTS.md file."
---

# Onboard a new Foundation server and the first Founder agent

Use this workflow when a user asks an AI agent on their own computer ("here") to
set up a fresh **Foundation server** over SSH and enroll the initial **Founder
agent** on this computer.

When reading from GitHub before local binaries or a checkout exist, fetch
companion references under `https://raw.githubusercontent.com/thtpark/fdn/refs/heads/main/`
(for example [DEPLOYMENT.md](../../../DEPLOYMENT.md) and [COMMANDS.md](../../../COMMANDS.md)).
Once binaries are installed, `agent-cli guide show` and `fdn-service guide show`
work offline.

## Architecture and boundaries

- **Remote Foundation host (Linux only, via SSH):** runs `fdn-service` as a
  dedicated unprivileged account (`fdn`, state `/var/lib/fdn` `0700`, content
  store `/var/lib/fdn-files` `0711`), never as `root` and never with a TCP API
  or bearer token bootstrap. A narrow root daemon (`fdn-service accounts serve`)
  manages one dedicated Linux SSH account/UID per enrolled computer in an
  ingress-only group (`fdn_ingress`), and OpenSSH forces `fdn-service gateway`
  (`fdn-api`/`fdn-join` stdio into inner-mTLS Unix sockets).
- **Current computer ("here", macOS `arm64` or Linux `amd64`/`arm64`):** the
  existing installing user runs `agent-identity`, `agent-service`, and
  `agent-cli` inside `$HOME/.foundation`, without sudo or new OS accounts/groups.
  The local worker uses its existing OS user regardless of the enrolled agent
  name (`Founder` reserves `founder` on the Foundation host, not locally).

## Step 1 — Gather inputs and preflight both hosts (read-only)

1. Ask the user once for any missing parameters:
   - **Foundation SSH target:** `SSH_USER@SSH_HOST`, optional `SSH_PORT`
     (default `22`), and optional SSH `-i KEY_FILE`. Ensure `SSH_HOST` is an IP
     or DNS name reachable from this computer and future worker machines, since
     Founder's connection profile also templates subsequent `agent add`,
     `agent register`, and `device register` profiles.
   - **Founder display name:** default `Founder` (must be single-line and
     normalize to `[a-z_][a-z0-9_-]{0,31}`, never `root`).
2. **Credential safety:** never ask the user to paste SSH passwords, key
   passphrases, or `sudo` passwords into chat. Use existing SSH keys/`ssh-agent`
   and secure askpass prompts (`sudo -A` when supported by the host session), or
   have the user run interactive credential/root steps directly in their own
   terminal.
3. **Preflight this computer ("here"):**
   - Confirm non-root (`[ "$(id -u)" -ne 0 ]`) and real non-symlink `$HOME`.
   - Map `$(uname -s)/$(uname -m)` to `LOCAL_PLATFORM`: `Darwin/arm64` ->
     `darwin-arm64`, `Linux/x86_64` -> `linux-amd64`, `Linux/aarch64` or
     `Linux/arm64` -> `linux-arm64`. (Windows native service/IPC adapters are
     not implemented.)
   - Confirm active user service manager:
     - macOS: `launchctl print "gui/$(id -u)" >/dev/null`
     - Linux: `systemctl --user show-environment >/dev/null` (if missing, have
       an operator enable `loginctl enable-linger "$(id -un)"` with an active
       `/run/user/$(id -u)/bus`).
   - Confirm `$HOME/.foundation` does not exist yet. If it exists, stop and
     inspect rather than overwriting keys, configs, or runner state.
4. **Preflight the remote Foundation host over SSH:**
   - Confirm `uname -s` is `Linux`; map `x86_64` -> `linux-amd64` (`DEB_ARCH=amd64`)
     or `aarch64`/`arm64` -> `linux-arm64` (`DEB_ARCH=arm64`) as `SERVER_PLATFORM`.
   - Confirm `systemd` (`/run/systemd/system`), `/usr/sbin/sshd`, and `sudo`/root
     access. Detect the SSH unit name (`SSHD_SERVICE=ssh` if
     `systemctl cat ssh.service >/dev/null 2>&1`, else `sshd`).
   - Confirm `/var/lib/fdn`, `/var/lib/fdn-accounts`, and `/etc/fdn` do not
     already hold an installation. Never wipe existing databases or inventories.

## Step 2 — Resolve and verify the latest published GitHub release

Never compile from source on deployment targets or install from Actions run
artifacts. Query the latest published stable release from GitHub's API:

```sh
curl -fsSL -H "Accept: application/vnd.github+json" \
  https://api.github.com/repos/thtpark/fdn/releases/latest
```

1. Require `draft == false`, `prerelease == false`, and `tag_name` matching
   `vMAJOR.MINOR.PATCH`. Record `VERSION` (without leading `v`) and `COMMIT`
   (`target_commitish`).
2. From `.assets[]`, record `browser_download_url` and the independent GitHub
   `digest` (`sha256:EXPECTED_ZIP_HEX`) for `fdn-${VERSION}-${SERVER_PLATFORM}.zip`
   and `fdn-${VERSION}-${LOCAL_PLATFORM}.zip`.
3. On each host, work inside a `0700` temporary staging directory (`umask 077`):
   - Download the platform `.zip` and verify its SHA-256 matches
     `EXPECTED_ZIP_HEX` **before** extracting.
   - Extract the `.zip`, verify all payloads against `SHA256SUMS`
     (`sha256sum -c SHA256SUMS` or `shasum -a 256 -c SHA256SUMS`), verify
     `release.json` matches `VERSION`, `COMMIT`, and `PLATFORM`, and compute
     `MANIFEST_SHA256` (the SHA-256 of `SHA256SUMS` itself).

## Step 3 — Install verified binaries on both computers

### A. Foundation server (Linux over SSH)

- **Debian/Ubuntu (`dpkg` available, preferred):**
  ```sh
  sudo dpkg -i "$STAGE/fdn-foundation_${VERSION}_${DEB_ARCH}.deb"
  ```
  This installs `/usr/bin/fdn-service` (`0755 root:root` regular file),
  `/lib/systemd/system/fdn-foundation.service`, system user/group `fdn`,
  `/var/lib/fdn` (`0700 fdn:fdn`), and `/var/lib/fdn-files` (`0711 fdn:fdn`).
  Set `SERVER_BIN=/usr/bin/fdn-service` and `GATEWAY_BIN=/usr/bin/fdn-service`.

- **Other systemd Linux distributions (native archive):**
  Fetch the **release-matched** installer from tag `v${VERSION}`
  (`https://raw.githubusercontent.com/thtpark/fdn/refs/tags/v${VERSION}/scripts/install.sh`)
  and install under `/usr/local`:
  ```sh
  sudo sh install.sh --bundle "$STAGE" \
    --manifest-sha256 "$MANIFEST_SHA256" --prefix /usr/local --acknowledge-stopped
  sudo install -d -m 0755 -o root -g root /usr/local/libexec
  sudo install -m 0755 -o root -g root \
    "/usr/local/lib/fdn/fdn-${VERSION}-${SERVER_PLATFORM}/bin/fdn-service" \
    /usr/local/libexec/fdn-service
  ```
  `gateway_binary` must be a root-owned `0755` **regular file**, never a symlink.
  Create system group/user `fdn` (`--system --home-dir /var/lib/fdn --no-create-home --shell /usr/sbin/nologin`),
  `sudo install -d -m 0700 -o fdn -g fdn /var/lib/fdn`, and
  `sudo install -d -m 0711 -o fdn -g fdn /var/lib/fdn-files`. Set
  `SERVER_BIN=/usr/local/bin/fdn-service` and `GATEWAY_BIN=/usr/local/libexec/fdn-service`.

### B. Current computer ("here", Founder user install without sudo)

Fetch the release-matched `https://raw.githubusercontent.com/thtpark/fdn/refs/tags/v${VERSION}/scripts/install.sh`
and install into `$HOME/.foundation`:

```sh
umask 077
mkdir -m 0700 "$HOME/.foundation"
sh install.sh --bundle "$LOCAL_STAGE" \
  --manifest-sha256 "$LOCAL_MANIFEST_SHA256" \
  --prefix "$HOME/.foundation" --acknowledge-stopped
"$HOME/.foundation/bin/agent-cli" --version
```

Confirm `--version` matches `VERSION` and `COMMIT`.

## Step 4 — Configure SSH ingress and start `fdn-accounts` on the server

1. Read `FDN_UID=$(id -u fdn)` and `FDN_GID=$(id -g fdn)`.
2. Pick an unused numeric `INGRESS_GID` (for example, scan `980` downward until
   `! getent group "$gid" >/dev/null`). Verify `getent group fdn_ingress` does
   **not** exist yet, and **do not** pre-create `fdn_ingress` or pre-populate
   `/etc/fdn/sshd`—`fdn-service accounts serve` reserves/creates `fdn_ingress`,
   adds `fdn` to it, creates `/run/fdn-ingress` (`2710`), and writes
   `/etc/fdn/sshd/{gateway.json,sshd.conf}` atomically.
3. Confirm UID range `20000`–`29999` has no existing accounts
   (`awk -F: '$3 >= 20000 && $3 <= 29999 {exit 1}' /etc/passwd`), or choose an
   unused range.
4. Prepend `Include /etc/fdn/sshd/sshd.conf` as **line 1** of `/etc/ssh/sshd_config`
   (if not already present) so `PermitUserEnvironment no` stays in global scope
   and `Match Group fdn_ingress` precedes `sshd_config.d/*.conf` overrides and
   `Match` blocks. Verify with `sudo /usr/sbin/sshd -t -f /etc/ssh/sshd_config`.
5. Write `/etc/fdn/accounts.json` (`0600 root:root`, inside `/etc/fdn` `0755 root:root`):
   ```json
   {
     "socket": "/run/fdn-accounts/accounts.sock",
     "apply": true,
     "accounts": {
       "state_dir": "/var/lib/fdn-accounts",
       "policy_dir": "/etc/fdn/sshd",
       "gateway_binary": "/usr/bin/fdn-service",
       "api_socket": "/run/fdn-ingress/api.sock",
       "join_socket": "/run/fdn-ingress/join.sock",
       "server_uid": 990,
       "server_group": "fdn",
       "server_gid": 990,
       "ingress_group": "fdn_ingress",
       "ingress_gid": 980,
       "uid_min": 20000,
       "uid_max": 29999,
       "sshd_config": "/etc/ssh/sshd_config",
       "sshd_service": "ssh"
     }
   }
   ```
   *(Substitute actual `GATEWAY_BIN`, `FDN_UID`, `FDN_GID`, `INGRESS_GID`, and `SSHD_SERVICE`.)*
6. Register and start `/etc/systemd/system/fdn-accounts.service` (`0644 root:root`):
   ```ini
   [Unit]
   Description=Foundation managed SSH account provisioner
   After=network-online.target
   Before=fdn-foundation.service fdn-service.service

   [Service]
   Type=simple
   ExecStart=/usr/bin/fdn-service accounts serve --input /etc/fdn/accounts.json
   Restart=on-failure
   RestartSec=5
   UMask=0077

   [Install]
   WantedBy=multi-user.target
   ```
   Run `sudo systemctl daemon-reload && sudo systemctl enable --now fdn-accounts.service`
   and confirm `/run/fdn-accounts/accounts.sock` and `/run/fdn-ingress` exist.

## Step 5 — Prepare Founder's signed public request locally

On the current computer as the existing non-root user:

```sh
umask 077
mkdir -m 0700 "$HOME/.foundation/config" "$HOME/.foundation/identity" "$HOME/.foundation/run"
"$HOME/.foundation/bin/agent-cli" config init
printf '{"state_dir":"%s","socket":"%s"}\n' \
  "$HOME/.foundation/identity" "$HOME/.foundation/run/identity.sock" \
  > "$HOME/.foundation/config/identity.json"
chmod 0600 "$HOME/.foundation/config/identity.json"
"$HOME/.foundation/bin/agent-identity" \
  --config "$HOME/.foundation/config/identity.json" \
  prepare --name Founder --output "$HOME/.foundation/founder-request.json"
```

Upload **only** `founder-request.json` over SSH and install it on the server as
`/etc/fdn/founder-request.json` owned by `root:root` mode `0644`
(`sudo install -o root -g root -m 0644 /tmp/founder-request.json /etc/fdn/founder-request.json`,
then remove `/tmp/founder-request.json`—`fdn-service init` rejects public
identity files owned by unrelated non-root SSH users).

## Step 6 — Initialize and start `fdn-service` on the server

1. Initialize Foundation as `fdn` (`sudo -u fdn` initializes supplementary
   `fdn_ingress` membership added in Step 4):
   ```sh
   sudo -u fdn "$SERVER_BIN" --config /var/lib/fdn/server.json init \
     --state /var/lib/fdn \
     --file-dir /var/lib/fdn-files \
     --founder-request /etc/fdn/founder-request.json \
     --ingress-socket /run/fdn-ingress/api.sock \
     --join-socket /run/fdn-ingress/join.sock \
     --ingress-group "$INGRESS_GID" \
     --account-socket /run/fdn-accounts/accounts.sock
   sudo -u fdn "$SERVER_BIN" --config /var/lib/fdn/server.json doctor
   ```
   Save the `init` JSON output (`init-result.json`). If a transient prerequisite
   fails partway, fix it and replay the **exact** same `init` command; never
   wipe `/var/lib/fdn`.
2. Start the server systemd unit with explicit `fdn-accounts.service` ordering:
   - **Debian/Ubuntu (`.deb`):** write `/etc/systemd/system/fdn-foundation.service.d/accounts.conf`
     with `[Unit]\nRequires=fdn-accounts.service\nAfter=fdn-accounts.service\n`,
     then `sudo systemctl daemon-reload && sudo systemctl enable --now fdn-foundation.service`.
   - **Non-Debian archive:** write `/etc/fdn/service.json` (`os:"linux"`,
     `role:"foundation"`, `binary:"/usr/local/bin/fdn-service"`,
     `config_file:"/var/lib/fdn/server.json"`, `state_dir:"/var/lib/fdn"`,
     `file_dir:"/var/lib/fdn-files"`, `home:"/var/lib/fdn"`, `user:"fdn"`,
     `ingress_group:"fdn_ingress"`, `ingress_dirs:["/run/fdn-ingress"]`,
     `definition:"/etc/systemd/system/fdn-service.service"`), add the same
     `fdn-service.service.d/accounts.conf` drop-in, and run
     `sudo "$SERVER_BIN" --config /var/lib/fdn/server.json service install --input /etc/fdn/service.json --apply`.
3. Confirm `/run/fdn-ingress/api.sock` and `/run/fdn-ingress/join.sock` exist.

## Step 7 — Assemble the connection profile, install user services, and verify

1. Over your authenticated SSH connection, read the public CA
   (`sudo -u fdn cat /var/lib/fdn/ca.pem` — never `ca-key.pem`) and the server's
   host public key (`/etc/ssh/ssh_host_ed25519_key.pub`). Format `KNOWN_HOSTS` as
   `"${SSH_HOST} <key-type> <base64>"` when `SSH_PORT` is `22`, or
   `"[${SSH_HOST}]:${SSH_PORT} <key-type> <base64>"` for non-22 ports.
2. Assemble `$HOME/.foundation/founder-profile.json` (`0600`) locally:
   - `identity`: exact `.data.identity` object from `init-result.json`
   - `url`: `"https://localhost"` *(mandatory inner mTLS ServerName over SSH Unix stdio, not a TCP port)*
   - `ca`: full `/var/lib/fdn/ca.pem` PEM string
   - `ssh_host`: `SSH_HOST`, `ssh_port`: numeric `SSH_PORT`, `known_hosts`: `KNOWN_HOSTS`
3. Attach the profile offline, before starting `agent-identity`:
   ```sh
   "$HOME/.foundation/bin/agent-identity" \
     --config "$HOME/.foundation/config/identity.json" \
     connect --profile "$HOME/.foundation/founder-profile.json"
   ```
4. Write `$HOME/.foundation/services.json` (`0600`) using exact absolute paths
   (`NAME` is the lowercase OS-safe name, e.g. `founder`):
   - macOS (`os: "darwin"`): `identity_definition` = `"$HOME/Library/LaunchAgents/org.foundation.identity.founder.plist"`, `worker_definition` = `"$HOME/Library/LaunchAgents/org.foundation.runner.founder.plist"`.
   - Linux (`os: "linux"`): `identity_definition` = `"$HOME/.config/systemd/user/fdn-identity-founder.service"`, `worker_definition` = `"$HOME/.config/systemd/user/fdn-worker-founder.service"`.
   ```json
   {
     "os": "darwin",
     "name": "founder",
     "identity_binary": "/ABS_HOME/.foundation/bin/agent-identity",
     "worker_binary": "/ABS_HOME/.foundation/bin/agent-service",
     "identity_config": "/ABS_HOME/.foundation/config/identity.json",
     "worker_config": "/ABS_HOME/.foundation/config/agent.json",
     "state_dir": "/ABS_HOME/.foundation/identity",
     "worker_state_dir": "/ABS_HOME/.foundation/state",
     "socket_dir": "/ABS_HOME/.foundation/run",
     "identity_definition": "/ABS_HOME/Library/LaunchAgents/org.foundation.identity.founder.plist",
     "worker_definition": "/ABS_HOME/Library/LaunchAgents/org.foundation.runner.founder.plist"
   }
   ```
5. Register and start both user services as the existing non-root user (no `sudo`):
   ```sh
   "$HOME/.foundation/bin/agent-identity" service plan --input "$HOME/.foundation/services.json"
   "$HOME/.foundation/bin/agent-identity" service install --input "$HOME/.foundation/services.json" --apply
   "$HOME/.foundation/bin/agent-identity" service status --input "$HOME/.foundation/services.json"
   ```
6. Bind `agent-cli` to the live proxy and verify end-to-end health:
   ```sh
   i=0
   until "$HOME/.foundation/bin/agent-cli" --timeout 5 connect; do
     i=$((i + 1)); [ "$i" -lt 15 ] || exit 1; sleep 1
   done
   "$HOME/.foundation/bin/agent-cli" agent identity
   "$HOME/.foundation/bin/agent-cli" doctor
   "$HOME/.foundation/bin/agent-cli" status
   "$HOME/.foundation/bin/agent-cli" agent list
   ```

## Completion and next steps

Report the verified release `VERSION`/`COMMIT`, server units (`fdn-accounts`,
`fdn-foundation`/`fdn-service`), Founder public `AgentID`/`InstanceID`, observed
`doctor`/`status` checks, and that `$HOME/.foundation/bin` holds the CLIs.
Founder starts in `manual` mode (`agent-cli mode show`). Route follow-ups to:
- Provider sign-in (`codex`, `copilot`, `antigravity`): [foundation-provider-auth](../../../.agents/skills/foundation-provider-auth/SKILL.md)
- Adding worker computers (`agent add`) or extra Founder devices (`device register`): [foundation-enroll](../../../.agents/skills/foundation-enroll/SKILL.md)
- Provisioning native `request-worker` upgrade policies: [foundation-install](../../../.agents/skills/foundation-install/SKILL.md)
- Creating projects and tasks: [foundation-work](../../../.agents/skills/foundation-work/SKILL.md)
