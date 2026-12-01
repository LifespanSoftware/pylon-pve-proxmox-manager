# Pylon roadmap

A suggested plan, not a promise. It is ordered by what makes Pylon safer to
rely on first, then what makes it more useful. Sizes are rough: **S** is a day
or two, **M** about a week, **L** several weeks.

Pylon is at v0.7.0. When it was at v0.3.0, the first real-node run turned up four bugs in a single
evening: `local` storage without backup content, unprivileged container
permissions, Proxmox's Token ID format, and a token without permissions. All
were things the simulated cluster couldn't catch, which shapes the first
section.

## Now: trust the backups

These come before features. A backup tool is only as good as the restores you
have actually done.

### Test against a real Proxmox VE in CI · M
Every release so far was tested against a fake PVE API and a fake `vzdump`.
Run the end-to-end suite against a real PVE instead: nested PVE in a VM on a CI
runner (or the self-hosted Proxmox runner), with one VM, one unprivileged
container and a MinIO bucket. It should back up, restore to a new VMID and boot
both guests, and it should block a release if anything fails. This would have
caught every bug found on the first real node.

### Confirm the restore staging name on real PVE · S
v0.3.0 stages restores as `vzdump-qemu-101-<date>-pylon-restore-<id>.vma.zst`.
PVE should accept it (it reads the `vzdump-<type>-<vmid>-` prefix and the
format extension), but that hasn't been checked on a real node. If PVE rejects
it, go back to the plain name inside a Pylon-only subfolder of `dump/`. Until
CI covers it, this needs one manual restore.

### Backup verification · M
~~Check a backup without restoring it~~: done (unreleased). Pylon downloads
the archive, checks its size and SHA-256 against the manifest, decrypts it
when it has the key, decompresses it and reads the VMA or tar inside through.
It runs on demand (one backup, or the latest of each guest) and after each
upload when a job has "Check each backup after it's uploaded". Results show
next to each backup. Still to do:
- **Scheduled checks per target (S):** e.g. weekly, the latest of each guest
  or a random sample, without being tied to a job.
- **Overview (S):** "last checked 2 days ago" and failed checks under "Needs
  attention"; notifications for failed checks.
- **Check on real archives (S):** the VMA structure check follows Proxmox's
  `vma.h`; confirm it against real vzdump output (and against `vma verify`)
  before relying on it, and consider running `vma verify` itself on the
  node for VMs.

### Scheduled test restores · M
Optionally restore the latest backup of chosen guests to a scratch VMID on a
schedule, check it starts (or that its disks attach), then delete it. This is
the only real proof that a backup works. It needs a "sandbox" storage and VMID
range in Settings, and it must never touch real guests.

### Notifications · S–M
Pylon currently reports failures only in its own UI. Add the PVE notification
system (so failures go wherever PVE already sends mail or webhooks), plus
direct email, webhook, ntfy and Gotify. Report failed runs, partial runs, a
job that hasn't succeeded in N days, a target that's unreachable, and a token
that can't see guests. This is the admin standard's "Alerts" item.

### Pick the part size automatically · S
Today the default 64 MiB part size caps a single backup at about 625 GiB
(10,000 parts), and a bigger guest fails at the end. Pylon knows the guest's
disk size before it starts, so it can choose a part size that fits (rounded up
to a power of two and capped by available memory), or refuse up front with a
clear message.

## Admin standard

To match the other apps' admin areas. What good looks like, and which app to copy from: [ADMIN_STANDARD.md](https://github.com/LifespanSoftware/knowledge-bank/blob/main/ADMIN_STANDARD.md).

Users and their rights come from Proxmox. Pylon's Users page (unreleased)
creates, disables and removes Proxmox accounts and resets their passwords, so
it covers the standard's users page, block and password reset; invites don't
apply. Pylon has no AI, so the Knowledge Bank item is feedback and facts only.

### Core

