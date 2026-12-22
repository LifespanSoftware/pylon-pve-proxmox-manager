# Changelog

All notable changes to Pylon are listed here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and versions follow
[Semantic Versioning](https://semver.org/).

Each release's notes on GitHub are taken from its section below, so add an
entry before tagging. The release workflow fails if the tag has no section.

## [Unreleased]

### Added

- **Update available bar** for admins. When a newer Pylon release waits, a
  bright bar shows under the top bar on every page: "Update available: vNEW
  (you have vOLD)", the first line of what's new, **Update now** (opens the
  usual confirm on Updates), **See what's new** and a hide button. Hiding
  lasts for that version only; the next release brings the bar back. Users
  who aren't admins see nothing.
- **Claude connector: the rest of the standard tools**, under the same names
  as in the other Lifespan Software apps. Claude can now read the errors
  grouped by cause (`error_groups`), what Pylon printed since it last started
  (`server_log`, with secrets, user names and visitors' addresses taken out)
  and the bell (`notifications`), and try a check without saving it
  (`probe`). With **Let Claude suggest and request changes** on, it can also
  ask for maintenance mode or a feature to be switched (`request_maintenance`,
  `request_feature_flag`; an admin approves each one) and keep a lesson in
  your Knowledge Bank (`remember`), which refuses names and email addresses.

### Changed

- **Settings → Knowledge Bank uses Pylon's Tavvi.app key** instead of the old
  hub key: make one in Network Manager → Apps, and leave the address empty.
  In `/etc/default/pylon`, `TAVVI_APP_KEY` replaces `KNOWLEDGE_BANK_URL` and
  `KNOWLEDGE_BANK_KEY`, which are no longer read.
- The connector's `list_requests` is now called `list_change_requests`, as in
  the other apps. The old name still works.
- **Kept out of search engines.** Pylon has no public pages, so every page
  and reply now tells search engines not to list it (a `noindex` tag in the
  page and an `X-Robots-Tag: noindex` header), and `/robots.txt` turns all
  crawlers away (`Disallow: /`).

### Try it

- With a newer release waiting, sign in as an admin: the bar shows on every
  page. **Update now** opens "Update to vNEW now?" on Updates; **See what's
  new** opens Updates.
- Hide the bar and reload: it stays hidden until the next release. Sign in as
  a user who isn't an admin: no bar.
- Open `/robots.txt` on your Pylon: it says `User-agent: *` and
  `Disallow: /`. On the sign-in page, View Source shows
  `<meta name="robots" content="noindex, nofollow">`, and the browser's
  network tab shows `X-Robots-Tag: noindex, nofollow` on the page.
- Sign in with a wrong password once, then ask Claude (Pylon connector, in a
  new chat) for the server log: the failed sign-in is there, without the user
  name or address.
- Ask Claude for Pylon's error groups and notifications: they match
  System → Errors and the bell.
- With **Let Claude suggest and request changes** on, ask Claude to turn
  maintenance mode on with a message: nothing changes until you approve it in
  System → Claude connector, then a user who isn't an admin sees the message.
  Ask for it to be turned off and approve that too.
- Settings → Knowledge Bank: paste an app key from Network Manager → Apps,
  leave the address empty, save, then **Test connection**: it says Connected.
- With the Knowledge Bank set up in Settings, ask Claude to remember
  something about how you like Pylon run: it's in the bank a moment later.

## [0.8.1] - 2026-12-12

### Added

- **Turn off "backup successful" emails** per job (Backups → Jobs → edit →
  Email from Proxmox). Untick **Email when a backup succeeds** and Proxmox
  stops sending a "vzdump backup status: backup successful" email for every
  guest. Pylon still alerts you when a backup fails. On by default, so
  nothing changes until you untick it. Needs Proxmox VE 8.1 or later.

### Try it

- Edit a backup job, untick **Email when a backup succeeds**, save and click
  **Run now**: the run finishes and no "backup successful" email arrives.
  Tick it again and run: the email comes back.

## [0.8.0] - 2026-12-10

### Before you upgrade

- **Two-step sign-in** is Proxmox's own two-factor authentication, set up
  from Pylon (Settings). It needs Proxmox VE 7.2 or later; on older versions
  set it up in Proxmox and sign in with the code as before.
- **SMB share targets** are mounted by Pylon with `mount.cifs`, which
  Proxmox VE includes (`cifs-utils`). On an agent node the share is mounted
  there too, so it must reach the share as well.
- **Folder targets** must already exist on every node that backs up to
  them; Pylon never creates the folder, so an unplugged disk can't fill up
  the node.
- **Settings has tabs** now: General, Sign-in & devices (two-step sign-in
  moved here), Email & alerts, Features & maintenance, and Knowledge Bank.
- **Going back to an earlier version** only works to versions this release
  kept, so the first one you can pick is the one this update replaces.
  Versions from before 0.8 can't read folder or SMB targets: going back to
  one is refused while you have any.
- **Sessions from before this update** have no device name; they show as
  "Unknown device" until they sign in again.

### Added

- **Back up to a local folder or an SMB share** as well as S3 (Backups →
  Targets → Add local folder / Add SMB share). Same layout, retention,
  checks, restores, library and host config copies as a bucket. Each target
  has a **Test** button that writes and removes a small file. SMB passwords
  are stored encrypted, and passed to the mount in a temporary credentials
  file, never on the command line.
- **Errors** (System → Errors): Pylon's own errors in one log, grouped by
  fingerprint so the same fault shows once, with a count, when it was first
  and last seen, the stack, and its latest occurrences. Server errors (a
  crash or a 500 in Pylon itself), background errors (failed runs, a
  scheduled job that couldn't start, a failed cleanup, an unreachable
  target, a failed update) and errors in your browser all go there.
  **Resolve** marks one fixed; it reopens by itself if it happens again.
  Open errors show in the sidebar and under Needs attention.
- **Scheduled jobs** (System → Scheduled jobs): every background job in one
  list (backup jobs, host config backup, host cleanup, Pylon updates,
  target checks, signing out idle sessions) with its schedule, last run,
  result, next run and **Run now**.
- **Two-step sign-in** (Settings → Two-step sign-in): add an authenticator
  app by scanning a QR code, and make ten recovery codes, each usable once.
  Signing in then asks for the app's code or a recovery code. On the Users
  page, an admin sees who has it and can **reset** it for someone who lost
  their phone (confirmed with the admin's own password, and audited).
- **A backup before every update:** the updater copies Pylon's data
  (settings, jobs, history, audit and error logs, the secret key) to
  `/var/lib/pylon/update-backups/` before installing, keeps the newest five,
  and refuses to update if it can't. If the new version doesn't start, the
  data is put back along with the old version. The Updates page lists them
  with a download.
- **Go back to this version** (System → Updates): each update keeps the
  version it replaced, the newest three, and lists them with a **Go back to
  this version** button. Going back backs up your data first, then pauses
  automatic updates until you **Resume** them. It refuses a version that
  can't read your current settings (and says why). `pylon-update --rollback
  VERSION` does the same on the node.
- **Watch an update happen:** Update now (or going back) shows each step
  (checking, downloading, checking the download, backing up, installing,
  restarting, checking it started) with a progress bar and the log;
  "Restarting… this page reconnects by itself" while Pylon is down; then the
  page reloads on the new version and shows a clear result.
- **Choose when automatic updates run** (System → Updates): a time and time
  zone instead of the fixed 05:15. It still starts within 45 minutes of
  that time and waits for backups.
- **Daily checklist** (System → Checklist): every "Try it" line from this
  changelog, with **Pass** / **Fail** (and a note) for each. Through the
  connector, Claude reads them with `checklist`, records what it found with
  `save_check`, and can save automatic checks (read-only requests to Pylon's
  own API, or a value in Pylon's status) that `run_checks` runs, and that run
  every morning at 07:00. A failed check shows under Needs attention.
- **Alerts:** a bell in the top bar lists new problems: new errors, failed
  or partly failed backups, storage over 90% full, a node or agent offline,
  an overdue job, a target that can't be reached, a failed backup check, a
  missing API token and new releases. The same problem isn't repeated within
  a day. Settings → Email & alerts sends them on **by email** and/or as
  **push notifications through ntfy**, with a test button. Failures by
  default; warnings too if you tick it.
- **Email** (Settings → Email & alerts): the SMTP server Pylon sends alerts
  and invites through, with STARTTLS, TLS or none (for a relay on your own
  network), and **Send test email**. The password is stored encrypted.
- **Signed-in devices** (Settings → Sign-in & devices): where you're signed
  in (browser and system, address, when), **Sign out** one, or **Sign out
  other devices**. Admins see everyone signed in and can sign anyone out.
- **Invite by email** (Users → Invite by email): Pylon creates the Proxmox
  account and emails a link; the person chooses their own password with it.
  The link works once, for 7 days; cancelling the invite removes the
  account.
- **Feature flags** (Settings → Features & maintenance): switch the ISO
  library, host cleanup, reporting browser errors, invites and Knowledge
  Bank feedback off and on without an update.
- **Maintenance mode** (Settings → Features & maintenance): only
  administrators can use Pylon; everyone else sees your message, on the
  sign-in page and in place of every page. Backups and other jobs keep
  running.
- **Knowledge Bank** (Settings → Knowledge Bank, or `KNOWLEDGE_BANK_URL` and
  `KNOWLEDGE_BANK_KEY` in `/etc/default/pylon`): Pylon tells your Knowledge
  Bank when you approve or turn down Claude's requests and suggestions, and
  remembers preferences such as when updates run. Pylon has no AI of its
  own, so nothing else is sent.
- Claude connector: `request_update` and `request_rollback` ask for an
  update or going back (waiting for an admin like other requests);
  `app_status` shows the update status (kept versions, a pause, an update in
  progress), maintenance mode, feature flags, the Knowledge Bank and unread
  alerts.
- `pylon version --schema` and `pylon config-needs` tell the updater which
  versions can read the current settings.
- Claude connector: `recent_errors` and `error_details` read the new error
  log; `request_resolve_error` asks for an error to be marked resolved
  (waiting for an admin like other requests); `scheduled_jobs` includes the
  full list of background jobs.

### Fixed

- **Check now** on the Updates page says what it found (up to date, a new
  release, or why it couldn't check) and shows it's working. Before, it
  gave no sign, and after one click the page asked GitHub every 10 seconds,
  which could run into GitHub's hourly limit.

### Try it

- Backups → Targets → Add local folder, pick an existing folder, press Test,
  save, then Backup now a guest to it and restore it.
- Add an SMB share with a wrong password and press Test: it says the user
  name or password is wrong. Fix it and Test again.
- Settings → Sign-in & devices → set up an authenticator app and make
  recovery codes; sign out and back in with a code, then with a recovery
  code (it works once).
- Users → reset two-step sign-in for that account; it signs in with just a
  password again.
- System → Scheduled jobs → Run now on a backup job; its last run and result
  change when it finishes.
- System → Errors: resolve an error, make it happen again, and see it
  reopen.
- Run `pylon-update --force` on a node and check
  `/var/lib/pylon/update-backups/` and the Updates page for the new backup.
- System → Updates → Check now: a message says it's up to date (or which
  release is available).
- System → Updates → Update now: the steps tick off, "Restarting…" shows
  while Pylon is down, and the page reloads on the new version with the
  result.
- System → Updates → Earlier versions → Go back to this version: Pylon goes
  back, the page reloads, and automatic updates show as paused; Resume them.
- System → Updates: set the update time to 03:30 in another time zone;
  `systemctl list-timers pylon-update.timer` shows the new time.
- System → Checklist: mark a line Pass, another Fail with a note; reload and
  they're still marked. Run automatic checks.
- Settings → Email & alerts: set up the mail server and Send test email; it
  arrives.
- Settings → Email & alerts: tick By email (or add an ntfy topic) and Send
  a test alert; it arrives, and shows in the bell.
- Settings → Sign-in & devices: sign in from a second browser, see it in the
  list, and Sign out other devices; the second browser is signed out.
- Users → Invite by email: the invite arrives, the link sets a password, and
  the new account signs in with the pve realm.
- Settings → Features & maintenance: switch off the ISO library; it leaves
  the menu. Switch it back on.
- Settings → Features & maintenance: turn on maintenance mode with a
  message; a non-admin account sees the message and can't sign in, an admin
  still can. Turn it off.
- Settings → Knowledge Bank: enter the bank's address and Pylon's hub key,
  Test connection; approve a Claude request and the bank shows the feedback.

## [0.7.0] - 2026-12-01

### Before you upgrade

- Secrets in `/var/lib/pylon/config.json` are now encrypted with a key in
  `/var/lib/pylon/secret.key`, created and applied on the first start (on
  agents too). Keep the two files together if you move or restore Pylon by
  hand: the config can't be read without its key. Host config copies
  include both.
- Failed sign-ins are now limited. If you reach Pylon through a reverse
  proxy on another machine with a public address, all visitors share its
  address, so twenty failures from anyone would block everyone for 15
  minutes. A proxy on the node itself, on the local network or a Cloudflare
  Tunnel is fine: Pylon uses the visitor's own address.
- The Claude connector is off until you turn it on. Claude needs to reach
  Pylon over https (for example through a Cloudflare Tunnel), and connecting
  needs a named admin account where root is blocked on custom domains.

### Added

- **Claude connector** (System → Claude connector): connect Claude (or any
  MCP client) to Pylon at `https://<your Pylon>/mcp`. Off until an admin turns
  it on; Claude signs in with OAuth (PKCE), and a Pylon admin approves each
  connection on a consent page. Connected clients are listed with when they
  were last used, and **Disconnect** ends one at once.
  - Claude can read: status and what needs attention, recent errors and
    their logs, the activity log, backups, scheduled jobs, runs and targets.
    Never secrets or keys.
  - With **Let Claude suggest and request changes** on, Claude can ask to run
    or pause a job, check backups or take a host config copy. Nothing
    changes until an admin approves it on the connector page; it then runs
    with that admin's Proxmox rights. Backup runs can be allowed to start at
    once. Claude can also leave suggestions for the roadmap.
  - Every connection, request, approval and suggestion is in the audit log
    as "claude (via <admin>)".
- The sidebar menu scrolls on short windows, so the account and theme
  buttons stay visible.
- **Needs attention** at the top of the Overview: failed, partial or overdue
  backup jobs, failed backup checks, S3 targets that can't be reached
  (checked every 10 minutes), a failed host config copy or restore, offline
  nodes and agents, storage over 90% full, scheduled work without an API
  token, and an update that didn't work. Each item links to where it's
  fixed; "Nothing needs attention" when all is well.
- **Changelog** page (System → Changelog): what changed in each version,
  built into Pylon so it matches the running version and works offline. The
  "Pylon was updated" banner opens it.
- **`/health`** for uptime monitors, without a sign-in: `200` and `ok` with
  the version, or `503` and `degraded` with the failed check (data directory
  not writable, Proxmox API unreachable).

### Security

- **Sign-in limits:** ten failed sign-ins for an account, or twenty from one
  address, within 15 minutes block further tries for 15 minutes, with a clear
  message; Proxmox isn't asked meanwhile, and the limits survive restarts.
  Behind a Cloudflare Tunnel or reverse proxy on the node or local network,
  the visitor's real address is used, here and in the audit log.
- **Secrets encrypted at rest:** S3 secret keys, the API token, job and host
  copy passphrases and the session secret are stored with AES-256-GCM, each
  bound to its field. Forms never show a saved secret again.

## [0.6.0] - 2026-11-30

### Before you upgrade

- Host cleanup, the ISO library and host config backup run on other nodes
  through their Pylon agent, so each agent needs 0.6.0 too. Agents update
  themselves daily; until then their nodes answer "update Pylon first".
- Nothing new runs by itself: host cleanup and host config backup are off
  until you turn them on, and every cleanup starts with a preview.
- Host config copies hold secrets (`/etc/pve/priv`, SSH host keys), so they
  always need an encryption key. Keep the private key or passphrase
  somewhere outside the cluster: without it the copies can't be read.
- These features were tested against Pylon's simulated cluster, not yet on
  a real node. Before relying on them, preview one cleanup, send one ISO,
  take one host copy and unpack it, and download and restore one backup.
- Network changes (bridges, VLANs) take effect only when you click Apply
  configuration, as in Proxmox. A wrong change to the interface with the
  node's address can cut off access to the node.

### Added

- **ISO & template library** (Protection → ISO library) keeps install images
  and container templates in an S3 target (`library/iso/…`,
  `library/vztmpl/…`), each with a SHA-256 manifest. Pick files on any node
  with Pylon and upload them; send library files to any node's storage
  (local or shared), where they're checked against the manifest before
  they're saved. A file that doesn't match is never kept, and nothing is
  overwritten unless you tick Replace. The node streams straight to and from
  S3, through its agent on other nodes.
  - **One copy for all nodes:** each library file shows which nodes can
    already use it (a copy on shared storage counts for every node that has
    that storage). **Share to all nodes** plans the fewest copies, shown
    before anything is sent: one copy on shared storage (NFS, CIFS…) that
    the nodes have in common, and a node's own copy only where no shared
    storage reaches it.
  - **Remove local duplicates** deletes a node's local ISO or template when
    the same file (name and size) is on shared storage that node can use.
    An ISO still attached to a VM is kept.
- **Host config backup** (Protection → Host config) copies each node's own
  configuration to S3 every day: `/etc/pve` (guest and cluster config,
  storage, users, certificates), network, hosts, DNS, fstab, SSH host keys
  and root's authorized keys, apt sources, kernel and module options, cron,
  and any extra paths you add, plus Pylon's settings, the installed package
  list, the Proxmox version, the disk/ZFS/LVM layout and a step-by-step
  `pylon/RESTORE.md`. Copies are always encrypted (age public key or
  passphrase), keep the newest N per node, run on every node at once
  (agents included), and can be downloaded or taken by hand from the page.
- Backup history shows library transfers and host config copies, with a
  **Library & hosts** filter.
- **Download a backup** to your computer from the Restore tab: as stored
  (the `.age` file) or decrypted on the way with the private key or
  passphrase. The key is checked before anything is sent and never appears
  in a URL; each download link works once, for two minutes.
- **Upload a backup** from your computer (Restore → Upload backup): a vzdump
  archive with vzdump's own name, e.g. from an old server or an earlier
  download. It's encrypted on the way like a job of your choice, to a public
  key, with a passphrase, or not at all (already-encrypted `.age` files are
  stored as they are), with progress and cancel. It then lists, checks and
  restores like any other backup. Nothing is left in the bucket if an upload
  is cancelled or cut short, and an existing backup is never overwritten.

- **Host cleanup** (System → Host cleanup) frees disk space on the node
  Pylon runs on. Nothing in S3 is touched. Each rule is optional:
  - Rotated log files under /var/log (syslog.2.gz, pveproxy/access.log.1…)
    older than N days. Live log files are never touched.
  - Archived systemd journal files older than N days (what
    `journalctl --vacuum-time` does).
  - Proxmox task logs older than N days (off by default).
  - Local vzdump backups on the node's backup storages older than N days,
    always keeping the newest few of each guest. They're deleted through the
    Proxmox API, which removes their .log and .notes too; protected backups
    and Proxmox Backup Server storages are skipped (off by default).

  **Preview** lists every file and how much space it frees before anything
  is deleted. Rules can also run every day at 04:20 (scheduled runs delete
  local backups with the API token from Settings). Each cleanup is in the
  audit log. Every node with a Pylon agent can be cleaned too: pick the
  node at the top of the page, and the daily run covers all of them. Shared
  backup storage (NFS, CIFS…) is only cleaned from the hub's node, since
  every node sees the same files. An agent must run this version of Pylon
  to be cleaned.
- **Network** (Datacenter → Network) shows each node's bridges, Ethernet
  ports, bonds and VLANs, and under each bridge the VMs and containers
  connected to it: their network device, VLAN tag, MAC, state and IP
  addresses. Addresses come live from containers and from the QEMU guest
  agent, or from the configured static address (marked as such) when the
  guest is stopped or has no agent. Search finds a guest by name, IP or MAC.
  With `Sys.Modify` you can add Linux bridges and VLANs, edit an interface's
  address, gateway, ports, VLAN awareness and comment, and remove ones no
  guest uses. Like in Proxmox, changes wait until you **Apply
  configuration** (or **Revert**), and Proxmox checks your permissions.

## [0.5.0] - 2026-11-30

### Before you upgrade

- Checking a backup downloads the whole archive from S3, which some
  providers charge for. "Check each backup after it's uploaded" is off for
  existing jobs; turn it on per job.
- The VM image (VMA) check follows Proxmox's published format but hasn't been
  run against real vzdump output yet. Check one real VM backup you know
  restores fine; if that check fails, the check is wrong, not the backup.

### Added

- Backup checks: Pylon downloads a backup from S3 and checks it without
  restoring it. The file's size and SHA-256 must match the manifest written
  at upload (catching truncated uploads and corruption in the bucket); it
  must decrypt (with the job's passphrase, or a private key you enter for the
  check); it must decompress to the end (zstd, gzip); and the VM image (VMA:
  header and every extent) or container archive (tar: every entry) inside
  must read through. Backups encrypted to a public key get the checksum check
  unless you give the private key; lzo archives skip the content check.
  - **Restore** tab: a check badge on each backup, a check button per
    backup, and **Check latest** for the newest backup of each guest.
  - Jobs: **Check each backup after it's uploaded**. The check runs before
    retention, so a backup that fails it never causes an older one to be
    pruned.
  - Checks appear in Backup history (with a **Checks** filter) and the audit
    log, and each backup's latest result is kept in `verifications.json`.
- The demo's fake vzdump writes real VMA and tar archives (compressed as
  asked), so demo backups pass the checks.

### Fixed

- The audit log now names update actions (started an update, changed
  automatic updates) instead of showing their internal names.

## [0.4.0] - 2026-11-30

### Before you upgrade

- **root@pam can't sign in on a domain name any more** (for example
  pylon.example.com through a Cloudflare Tunnel or reverse proxy). If that's
  how you reach Pylon, first sign in by the node's IP address and create an
  Administrator account under System → Users, or allow root again under
  Settings → "Sign-in on custom domains".
