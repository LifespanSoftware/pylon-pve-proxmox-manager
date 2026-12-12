export class ApiError extends Error {
  constructor(public status: number, message: string, public body?: any) {
    super(message)
  }
}

export let onUnauthorized: () => void = () => {}
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn
}

/** Called when Pylon answers that it's in maintenance mode (for non-admins). */
export let onMaintenance: (message: string) => void = () => {}
export function setMaintenanceHandler(fn: (message: string) => void) {
  onMaintenance = fn
}

export async function api<T = any>(path: string, opts: { method?: string; body?: any; form?: Record<string, any> } = {}): Promise<T> {
  const headers: Record<string, string> = { 'X-Pylon': '1' }
  let body: BodyInit | undefined
  if (opts.form) {
    const p = new URLSearchParams()
    for (const [k, v] of Object.entries(opts.form)) if (v !== undefined && v !== '') p.set(k, String(v))
    body = p
    headers['Content-Type'] = 'application/x-www-form-urlencoded'
  } else if (opts.body !== undefined) {
    body = JSON.stringify(opts.body)
    headers['Content-Type'] = 'application/json'
  }
  const res = await fetch(path, { method: opts.method || (body ? 'POST' : 'GET'), headers, body, credentials: 'same-origin' })
  const text = await res.text()
  let json: any = null
  try {
    json = text ? JSON.parse(text) : null
  } catch {
    /* not json */
  }
  if (res.status === 401 && !path.startsWith('/api/login')) onUnauthorized()
  if (res.status === 503 && json?.maintenance && !path.startsWith('/api/login')) onMaintenance(json.error)
  if (!res.ok) {
    const msg = json?.error || json?.message || (json?.errors ? Object.values(json.errors).join('; ') : '') || res.statusText
    throw new ApiError(res.status, String(msg).trim(), json)
  }
  return json as T
}

/** Calls the Proxmox API through Pylon's proxy and unwraps `data`. */
export async function pve<T = any>(path: string, opts: { method?: string; form?: Record<string, any> } = {}): Promise<T> {
  const r = await api<{ data: T }>('/api/pve' + path, { method: opts.method, form: opts.form })
  return r?.data
}

// ---------- types ----------
export interface Rights { backup: boolean; restore: boolean; configure: boolean; audit: boolean; users: boolean }
export interface Me {
  user: string; admin: boolean; rights: Rights; role: string; node: string; version: string; demo: boolean
  host?: string; customDomain?: boolean; rootBlockedHere?: boolean; isRoot?: boolean
  privileges: { Right: keyof Rights; Privilege: string; Label: string }[]
  features?: Record<string, boolean>; maintenance?: boolean; sessionId?: string
}

/** A feature is on unless the server says it's switched off. */
export const featureOn = (me: Me, id: string) => me.features?.[id] !== false

export interface NodeInfo {
  node: string; online: boolean; role: 'hub' | 'agent' | 'none'; agentId?: string; connected?: boolean; version?: string
  lastSeen?: string; pairedAt?: string; pairedBy?: string; remote?: string; versionMismatch?: boolean
}
export interface UpdateStatus {
  current: string; release: boolean; updateAvailable?: boolean; checked?: string; latestError?: string
  latest?: { tag: string; name: string; url: string; notes: string; published: string }
  lastRun?: { time: string; result: string; current: string; latest: string; message: string; check: boolean }
  failed?: string; managed: boolean; autoUpdate?: boolean; running?: boolean; nextRun?: string
  nodes: { node: string; role: 'hub' | 'agent'; version?: string; behind: boolean }[]
  backups?: { name: string; time: string; from: string; to: string; size: number }[]
  versions?: KeptVersion[]; hold?: string; progress?: UpdateProgress
  when?: { time: string; zone: string; describe: string; nodeZone: string }
}
export interface KeptVersion { version: string; schema: number; kept: string; size: number; canGoBack: boolean; why?: string }
export interface UpdateProgress {
  action: 'update' | 'rollback'; from: string; to: string; started: string; updated: string
  step: string; percent: number; done: boolean; ok: boolean; message?: string; log?: string[]
}
export interface PylonRole { id: string; label: string; pveRole: string; help: string }
export interface UserAccount {
  userid: string; realm: string; enabled: boolean; expire?: number; email?: string; firstname?: string; lastname?: string; comment?: string
  role: 'admin' | 'operator' | 'viewer' | 'custom' | 'none'; other?: string[]; isRoot: boolean; isYou: boolean
}

