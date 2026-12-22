# Pylon

**A modern web UI for Proxmox VE, with a built-in backup client for S3, local folders and SMB shares.**

Pylon runs on your Proxmox node next to the stock UI. It gives you a fast, clean console for nodes, VMs and containers. It also does something Proxmox VE can't do by itself: it streams `vzdump` backups straight into **any S3-compatible bucket** (AWS S3, Cloudflare R2, Backblaze B2, Wasabi, MinIO…), with optional client-side encryption and PBS-style retention.

![Overview](docs/screenshots/dashboard.png)

It is a single ~10 MB Go binary with the web app embedded. It needs no database and no separate backup server.

## Features

**Cluster console**
- Overview: cluster CPU, memory, storage and backup health, per-node gauges and live charts.
- VMs & containers: search, filter by node and state, start / shut down / reboot / stop, a detail drawer with CPU, memory and network charts (hour / day / week), the full config, and that guest's S3 backups.
- Storage pools, cluster task list with task logs.
- Network: each node's bridges, NICs, bonds and VLANs with the guests on each bridge and their IP addresses (live from containers and the guest agent); add and edit bridges and VLANs, then apply or revert.
- Light and dark themes. Works on a phone.
- Signs in with your existing Proxmox account (PAM or PVE realm, TOTP supported). Every action goes through the PVE API as *you*, so Proxmox's own permissions apply. Sign-ins survive Pylon restarts and updates.
- **Rights from Proxmox privileges** on `/`: `VM.Backup` runs backups, `VM.Allocate` restores, `Sys.Modify` changes targets, jobs and settings, `Sys.Audit` reads the audit log. Settings → *Your access* shows what you have.
- **Host cleanup**: preview and delete old rotated logs, archived journal files, Proxmox task logs and old local vzdump backups on the node (keeping the newest per guest), by hand or daily. S3 is never touched.
- **Two-step sign-in**: set up an authenticator app and recovery codes in Settings (Proxmox's own two-factor authentication, so the codes work in Proxmox too); an admin can reset it for someone from Users.
- **Errors**: server, background and browser errors grouped by fingerprint, with a count, first and last seen and the stack. Resolve one and it reopens by itself if it happens again.
- **Scheduled jobs**: every background job in one list with last run, result, next run and Run now.
- **Alerts**: a bell for new errors, failed backups, full storage, offline nodes and new releases, sent on by email (your SMTP server, set in Settings with a test send) and/or ntfy push notifications.
- **Signed-in devices**: see where you're signed in and sign out other devices; admins can sign anyone out.
- **Invite by email**: Pylon creates the account and emails a link to choose a password.
- **Feature flags and maintenance mode**: switch features off without an update; let only admins in while you work, with a message for everyone else.
- **Daily checklist**: every "Try it" line from the changelog with Pass/Fail, which Claude can check and test through the connector.
- **Knowledge Bank**: tells your Knowledge Bank about approved and turned-down Claude requests and your preferences.
- **Audit log** of sign-ins, changes to jobs, targets and settings, backups and restores started by hand, and deletions, with filters and CSV export. Secrets are never written to it.

**S3 backups**
- **Streams with no local staging.** `vzdump --stdout` → [age](https://age-encryption.org) encryption → S3 multipart upload. You don't need free disk space the size of the VM.
- **Client-side encryption.** Choose an age public key (recommended: only the public key lives on the host) or a passphrase. The bucket only ever holds ciphertext.
- **Retention like Proxmox Backup Server.** keep-last / daily / weekly / monthly / yearly, pruned after each successful run. A guest whose latest backup failed is never pruned.
- **Scheduled jobs**: daily at a set time, chosen weekdays, monthly, every few hours, hourly or custom cron, with a preview of the next runs in the node's time zone; per-guest or "all guests on this node" with exclusions, snapshot / suspend / stop mode, zstd / gzip / lzo, bandwidth limit.
- **Download and upload backups**: download any backup to your computer (as stored, or decrypted on the way) and upload vzdump files from elsewhere into a bucket, encrypted on the way.
- **One-click restore**: as a new VMID (with fresh MAC addresses) or over the original, to any storage, with an optional start afterwards. It checks for VMID conflicts before downloading anything.
- **Advanced vzdump options** per job or per one-off backup (I/O priority, read limit, excluded paths for containers, fleecing…), limited to options that are safe with streaming to S3.
- **Run history** with live per-guest progress and a log, plus cancel. Finished runs can be deleted one at a time, or all failed runs at once.
- **Backup checks without restoring**: Pylon downloads an archive and checks its size and SHA-256 against the manifest, that it decrypts (when it has the key), decompresses, and that the VM image or container archive inside reads through. Run it on one backup or the latest of each guest, or after every upload with a job option.
- **Manifest per backup** (SHA-256, guest name, job, encryption, duration) stored next to the archive.
- Provider presets with a **Test** button that checks real write access.
- **Local folder and SMB share targets** besides S3: a second disk, a USB drive or anything mounted, or a Windows/NAS share that Pylon mounts itself. Same layout, retention, checks and restores, each with a Test button.
- **ISO & template library** in S3: upload install images and container templates from any node, send them to any node's storage, checked by SHA-256.
- **Host config backup**: a daily encrypted copy of each node's `/etc/pve`, network, SSH host keys, apt sources, package list and more, with a restore guide inside.

Bucket layout (readable without Pylon):

```
<prefix>/<node>/<qemu|lxc>/<vmid>/vzdump-qemu-101-2026_11_27-02_30_00.vma.zst[.age]
<prefix>/<node>/<qemu|lxc>/<vmid>/vzdump-qemu-101-2026_11_27-02_30_00.vma.zst[.age].manifest.json
```

So you can always recover by hand with standard tools:

```bash
aws s3 cp s3://bucket/prefix/pve1/qemu/101/vzdump-qemu-101-….vma.zst.age - | age -d -i key.txt > /var/lib/vz/dump/vzdump-qemu-101-….vma.zst
```

```bash
qmrestore /var/lib/vz/dump/vzdump-qemu-101-….vma.zst 101
```

## Claude connector

Pylon can be added to Claude as a custom connector, so you can ask Claude how your backups are doing, why a run failed, or to run a job.

1. In Pylon, open **System → Claude connector**, tick **Allow Claude to connect** and copy the address (`https://<your Pylon>/mcp`). Claude must be able to reach it over https, e.g. through a Cloudflare Tunnel.
2. In Claude: **Settings → Connectors → Add custom connector**, paste the address.
3. Claude opens Pylon; sign in with an admin account (Sys.Modify) and click **Allow**.

Claude can read status, errors, Pylon's own log, notifications, backups, jobs, runs and targets, never secrets. To let it ask for changes, tick **Let Claude suggest and request changes**: requests wait on the connector page until an admin approves them. Disconnect a client there at any time.

## Monitoring

`GET /health` needs no sign-in, for uptime monitors (Uptime Kuma, Healthchecks, a load balancer). It answers `200` with `{"status":"ok","version":…}` when Pylon can write its data directory and reach the Proxmox API, and `503` with `"degraded"` and the failed check otherwise.

## Try it without a cluster

```bash
make demo
```

Open http://localhost:8080 and log in as `root` / `demo`. Demo mode simulates a two-node cluster and an in-memory S3 bucket. Backups and restores run end to end; the data is random bytes.

## Install on a Proxmox VE node

On the node, as root:

```bash
curl -fsSL https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/releases/latest/download/install.sh | sh
```

The installer downloads the latest release for the node's CPU (amd64 or arm64), checks it against `SHA256SUMS`, installs it as a systemd service and turns on automatic updates. Add `-s -- --no-auto-update` after `sh` to skip automatic updates, or `-s -- --version v0.1.0` to pin a version. You can also run `./install.sh` from an extracted release tarball.

Pylon listens on **https://<node>:8443** using the node's own certificate (`/etc/pve/local/pve-ssl.pem`). If the Proxmox firewall is on, allow TCP 8443. Extra server flags go in `PYLON_ARGS` in `/etc/default/pylon`.

Then, in Pylon (sign in as `root`, realm *Linux PAM*, using the node's address):

1. **Users → Add user.** Create an **Administrator** account for yourself and use it from now on. If you put Pylon on a domain name (a Cloudflare Tunnel or reverse proxy), root can't sign in there; see [Using a custom domain](#using-a-custom-domain).
2. **Settings → API token.** Scheduled jobs run with nobody logged in, so they need a token. In Proxmox go to *Datacenter → Permissions → API Tokens → Add*: **User** `root@pam`, **Token ID** `pylon` (just the short name; `root@pam!pylon` is rejected there), and **untick Privilege Separation**. Proxmox then shows the full Token ID (`root@pam!pylon`) and a Secret once. Paste both into Pylon's Settings; Pylon checks the token with Proxmox before saving it. To keep Privilege Separation on, grant the token `VM.Audit`, `VM.Backup`, `VM.Allocate` and `Datastore.AllocateSpace` under *Permissions → Add → API Token Permission*.
3. **S3 Backups → S3 targets → Add.** Pick your provider, enter the bucket and keys, then click **Test connection**.
4. **S3 Backups → Jobs → New backup job.** Choose guests, a schedule, retention and encryption. **If you generate an age key, save the private key**: Pylon shows it once and never stores it.

### Several nodes

`vzdump --stdout` has to run on the node the guest lives on, so the Pylon you use (the *hub*) backs up its own node, and a Pylon **agent** on each other node does the rest. The hub keeps the UI, jobs, schedules and history; agents connect out to it, run vzdump and send the backup straight to S3, so backup data never passes through the hub.

1. In Pylon, open **System → Nodes** and click **Add agent** next to a node.
2. On that node, as root, install Pylon with the same command as above, then run the `pylon agent pair …` command Pylon shows. It holds a one-time code (valid 15 minutes) and the hub's certificate fingerprint, which the agent pins.
3. Run `systemctl restart pylon` there. A paired node runs as an agent with no web UI; `pylon agent status` shows its pairing and `pylon agent unpair` turns it back into a normal Pylon.

Each backup runs on whichever node the guest is on at that moment, so jobs follow migrations, and nodes back up in parallel. "All guests" jobs cover every node with Pylon and skip (with a note in the run log) guests on nodes without it; a job that names a guest on such a node fails for that guest. Restores can go to any node with Pylon. Retention counts a guest's backups across every node's folder in the bucket.

Agents get only what a task needs: the target's S3 keys and the job's encryption settings (a public key or passphrase, never a private key), over HTTPS. They authenticate with a secret made at pairing; the hub stores only its hash. Removing an agent under **Nodes** stops its secret working at once. Agents use a pinned certificate rather than mutual TLS so they also work through a reverse proxy; when the hub is on a custom domain with a public certificate, the pairing command leaves the pin out and the agent checks the certificate normally.

### Using a custom domain

You can publish Pylon on a domain such as `pylon.example.com` through a Cloudflare Tunnel or a reverse proxy. Pylon then refuses **root@pam**, so the one account that can't be limited or locked out never faces the internet. Sign in there with an account from **Users** (realm *Proxmox VE*), ideally with two-factor sign-in set up in Proxmox (*Datacenter → Permissions → Two Factor*).

- Root still works on `localhost`, any IP address, and the node's own names (its hostname and the names for it in `/etc/hosts`), so you always have a way back in from your network.
- Pylon goes by the `X-Forwarded-Host` header when a proxy sends one, otherwise by `Host`. Any request carrying Cloudflare's `Cf-Connecting-IP` header counts as a custom domain.
- **Settings → Sign-in on custom domains** can treat extra names as local (e.g. an internal `pve.home.lan`), or allow root everywhere (not recommended). Pylon won't save a change that would sign out the root session you're using to make it.
- Every refused root sign-in is in the audit log.

Users added in Pylon are ordinary Proxmox accounts in the `pve` realm with one role on `/`: **Administrator** (Proxmox's own role), **Operator** (a `PylonOperator` role Pylon creates: back up, restore, start and stop guests, read the audit log) or **Read-only** (Proxmox's `PVEAuditor`). Changes are made with your own Proxmox login, so Proxmox checks you're allowed to make them. Disabling or removing someone, or changing their role or password, signs them out of Pylon straight away.

Config lives in `/var/lib/pylon/config.json` (mode 0600) and run history in `/var/lib/pylon/runs.json`. Secrets in the config (S3 secret keys, the API token, encryption passphrases) are encrypted with AES-256-GCM under a key in `/var/lib/pylon/secret.key` (0600): keep the two files together when you move or restore Pylon, since the config can't be read without its key. Host config copies include both.

### Automatic updates

A systemd timer (`pylon-update.timer`) runs `pylon-update` once a day at a random time between 05:15 and 06:00, away from the default 02:30 backup (change the time and time zone on the Updates page). It:

- installs the latest **stable** release only (never pre-releases) and never downgrades;
- verifies the download against the release's `SHA256SUMS` before installing anything;
- **waits** if a backup or restore is running, and tries again the next day;
- **backs up Pylon's data** (settings, jobs, history, logs, the secret key) to `/var/lib/pylon/update-backups/` first, keeps the newest five (`PYLON_UPDATE_BACKUPS` in `/etc/default/pylon`), and doesn't update if it can't;
- restarts Pylon and checks it answers; if not, it **rolls back** to the previous version, puts the data back from that backup, and skips that release until a newer one is out;
- **keeps the version it replaced** (the newest three, `PYLON_KEEP_VERSIONS`) in `/var/lib/pylon/versions/`, so you can go back to one.

Run it yourself any time:

```bash
pylon-update --check
```

```bash
pylon-update
```

`--version v0.1.0` installs (or rolls back to) a specific release, `--rollback v0.7.0` goes back to a kept version without downloading (and pauses automatic updates until an admin resumes them on the Updates page), and `--force` retries one that failed. Logs are in `journalctl -u pylon-update`. Turn automatic updates off with `systemctl disable --now pylon-update.timer`.

Pylon shows all this under **System → Updates**: its version and the latest release with its notes, the result of the node's last update check, when the next one runs, and every node's version. Administrators can update now and watch each step, go back to a kept version, retry a release that failed, switch automatic updates on or off and set their time there. Claude can ask for an update or going back through the connector; an admin approves it. The top bar says when an update is available, and after an update each browser is told once what version it's now on.

Agent nodes update themselves the same way. They have no web UI, so the updater reads the agent's status file (`agent-status.json`) instead: it waits while the agent is running a backup or restore, and counts the update as working once the new agent has started.

## Releases

Releases are automatic. Add a section for the new version to [CHANGELOG.md](CHANGELOG.md) and push it to `main`:

```markdown
## [0.2.0] - 2026-12-10

### Added
- ...
```

If the newest version in the changelog has no tag yet, GitHub Actions builds and tests it, creates the `v0.2.0` tag, and publishes a release. The release has that changelog section as its notes, Linux amd64 and arm64 tarballs, the standalone `install.sh`, and `SHA256SUMS`. Hosts with automatic updates pick it up within a day. Pushing a `v*` tag by hand also works; a tag with a hyphen (`v0.2.0-rc1`) becomes a pre-release, which hosts don't install automatically.

To build without publishing, run the **Release** workflow by hand from the Actions tab; the tarballs are attached to the run. `make dist` builds the same files locally.

## Development

Needs Go 1.24+ (it fetches the toolchain pinned in `go.mod` automatically) and Node 20+.

```bash
make demo
```

```bash
make dev
```

The first command builds the UI into the binary and starts the backend with a simulated cluster on :8080. The second starts a Vite dev server with hot reload that proxies `/api` to it.

```bash
make test
```

This runs `go vet`, the Go tests (including an end-to-end backup → encrypt → S3 → prune → restore test against an in-memory S3 and a fake PVE), and the TypeScript check.

```
cmd/pylon/            entry point, flags, demo wiring
internal/pve/         PVE API client (tickets + API tokens)
internal/s3store/     S3 layout, upload/list/delete, manifests
internal/backup/      job runner, restore, PBS-style prune, scheduler
internal/server/      HTTP API, sessions, PVE proxy, embedded UI
internal/demo/        simulated PVE API, fake vzdump, in-memory S3
web/                  React + TypeScript UI (Vite)
```

## Roadmap

See [ROADMAP.md](ROADMAP.md). Next up: testing against a real Proxmox VE in CI, backup verification and test restores, notifications, then **several clusters in one UI** and agents that keep running while the hub is down, several targets per job, immutable backups and deduplication.

## Limitations (honest list)

- **Full backups every run.** There is no deduplication or incrementals like Proxmox Backup Server; each run uploads a full compressed archive. Retention keeps the storage bill in check. PBS 4 added S3-backed datastores as a technology preview; Pylon is for when you want S3 backups without running a PBS server.
- **One cluster per hub.** A hub covers the nodes of the Proxmox cluster it runs in. Several clusters in one UI, and agents running jobs on their own while the hub is down, are on the roadmap.
- **Backup size is capped by part size.** S3 allows 10,000 parts per upload, so the default 64 MiB part gives at most ~625 GiB per archive. Raise the part size on the target for larger guests (512 MiB → ~5 TiB). One part is buffered in RAM.
- **Restore stages the archive** in the dump directory (default `/var/lib/vz/dump`) before handing it to `qmrestore` / `pct restore`, so you need that much free space there temporarily.
- **Not a full PVE UI replacement (yet).** It doesn't create VMs or manage networking, firewall, HA, Ceph or users. The console button opens Proxmox's noVNC. Keep the stock UI (:8006) for those.
- Rights are read from privileges on `/` only. Someone with `VM.Backup` on a single pool or guest can't run backups from Pylon yet.