- Rights now come from separate Proxmox privileges. Accounts with
  `Sys.Modify` but without `VM.Backup` or `VM.Allocate` on `/` can no longer
  run backups or restores from Pylon; Settings → "Your access" shows what
  each account has.
- "All guests" jobs now cover every node with Pylon. Once you pair agents on
  other nodes, their guests are added to those jobs.
- Sign-ins now survive updates, so this is the last update that signs
  everyone out.

### Added

- **Multiple nodes.** One Pylon (the hub) now backs up guests on every node
  of its cluster through a Pylon agent on each other node. System → Nodes
  shows each node and its agent, and **Add agent** gives the commands to
  run on the node: install, `pylon agent pair <hub> <code>` (a one-time code
  plus the hub's certificate fingerprint, which the agent pins), and a
  restart. A paired node runs as an agent with no UI; `pylon agent status`
  and `pylon agent unpair` manage it. Agents connect out to the hub and
  long-poll over HTTPS, run vzdump and send backups straight to S3, and
  stream their log and progress back. Pairing, codes and removals are in the
  audit log.
- Jobs follow guests: each backup runs on the node the guest is on when the
  job starts, and nodes back up in parallel. "All guests" now means every
  node with Pylon; guests on nodes without it are skipped with a note in the
  run log. The job editor lists guests by node and marks nodes without Pylon.
- Restores can go to any node with Pylon (a new Node field). Restoring over a
  guest that lives on another node is refused before anything downloads.
- The demo has an agent for its second node, pve2.
- Updates page (System → Updates): this Pylon's version, the latest release
  and its notes (checked on GitHub every 6 hours, or with **Check now**), the
  result of the node's last update check and when the next one runs, and each
  node's version. Administrators can update now, retry a release that failed
  to start, and switch automatic updates on or off. The top bar shows when an
  update is available, and each browser is told once after Pylon is updated.
  Starting an update and switching automatic updates are in the audit log.
- `pylon-update` records each run's outcome in `update-state.json` (up to
  date, updated, waited for a backup, rolled back, …) for the Updates page.

