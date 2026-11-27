# Pylon

**A modern web UI for Proxmox VE, with a built-in S3 backup client.**

Pylon runs on your Proxmox node next to the stock UI. It gives you a fast, clean console for nodes, VMs and containers. It also does something Proxmox VE can't do by itself: it streams `vzdump` backups straight into **any S3-compatible bucket** (AWS S3, Cloudflare R2, Backblaze B2, Wasabi, MinIO…), with optional client-side encryption and PBS-style retention.

![Overview](docs/screenshots/dashboard.png)

It is a single ~10 MB Go binary with the web app embedded. It needs no database and no separate backup server.

## Features

**Cluster console**
- Overview: cluster CPU, memory, storage and backup health, per-node gauges and live charts.
- VMs & containers: search, filter by node and state, start / shut down / reboot / stop, a detail drawer with CPU, memory and network charts (hour / day / week), the full config, and that guest's S3 backups.
- Storage pools, cluster task list with task logs.
- Light and dark themes. Works on a phone.
- Signs in with your existing Proxmox account (PAM or PVE realm, TOTP supported). Every action goes through the PVE API as *you*, so Proxmox's own permissions apply.

**S3 backups**
- **Streams with no local staging.** `vzdump --stdout` → [age](https://age-encryption.org) encryption → S3 multipart upload. You don't need free disk space the size of the VM.
- **Client-side encryption.** Choose an age public key (recommended: only the public key lives on the host) or a passphrase. The bucket only ever holds ciphertext.
- **Retention like Proxmox Backup Server.** keep-last / daily / weekly / monthly / yearly, pruned after each successful run. A guest whose latest backup failed is never pruned.
- **Scheduled jobs** (cron), per-guest or "all guests on this node" with exclusions, snapshot / suspend / stop mode, zstd / gzip / lzo, bandwidth limit.
- **One-click restore**: as a new VMID (with fresh MAC addresses) or over the original, to any storage, with an optional start afterwards. It checks for VMID conflicts before downloading anything.
- **Run history** with live per-guest progress and a log, plus cancel.
- **Manifest per backup** (SHA-256, guest name, job, encryption, duration) stored next to the archive.
- Provider presets with a **Test connection** button that checks real write access.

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

## Try it without a cluster

```bash
make demo
```

Open http://localhost:8080 and log in as `root` / `demo`. Demo mode simulates a two-node cluster and an in-memory S3 bucket. Backups and restores run end to end; the data is random bytes.

## Install on a Proxmox VE node

```bash
make release
```

```bash
scp bin/pylon-linux-amd64 deploy/install.sh deploy/pylon.service root@pve1:/root/pylon/
```

```bash
ssh root@pve1 /root/pylon/install.sh
```

Pylon listens on **https://<node>:8443** using the node's own certificate (`/etc/pve/local/pve-ssl.pem`). If the Proxmox firewall is on, allow TCP 8443.

Then, in Pylon:

1. **Settings → API token.** Scheduled jobs run with nobody logged in, so they need a token. In Proxmox: *Datacenter → Permissions → API Tokens → Add* (for example `root@pam!pylon`, or a dedicated user with `VM.Audit`, `VM.Backup`, `Datastore.AllocateSpace`, and `VM.Allocate` for restores). Paste `user@realm!tokenid=secret`.
2. **S3 Backups → S3 targets → Add.** Pick your provider, enter the bucket and keys, then click **Test connection**.
3. **S3 Backups → Jobs → New backup job.** Choose guests, a schedule, retention and encryption. **If you generate an age key, save the private key**: Pylon shows it once and never stores it.

Config lives in `/var/lib/pylon/config.json` (mode 0600; it holds S3 secrets) and run history in `/var/lib/pylon/runs.json`.

## Releases

Add a section for the version to [CHANGELOG.md](CHANGELOG.md) (it becomes the release notes), then push a version tag. GitHub Actions builds, tests and publishes a release with Linux amd64 and arm64 tarballs (binary, `install.sh`, systemd unit, README) and a `SHA256SUMS` file:

```bash
git tag v0.1.0 && git push origin v0.1.0
```

A tag with a hyphen (`v0.2.0-rc1`) is published as a pre-release. To build without publishing, run the **Release** workflow by hand from the Actions tab; the tarballs are attached to the run. `make dist` builds the same tarballs locally.

On a node, install from a release:

```bash
curl -fsSLO https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/releases/download/v0.1.0/pylon-v0.1.0-linux-amd64.tar.gz
```

```bash
tar xzf pylon-v0.1.0-linux-amd64.tar.gz && ./pylon-v0.1.0-linux-amd64/install.sh
```

Replace `v0.1.0` with the release you want; `SHA256SUMS` on the release page has the checksums.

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

## Limitations (honest list)

- **Full backups every run.** There is no deduplication or incrementals like Proxmox Backup Server; each run uploads a full compressed archive. Retention keeps the storage bill in check. PBS 4 added S3-backed datastores as a technology preview; Pylon is for when you want S3 backups without running a PBS server.
- **Per-node backups.** Backups run on the node Pylon is installed on, because `vzdump --stdout` is local. The UI shows the whole cluster; install Pylon on each node to back up guests everywhere.
- **Backup size is capped by part size.** S3 allows 10,000 parts per upload, so the default 64 MiB part gives at most ~625 GiB per archive. Raise the part size on the target for larger guests (512 MiB → ~5 TiB). One part is buffered in RAM.
- **Restore stages the archive** in the dump directory (default `/var/lib/vz/dump`) before handing it to `qmrestore` / `pct restore`, so you need that much free space there temporarily.
- **Not a full PVE UI replacement (yet).** It doesn't create VMs or manage networking, firewall, HA, Ceph or users. The console button opens Proxmox's noVNC. Keep the stock UI (:8006) for those.
- Login sessions are in memory; restarting Pylon logs everyone out.