export interface AuditEntry { time: string; user: string; action: string; object?: string; detail?: string; ok: boolean; error?: string; remote?: string }

export interface Resource {
  id: string; type: 'qemu' | 'lxc' | 'node' | 'storage'; node: string; vmid?: number; name?: string; status: string
  storage?: string; plugintype?: string; content?: string; shared?: number; tags?: string
  cpu?: number; maxcpu?: number; mem?: number; maxmem?: number; disk?: number; maxdisk?: number; uptime?: number
  template?: number; netin?: number; netout?: number
}

export interface Task { upid: string; node: string; type: string; id: string; user: string; starttime: number; endtime?: number; status?: string }

export type TargetKind = 's3' | 'folder' | 'smb'

export interface Target {
  id: string; name: string; kind?: TargetKind; path?: string; share?: string; domain?: string; smbVersion?: string
  endpoint: string; region?: string; bucket: string; prefix?: string; accessKey: string
  secretKey?: string; useSSL: boolean; pathStyle: boolean; storageClass?: string; partSizeMB?: number; hasSecret?: boolean
}

/** Where a target keeps its backups, in a few words. */
export function targetWhere(t: Target): string {
  const sub = (t.prefix || '').replace(/^\/+|\/+$/g, '')
  const join = (base: string) => sub ? base.replace(/\/+$/, '') + '/' + sub : base
  if (t.kind === 'folder') return join(t.path || '')
  if (t.kind === 'smb') return join(t.share || '')
  return join(t.bucket)
}

export const TARGET_KINDS: Record<TargetKind, string> = { s3: 'S3 bucket', folder: 'Local folder', smb: 'SMB share' }

export interface Retention { keepLast: number; keepDaily: number; keepWeekly: number; keepMonthly: number; keepYearly: number }

export interface Job {
  id: string; name: string; enabled: boolean; schedule: string; targetId: string; vmids: number[]; all: boolean; exclude?: number[]
  mode: string; compress: string; encryptRecipient?: string; encryptPassphrase?: string; hasPassphrase?: boolean
  retention: Retention; notes?: string; bandwidthMBps?: number; options?: VzdumpOption[]; verifyAfter?: boolean; noSuccessEmail?: boolean; next?: string; lastRun?: Run
}

export interface GuestResult { vmid: number; type: string; name: string; node?: string; check?: 'ok' | 'partial' | 'failed'; note?: string; status: string; error?: string; key?: string; bytes: number; durationSeconds: number; pruned: number }

export interface Run {
  id: string; kind: 'backup' | 'restore' | 'verify' | 'library' | 'host'; jobId?: string; jobName: string; targetId: string; trigger: string; user?: string
  started: string; finished?: string; status: 'running' | 'ok' | 'warning' | 'error'; guests: GuestResult[] | null; log?: string[]
}

export interface Verification { key: string; status: 'ok' | 'partial' | 'failed'; checked: string; bytes: number; detail: string; error?: string; durationSeconds: number }
export interface Backup { key: string; node: string; type: string; vmid: number; time: string; size: number; encrypted: boolean; format: string; verify?: Verification }

export interface Manifest { key: string; sha256: string; size: number; guestName: string; notes?: string; job?: string; node: string; encryption?: string; created: string; durationSeconds: number; pylonVersion: string }

export interface Overview {
  targets: number; hasApiToken: boolean
  jobs: { id: string; name: string; enabled: boolean; next?: string; lastRun?: Run }[]
  recentRuns: Run[]; week: { ok: number; failed: number; bytes: number }
}

export interface Settings { node: string; pveUrl: string; insecureTLS: boolean; dumpDir: string; dumpStorage: string; hasApiToken: boolean; apiTokenId: string; apiToken?: string; apiTokenSecret?: string; warning?: string; allowRootOnCustomDomain?: boolean; localNames?: string[] }

export interface VzdumpOption { key: string; value: string }
export interface OptionSpec { key: string; label: string; kind: 'int' | 'string' | 'path'; min?: number; max?: number; repeatable?: boolean; placeholder?: string; help: string }