- Users page (System → Users): add, edit, disable and remove Proxmox
  accounts, set their passwords, and give each a role: **Administrator**
  (Proxmox's Administrator role), **Operator** (a `PylonOperator` role Pylon
  creates: backups, restores, power actions, audit log) or **Read-only**
  (`PVEAuditor`). Accounts are made in the `pve` realm. Every change is made
  with your own Proxmox login and recorded in the audit log, and disabling,
  removing, re-roling or resetting someone's password signs them out of Pylon.
  You can't change your own role, disable or remove yourself, or change
  root@pam's role here. Needs Permissions.Modify and User.Modify on `/`.
- root@pam can't sign in when Pylon is opened by a domain name, such as
  through a Cloudflare Tunnel or reverse proxy. It still works on localhost,
  IP addresses and the node's own names (hostname and its `/etc/hosts`
  names). Pylon checks `X-Forwarded-Host` before `Host`, and any request with
  Cloudflare's `Cf-Connecting-IP` header counts as a custom domain. The check
  happens before Proxmox is asked, so root's password can't be tried from the
  domain, and an open root session ends if the address stops counting as
  local. Settings → "Sign-in on custom domains" adds extra local names or
  allows root everywhere; it won't save a change that would sign out the root
  session making it. The sign-in page says when root is refused.