- ~~**Login rate limit (S)**~~: done (unreleased). Was: limit failed logins per IP and per account, kept
  across restarts, with a clear "too many attempts" message. Today
  `/api/login` passes every attempt straight to PVE. Copy Mileage Tracker
  (`server/src/ratelimit.js`).
- ~~**Encrypted secrets (S)**~~: done (unreleased). Was: store the S3 secret keys and the PVE API token
  encrypted (AES-256-GCM) instead of in the plain 0600 config file, and never
  show them again once saved. Copy Knowledge Bank (`src/settings.ts`) or
  LoopyKin (`server/utils/secret-box.ts`).
- ~~**Audit log**~~: done (unreleased): records failed logins and
  field-by-field changes, is searchable and exportable to CSV, and keeps the
  last 5,000 entries. Still to do: record Claude's changes once the Claude
  connector below exists.
- ~~**`/health` endpoint (S)**~~: done (unreleased). Was: no login needed; returns `ok` and the version,
  and checks the data directory and the PVE API. Copy DueBright
  (`server/routes/api/health.get.ts`).
- ~~**"Needs attention" on the dashboard (S)**~~: done (unreleased). Was: start the Overview with what
  needs action (failed or overdue jobs, unreachable targets, a token that
  can't see guests, low disk), then version, uptime and disk. Copy Knowledge
  Bank or LoopyKin.
- **Error log with Resolve (M):** server and browser errors grouped by
  fingerprint, with a count, first and last seen, and the stack. Resolve marks
  one fixed and it reopens by itself if it happens again. Copy GameHubbie
  (`src/components/AdminErrorLog.tsx`) and Mileage Tracker
  (`server/src/errors.js`).
- **Local folder and SMB share targets (M):** back up to a local or mounted
  folder and to an SMB share as well as S3, each with a Test button, and the
  same retention and restore as S3 targets. Copy Knowledge Bank or Marquee
  (`src/backup.js`).
- ~~**Claude connector (M–L)**~~: done (unreleased), with OAuth 2.1 (dynamic registration, PKCE, rotating refresh tokens), an admin consent page, read tools, approval-gated `request_*` tools and suggestions. Not yet: error tools beyond failed runs and audit entries (they grow with the error log below), and a read-only API key for the Knowledge Bank. Was: a `/mcp` endpoint with OAuth sign-in (Pylon
  admins only), a list of connected clients and Disconnect. Standard read
  tools `app_status`, `recent_errors`, `error_details`, `activity_log`,
  `backups` and `scheduled_jobs`, plus Pylon's own (jobs, runs, targets). A
  "Let Claude suggest and request changes" switch, off by default;
  `request_*` tools that change nothing until an admin approves them in Pylon
  (a backup run may be allowed to start at once); and `suggest_improvement`,
  `list_suggestions` and `mark_suggestion_added` for ideas that go into this
  roadmap. This also covers the "read-only API with a key" the Knowledge Bank
  is waiting for, to show Pylon's backup health on its Proxmox page. Copy
  Mileage Tracker (`server/src/connector.js`, `server/src/changes.js`) and
  DueBright (`server/utils/mcp.ts`).
- ~~**In-app changelog (S)**~~: done (unreleased). Was: the version is shown today; add a changelog page
  read from `CHANGELOG.md`, the same source as the version. Copy LoopyKin or
  CMS (`src/pages/VersionHistory.tsx`).
- **Daily checklist (M):** each release section in `CHANGELOG.md` ends with
  `### Try it` lines; Pylon shows them with Pass/Fail, and the connector's
  `checklist` and `save_check` read and test them. Copy Knowledge Bank
  (`src/checklist.ts`) or Marquee (`src/checks.js`).
- **Knowledge Bank (S):** send feedback and lasting facts to the bank with
  Pylon's own hub key (`KNOWLEDGE_BANK_URL`, `KNOWLEDGE_BANK_KEY`). Copy
  Marquee (`src/knowledgebank.js`) or LoopyKin
  (`server/utils/knowledge-bank.ts`).

### Standard

- **Sessions (S):** a list of signed-in devices and "sign out other devices".
  Builds on "Persistent sessions", done (unreleased). Copy DueBright
  (`src/pages/AdminSecurity.tsx`).
- **Alerts:** a bell in Pylon plus email or push for new errors, failed
  backups and full disks. Covered by "Notifications", already planned under
  "Now"; add the in-app bell. Copy Knowledge Bank (`src/notify.ts`).
- **Email settings (S):** SMTP set in Settings, stored encrypted, with a test
  email; Notifications' direct email uses it. Copy CMS
  (`src/pages/AdminMailSettings.tsx`).

Separate roles are done (unreleased): Administrator, Operator and Read-only,
mapped from Proxmox privileges ("Roles in Pylon" under "Later: the wider UI").

### App updates

Pylon already has most of this: the Updates page (`web/src/pages/Updates.tsx`)
checks and installs, automatic updates are on by default (`pylon-update.timer`,
05:15), a failed start rolls back by itself and skips that version, and it waits
while a backup or restore runs. Still missing:

- **App updates: update time on the Updates page (S):** only the on/off switch is on the
  Updates page; the time is fixed in `deploy/pylon-update.timer`. Let an admin
  set the time (and time zone) there. Copy DueBright or Mileage Tracker.
- **App updates: config backup first (S):** copy Pylon's config and data
  directory (jobs, targets, encrypted secrets) before every update
  and keep the last few, so going back also restores the settings from just
  before. Copy Mileage Tracker (`scripts/proxmox/mileage-update.sh`).
- **App updates: Go back to this version (M):** today only `pylon.prev` is kept,
  for the automatic go-back. Keep at least the last 3 binaries and list them on
  the Updates page, each with "Go back to this version" (the shell already has
  `pylon-update --version`). Going back holds automatic updates until an admin
  resumes them, and refuses a version that can't read the current config. Copy
  Knowledge Bank (`src/sysupdate.ts`, Overview → Updates → Versions).
- **App updates: show the update working (S):** the page polls every 10
  seconds and shows the last result afterwards. While it installs (or goes
  back), show each step with a progress bar, then "Restarting… this page
  reconnects by itself", reload when the new version answers, and end with a
  clear success or failure message and the log. Copy DueBright
  (`src/components/admin/AppUpdates.tsx`).
- **App updates: Claude can request updates (S):** `app_status` already shows
  the last update check; add `request_update` and `request_rollback` beside
  the other `request_*` tools, waiting for an admin's approval like them. Copy
  Mileage Tracker (`server/src/connector.js`).

## Next: multiple nodes and clusters

The biggest structural change. Today Pylon shows the whole cluster but can
only back up guests on the node it's installed on, because `vzdump --stdout`
has to run where the guest lives. Each node needs its own Pylon, and each has
its own UI, jobs and history.

### Goals
1. **One UI for a whole cluster.** Every node's guests, jobs, runs and backups
   in one place, with backups running wherever the guest is.
2. **One UI for several clusters and standalone hosts.** For example a home
   lab plus a remote box, each its own PVE "datacenter".
3. **Jobs that follow guests.** If a VM migrates from pve1 to pve2, its next
   backup runs on pve2 without editing the job.
4. **No new single point of failure for backups.** If the node with the UI is
   down, backups on the other nodes still run.

### Options considered

| Approach | How it works | Verdict |
|---|---|---|
| **A. Hub + node agents** | One Pylon runs as the *hub* (UI, config, scheduler). Every node runs the same binary in *agent* mode, which only runs vzdump and streams to S3. The hub tells agents what to back up. | **Recommended.** Clean split, keeps streaming, works for clusters and standalone hosts. |
| B. Peer Pylons sharing config | Every node runs a full Pylon; config is shared through `/etc/pve` (pmxcfs, already replicated in a cluster), and each node runs jobs for its own guests. | Good for a single cluster, with no new component. But it doesn't extend to several clusters, and the UI on each node is still separate. Useful as a stepping stone. |
| C. SSH from one node | One Pylon SSHes to other nodes to run `vzdump --stdout` and pipes the stream back. | Simple, but every backup's bytes cross the hub's network twice, and it needs root SSH keys. No. |
| D. PVE API vzdump to a shared storage, then upload | Use the PVE API to dump to NFS, then upload from there. | Loses streaming (needs space the size of the guest) and doubles I/O. No. |

### Recommended design (A, with B's config trick for clusters)

- **Roles:** `pylon --role hub` (today's Pylon) and `pylon --role agent`.
  It's the same binary and the same installer, which asks which role. A
  single-node setup is just a hub with a built-in agent, which is how it works
  today.
- **Pairing:** the hub shows a one-time pairing code. Running
  `pylon-agent pair <hub-url> <code>` on a node swaps keys, and from then on
  they talk over **mutual TLS** with pinned certificates. Agents make an
  outbound connection to the hub, so nodes behind NAT (the remote box) work
  without opening ports.
- **What runs where:**
  - The hub owns the jobs, schedules, retention, history, UI and S3 target
    settings.
  - When a job fires, the hub asks PVE where each guest is right now (which
    handles migrations) and sends "back up 210 to target X with these options"
    to that node's agent.
  - The agent runs vzdump, encrypts, uploads straight to S3, and streams
    progress and logs back. Backup data never passes through the hub.
- **Secrets:** each agent needs S3 credentials and the age *public* key, never
  a private key. Use per-agent S3 keys scoped to the job's prefix where the
  provider supports it (AWS IAM, R2 tokens, MinIO policies), so a compromised
  node can't read or delete another node's backups.
- **Clusters and datacenters:** the hub stores several *datacenters*, each
  with a PVE API URL and token. The UI gets a datacenter switcher and an "All"
  view. Guest IDs are only unique within a cluster, so everything is keyed by
  `datacenter/vmid`, and the bucket layout gains a datacenter prefix:
  `<prefix>/<datacenter>/<node>/<type>/<vmid>/…`. Existing backups stay
  readable as datacenter `default`.
- **Hub down:** agents keep a copy of their own jobs and run them on schedule,
  then report back when the hub returns. Alternatively, inside one cluster,
  store hub config in `/etc/pve/pylon/` so any node can take over as hub
  (option B's trick).
- **Restores** run on the agent of the node you restore to, so you can
  restore a pve1 backup onto pve2.
- **Upgrades:** the hub and agents check versions when they connect. The hub
  refuses agents too old for the protocol and offers to update them (agents
  already self-update via `pylon-update`).

### Steps
1. ~~**Refactor (M)**~~: done (unreleased). `backup.Executor` runs work on a
   node; the runner plans and records it.
2. ~~**Agent role and pairing (L)**~~: done (unreleased), with one change from
   the design above: agents long-poll over HTTPS with a per-agent secret and
   a pinned hub certificate instead of mutual TLS, so they work through
   reverse proxies and tunnels that end TLS.
3. ~~**Guest placement (S)**~~: done (unreleased). Nodes back up in parallel.
4. **Multiple datacenters (M):** config, datacenter switcher, keyed IDs,
   bucket layout with migration of old keys.
5. **Hub-down behaviour (M):** cached jobs on agents, then report-back.

### Multi-node follow-ups
- **Per-agent S3 keys (M):** today each agent receives the job's full S3
  keys with every task. Give each agent keys scoped to its own prefix where
  the provider supports it (AWS IAM, R2 tokens, MinIO policies), so a
  compromised node can't read or delete another node's backups.
- **Update agents from the hub (S):** agents update themselves daily, and the
  Updates page shows which nodes are behind. Add an "Update" button per agent
  that tells it to run `pylon-update` now, and refuse to dispatch to agents
  too old for a task.
- **Installer agent mode (S):** `install.sh --agent <hub> <code>` installs,
  pairs and starts the agent in one step, so the node never runs a normal
  Pylon UI on :8443 between installing and pairing.
- **Agent rights (S):** an agent can run any task the hub sends for its node.
  Consider limiting what it accepts (e.g. restores only when a local setting
  allows them) for nodes in less trusted places.

## Next: backup features

### Several targets per job (3-2-1) · M
Send one backup to two buckets (e.g. R2 and a local MinIO), or copy each new
archive from one target to another after upload. Retention is set per target.

### Immutable backups (S3 Object Lock) · M
Write archives with Object Lock retention (compliance or governance mode) on
providers that support it (AWS, Wasabi, B2, MinIO), so ransomware or a leaked
key can't delete them early. Retention pruning has to respect lock dates.

### Incremental or deduplicated backups · L
The biggest cost saving: today every run uploads a full archive. Options are
chunked, content-defined deduplication of the vzdump stream (restic- or
kopia-style, with only new chunks uploaded), or using PBS's own chunk format.
This needs a careful design for restores (rebuild the stream from chunks) and
garbage collection.

### File-level restore · M–L
Get single files back without a full restore. Containers are tar archives, so
Pylon can browse and extract from the stream. VMs need the VMA format
unpacked and a disk image mounted read-only, which is harder and should come
second.

### Restore without staging space · M
Containers may restore straight from a stream (`pct restore` from stdin), and
VMA from stdin with `qmrestore -`, decompressing on the fly. That removes the
need for free space the size of the archive in `dump/`. Needs checking on real
PVE.

### Backup windows and throttling by time · S
Only run between set hours, and use a lower upload limit during working
hours. Postpone a job that would overlap with the window ending.

### Cost and growth estimates · S
Show each target's size per guest and its growth over time. Estimate the
monthly cost from the provider's price per GB and the retention settings.

### Pre/post hooks · S (careful)
Run commands before and after a guest's backup (e.g. flush a database). This
runs as root, so it must be limited to scripts in a root-owned folder on the
node and never typed into the UI.

## Next: S3 for more than backups, and host care

Proxmox users keep more than guests on a node: install media, templates and
the node's own config. These features use the S3 targets and agents Pylon
already has, and look after the nodes themselves.

~~**Host cleanup**~~: done (unreleased). Old rotated logs, archived journal
files, task logs and old local vzdump backups, previewed first, by hand or
daily, on every node through its agent.

### ~~ISO and template library in S3~~ · done (unreleased)
A **Library** in each S3 target for ISO images and container templates
(`<prefix>/library/iso/…`, `<prefix>/library/vztmpl/…`, each with a SHA-256
manifest next to it).
- **Upload:** pick ISOs and templates from any node's storage; the node (hub
  or agent) streams them straight to the bucket, like backups.
- **Send to node:** the node (hub or agent) downloads straight from S3 into
  the storage's folder and checks the SHA-256 before the file appears. (Built
  this way instead of Proxmox's `download-url`, which needs extra privileges
  and can't reach a bucket with a self-signed certificate.)
- **One copy for all nodes:** done. "Share to all nodes" puts one copy on
  shared storage the nodes have in common, and duplicates on local storage
  can be removed (ISOs attached to a VM are kept).
- **Still to do, with cleanup:** a cleanup rule that removes local ISOs and
  templates that are safely in the Library and unused (no guest has them
  attached) for N days.
- VM templates are guests, so S3 backup jobs already cover them; mention that
  in the Library page.

### ~~Host config backup~~ · done (unreleased)
A daily copy of each node's own configuration to S3: `/etc/pve` (guest and
cluster config, storage.cfg, users and permissions), `/etc/network/interfaces`,
`/etc/hosts`, `/etc/resolv.conf`, SSH host keys, `/etc/apt` sources and the
list of installed packages. Encrypted like backups, with its own retention.
Guests are backed up but the node isn't, and rebuilding a dead node is the slow
part of a recovery. Each copy has a "rebuild this node" guide inside
(pylon/RESTORE.md). Follow-ups: browse and diff copies in the UI ("what
changed in /etc/pve since last week"), and restore single files to a node.

### Node health · M
One page (and an Overview summary) with what needs looking after on each
node, gathered through the PVE API and agents:
- pending package updates, the Proxmox version, and "reboot needed" after a
  kernel update;
- ZFS pool health and the last scrub, Ceph health when present;
- disk SMART status and wear;
- certificate expiry (node certificates and ACME);
- subscription and repository warnings (e.g. enterprise repo without a key).
Feeds the alerts and notifications planned above.

### IP and MAC conflict warnings · S
The Network page already reads every guest's network devices and addresses.
Flag two guests with the same IP or MAC, a guest using a node's address, and
static addresses inside a DHCP range (set in Settings), with a link to each
guest.

### Storage-full forecast · S
From Proxmox's storage usage history, show when each storage fills at its
current rate ("local-zfs full in about 23 days") on the Storage page and in
Node health, with a warning threshold.

### Scheduled power actions · S
Start, shut down or suspend guests on a schedule (e.g. lab VMs off at night,
on at 08:00 on weekdays), using the same schedule editor and time zone as
backup jobs. Proxmox has no built-in way to do this. Each action goes in the
audit log; a backup due at the same time runs first.

### Right-sizing hints · S
Compare each guest's memory and CPU allocation with its use over the last
weeks (RRD data) and point out guests given far more than they use, or
running out. Read-only advice, linked from the guest's details.

## Later: the wider UI

These move Pylon closer to replacing day-to-day use of the stock UI.

- **In-app console (M):** proxy noVNC and xterm.js through Pylon instead of
  opening port 8006.
- **Snapshots (S):** list, take, roll back and delete VM and container
  snapshots.
- **Create and edit guests (L):** a VM and container wizard (ISO and template
  pickers, disks, network), and editing CPU, memory and disks.
- **Migration and HA (M):** migrate guests between nodes and show HA state
  (most useful once multi-node lands).
- **Storage and network views (M):** ~~network~~ done (unreleased): bridges,
  NICs and VLANs with connected guests and their IPs, plus adding and editing
  bridges and VLANs. Still to do: a storage view with content, and network
  follow-ups (bonds, SDN zones and VNets, firewall rules).
- ~~**Roles in Pylon (M)**~~, ~~**Audit log (S)**~~ and ~~**Persistent
  sessions (S)**~~: done (unreleased); all three are part of the admin
  standard above. Follow-ups:
  - **Rights per pool or guest (S–M):** rights come from privileges on `/`
    only. Check `/vms/<id>` and `/pool/<name>` too, so someone with
    VM.Backup on one pool can back it up (and only it) from Pylon.
  - **Audit to syslog (S):** also send entries to the journal/syslog so they
    can be shipped off the node and can't be edited by someone with root on
    it.
  - **Sign out everywhere (S):** list your own sessions and end the others.
  - ~~**Named accounts, root kept off custom domains**~~: done (unreleased).
    Next: require two-factor sign-in for accounts used on a custom domain,
    and a group-based option (roles on a Proxmox group instead of each user).
- **Prometheus metrics (S):** backup age, size, duration and failures per
  guest, for Grafana alerting.
- **Encryption key tools (S):** key fingerprint per backup in the manifest, a
  "which key do I need" check, and key rotation for new backups.

## Housekeeping

- **Supported versions (S):** test and state the supported PVE versions (8.x
  and 9.x) and S3 providers, and add a compatibility table to the README.
- **Toolchain (S):** `go.mod` needs Go 1.26 because of dependency minimums;
  pin dependency versions that build on the Go in Debian stable, or document
  the toolchain download.
- **Packaging (M):** a `.deb` and an apt repository, so Pylon updates with the
  rest of the node (`apt upgrade`), as an alternative to `pylon-update`.
- **Security review (M):** have someone else review auth, the PVE proxy,
  CSRF, secret storage and the update path before calling it 1.0.
- **1.0 criteria:** real-PVE CI green, verification and notifications
  shipped, multi-node agents shipped, security review done, and at least a
  month of real nightly backups with successful scheduled test restores.