export interface AgeRule { enabled: boolean; days: number }
export interface CleanupSettings { auto: boolean; logs: AgeRule; journal: AgeRule; tasks: AgeRule; backups: { enabled: boolean; days: number; keepPerGuest: number } }
export interface CleanupItem { path: string; storage?: string; vmid?: number; size: number; time: string; error?: string }
export interface CleanupCategory { id: 'logs' | 'journal' | 'tasks' | 'backups'; label: string; enabled: boolean; rule: string; found: number; bytes: number; deleted: number; freed: number; failed: number; items: CleanupItem[]; more?: number; note?: string; error?: string }
export interface CleanupReport { time: string; dryRun: boolean; trigger: string; user?: string; node: string; durationSeconds: number; found: number; bytes: number; deleted: number; freed: number; failed: number; categories: CleanupCategory[] }
export interface CleanupNode { node: string; role: 'hub' | 'agent'; connected: boolean; version?: string; last?: CleanupReport }
export interface CleanupStatus { settings: CleanupSettings; nodes: CleanupNode[]; nextAuto?: string; node: string; hasApiToken: boolean; available: boolean }

export interface FileManifest { key: string; kind: string; name: string; sha256: string; size: number; node: string; storage?: string; encryption?: string; created: string; durationSeconds: number; pylonVersion: string; files?: number }
export interface S3File { key: string; kind: 'iso' | 'vztmpl' | 'host'; name: string; node?: string; time: string; size: number; encrypted: boolean; manifest?: FileManifest }
export interface NodeFile { volid: string; storage: string; kind: 'iso' | 'vztmpl'; name: string; size: number; ctime: number; shared: boolean }
export interface NodeStorage { storage: string; type: string; shared: boolean; kinds: ('iso' | 'vztmpl')[]; avail: number }
export interface NodeFiles { node: string; storages: NodeStorage[]; files: NodeFile[] }
export interface HostBackup {
  enabled: boolean; targetId: string; schedule: string; keep: number; encryptRecipient?: string; encryptPassphrase?: string; extraPaths?: string[]
  hasPassphrase?: boolean; next?: string; paths?: string[]; nodes?: string[]; noAgent?: string[]; copies?: S3File[]; copiesError?: string; hasApiToken?: boolean
}
export interface Placement { node: string; storage: string; shared: boolean; size: number }
export interface LibraryWhere { nodes: string[]; where: Record<string, Placement[]> }
export interface SharePlan { node: string; storage: string; shared: boolean; names: string[]; covers: string[]; runId?: string; error?: string }
export interface ShareResult { nodes: string[]; plan: SharePlan[]; skipped: { name: string; node?: string; why: string }[] }
export interface Dupe { volid: string; kind: string; name: string; size: number; shared: string; used?: string; error?: string; done: boolean }
export interface AttentionItem { id: string; level: 'err' | 'warn'; title: string; detail?: string; link?: string }

export interface SessionInfo { id: string; user: string; device: string; remote?: string; created: string; lastSeen: string; current: boolean }
export interface Alert { id: string; key: string; time: string; level: 'err' | 'warn' | 'info'; title: string; detail?: string; link?: string; read: boolean; count?: number; sent?: string[]; failed?: string }
export interface AlertSettings { email: boolean; emailTo?: string[]; ntfyUrl?: string; ntfyToken?: string; warnings?: boolean; hasNtfyToken?: boolean; emailReady?: boolean }
export interface EmailSettings { host?: string; port?: number; security?: 'starttls' | 'tls' | 'none'; username?: string; password?: string; from?: string; skipVerify?: boolean; hasPassword?: boolean }
export interface Feature { id: string; label: string; help: string; default: boolean; on: boolean }
export interface Maintenance { enabled: boolean; message?: string; since?: string; by?: string }
export interface KBStatus { url: string; hasKey: boolean; from: 'environment' | 'settings'; configured: boolean; savedUrl?: string; savedHasKey?: boolean }
export interface Invite { id: string; userid: string; email: string; role: string; by: string; created: string; expires: string; accepted?: string; status: 'waiting' | 'accepted' | 'cancelled' | 'expired' }

export interface CheckMark { mark: 'pass' | 'fail'; note?: string; by: string; text: string; at: string }
export interface CheckRun { ok: boolean; pending?: boolean; message: string; at: string; ms: number }
export interface CheckDef { itemId: string; spec: any; covers: 'all' | 'part'; byHand?: string; savedBy: string; at: string; last?: CheckRun }
export interface ChecklistLine { id: string; version: string; n: number; text: string; mark?: CheckMark; claude?: CheckMark; check?: CheckDef; state: 'pass' | 'fail' | 'open'; changed?: boolean }