- Separate rights instead of "Sys.Modify means everything". Each comes from
  a Proxmox privilege on `/`: **VM.Backup** runs jobs and one-off backups and
  cancels runs, **VM.Allocate** restores, **Sys.Modify** changes targets,
  jobs and settings and deletes backups or history, and **Sys.Audit** (or
  Sys.Modify) reads the audit log. Buttons you can't use are hidden, and the
  sidebar shows your role (Administrator, Operator, Configurator or
  Read-only). Settings has a "Your access" card listing each right and the
  privilege behind it. Rights are re-read from Proxmox every hour while you're
  signed in.
- Audit log (System → Audit log): sign-ins (including failed ones),
  sign-outs, changes to targets, jobs and settings with what changed, backups
  and restores started by hand, cancelled runs, and deleted backups and
  history entries, each with the user and their IP address. Filter by area,
  failed actions or text, and export to CSV. Secret keys, token secrets and
  passphrases are recorded only as "changed". The last 5,000 entries are kept
  in `audit.jsonl` in the data directory.
- The demo has two more users to try the rights: `operator@pve` (backups and
  restores) and `viewer@pve` (read-only), both with password `demo`.

### Changed

- Retention now counts a guest's backups in every node's folder of the
  bucket, so a guest that migrated keeps one history.
- A guest's S3 backups (in its detail panel) include those made on other
  nodes.
- Sign-ins survive Pylon restarts and updates. Sessions are saved in
  `sessions.json` (root-only), keyed by a hash of the cookie, so the file
  never holds a usable cookie. A session still ends after 8 hours idle or 24
  hours in total, and the 24-hour limit now really applies: renewing the
  Proxmox ticket used to reset it.

### Fixed

- `pylon-update` on agent nodes: it checked that Pylon came back by calling
  its web UI, which agents don't have, so it would have rolled back every
  update; and it looked for running backups in the hub's history, so it could
  have restarted an agent mid-backup. Agents now write `agent-status.json`,
  which the updater reads for both.
- Cancelling a backup could take until vzdump finished: only vzdump itself
  was stopped, and a child process (tar, vma, a compressor) kept the stream
  open. Cancel now signals vzdump's whole process group and stops the upload
  straight away.

## [0.3.0] - 2026-11-27

### Added

- Schedule builder for backup jobs: daily at a chosen time, weekly on chosen
  days, monthly on a chosen day, every 2–12 hours from a start time, hourly
  at a chosen minute, custom cron, or manual only. It shows the next three
  run times in the node's time zone, and existing jobs open with their current
  schedule filled in. Job cards describe the schedule in words, e.g.
  "Mon, Wed, Fri at 01:45".

### Changed

- Restores stage the downloaded archive under a Pylon-only name
  (`…-pylon-restore-<id>.vma.zst`) and record it while the restore runs. If
  Pylon is stopped mid-restore, the leftover file is deleted the next time
  Pylon starts. Only files carrying that marker are ever deleted, so your own
  vzdump backups in the same folder are never touched. Leftovers in Pylon's
  vzdump temp folder are cleared at start-up too.

## [0.2.2] - 2026-11-27

### Fixed

- Manual backups ("Run now", "Back up to S3") failed with "no matching guests
  on node …" once an API token without permissions was saved, because they
  listed guests with the token. They now run with the logged-in user's own
  Proxmox login. Scheduled jobs still use the token, and restores prefer it.
- "No matching guests" now says why: the token or account can't see any guests
  (with the Privilege Separation fix), the guest is on another node, it's a
  template, it's excluded in the job, or it doesn't exist.

## [0.2.1] - 2026-11-27

### Fixed

- The API token instructions told you to create a token named
  `root@pam!pylon`, which Proxmox rejects ("tokenid: value does not match the
  regex pattern"). The Token ID in Proxmox is just `pylon`; `root@pam!pylon` is
  the full ID it shows afterwards. Settings now walks through the steps.

### Changed

- Settings has separate Token ID and Secret boxes, matching what Proxmox
  shows. A full `user@realm!name=secret` pasted into the Token ID box still
  works.
- Pylon checks the token with Proxmox before saving it. A token Proxmox
  rejects isn't saved, and if the token can't back up guests (usually
  Privilege Separation left on) you get a warning saying how to fix it.

## [0.2.0] - 2026-11-27

### Added

- Advanced vzdump options on backup jobs and on one-off "Back up to S3":
  I/O priority, read limit, lock and stop wait, zstd and pigz threads,
  excluded paths for containers, notes template, temp directory, fleecing and
  performance settings. Options that would break streaming to S3 (such as
  `--storage`, `--dumpdir` or `--script`) are rejected.
- Backup history: delete a finished run from its row or its log window, and
  "Delete failed" removes every failed run at once. A "Failed" filter shows
  just those. Only the history entry is removed; nothing in S3 changes.

### Fixed

- Backups of unprivileged containers failed with "tar … failed: exit code 2".
  vzdump runs tar as the container's mapped root user (e.g. uid 100000), which
  couldn't get into Pylon's data directory. The directory is now passable but
  not listable (0711); the files holding secrets stay readable by root only.
  Existing installs are fixed on the first backup after updating.
- A failed backup's error no longer includes vzdump's whole shell command
  (e.g. "tar command failed: exit code 2"). The full text is still in the log.

## [0.1.1] - 2026-11-27

### Fixed

- Backups failed with "can't use storage 'local' for backups - wrong content
  type" on nodes whose `local` storage isn't set to hold backups. Pylon now
  gives `vzdump` its own working directory, so no backup storage is needed to
  back up to S3.
- Restores no longer assume the `local` storage. Pylon asks Proxmox which
  storages on the node accept backups and stages the archive in one of them,
  preferring the configured one, then node-local, then shared. If none can be
  used, the error says how to fix it.
- When `vzdump` fails, the error now shows its own message instead of only
  "exit status 255".
- Overview: a failed Proxmox task's error message no longer pushes past the
  "Recent tasks" card. Tasks show a short Failed / Warnings / Running / OK
  badge with the error on its own line (truncated on the Overview, in full on
  the Tasks page), and node shells are labelled "Node shell".
- The header says "1 node online" instead of "1 nodes online".

## [0.1.0] - 2026-11-27

First release. Pylon has been tested end to end against a simulated cluster
and in-memory S3, but not yet against a real Proxmox VE node. Try it on a
spare node first.

### Added

- Web UI for Proxmox VE: cluster overview with per-node gauges and charts;
  VM and container list with search, filters and start / shut down / reboot /
  stop; per-guest drawer with CPU, memory and network charts, config and that
  guest's S3 backups; storage and task pages with task logs.
- Sign-in with Proxmox accounts (PAM and PVE realms, TOTP). Actions run as the
  signed-in user, so Proxmox permissions apply.
- S3 backups: `vzdump --stdout` streamed straight into an S3 multipart upload
  with no local staging. Works with AWS S3, Cloudflare R2, Backblaze B2,
  Wasabi, MinIO and other S3-compatible stores, with provider presets and a
  connection test that checks write access.
- Client-side encryption with age (public key or passphrase) before upload.
- Retention with the same rules as Proxmox Backup Server (keep last, daily,
  weekly, monthly, yearly). A guest whose latest backup failed is never pruned.
- Scheduled backup jobs (cron), "all guests on this node" with exclusions,
  snapshot / suspend / stop modes, compression choice, bandwidth limit, and
  one-off "Back up to S3" from a guest.
- Restore to a new VMID (with new MAC addresses) or over the original, to any
  storage, with optional start. Checks for VMID conflicts before downloading.
- Run history with live per-guest progress, logs and cancel.
- A manifest next to each archive (SHA-256, guest name, job, encryption).
- Light and dark themes and a phone layout.
- Demo mode (`--demo`) with a simulated two-node cluster and in-memory S3.
- Single static binary with the UI embedded, for Linux amd64 and arm64.
- One-line install on a Proxmox VE node
  (`curl -fsSL …/releases/latest/download/install.sh | sh`) that verifies the
  download and sets up the systemd service.
- Automatic updates: a daily `pylon-update` timer installs new stable
  releases after checking their SHA-256, waits while a backup or restore is
  running, and rolls back if the new version doesn't start. `pylon-update
  --check`, `--version` and `--force` for doing it by hand.
- Automatic releases: adding a version to this changelog on `main` builds,
  tests, tags and publishes it, with that section as the release notes.

### Known limitations

- Every backup is a full archive; no deduplication or incrementals.
- Backups cover guests on the node Pylon runs on; install it on each node.
- With the default 64 MiB part size, one backup can be at most about 625 GiB.
  Raise the target's part size for larger guests.
- Restores stage the archive in the node's dump directory first.
- Doesn't create VMs or manage networking, firewall, HA, Ceph or users yet.

[Unreleased]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.8.1...HEAD
[0.8.1]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.8.0...v0.8.1
[0.8.0]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.2.2...v0.3.0
[0.2.2]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/releases/tag/v0.1.0
