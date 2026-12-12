import { Fragment, useEffect, useMemo, useRef, useState } from 'react'
import { ArchiveRestore, CalendarClock, Disc3, Download, ServerCog, Upload, CheckCircle2, ShieldAlert, ShieldCheck, ShieldQuestion, CloudUpload, Copy, Database, FileText, FolderOpen, KeyRound, ListChecks, Lock, Network, Pencil, Play, Plus, RotateCcw, SlidersHorizontal, Square, Trash2, X, XCircle } from 'lucide-react'
import { api, Backup, Job, Manifest, OptionSpec, Run, Target, TARGET_KINDS, targetWhere, Verification, VzdumpOption } from '../api'
import { buildSchedule, DAY_NAMES, describeSchedule, EVERY_HOURS, Freq, hhmm, parseSchedule, Schedule, WEEK_ORDER } from '../schedule'
import { useMe, useResources } from '../App'
import { useBackupNodes } from './Nodes'
import { downloadBackup, DownloadModal, UploadModal } from './Transfers'
import { ago, bytes, Callout, Card, Confirm, dateTime, duration, Empty, Field, GuestIcon, Modal, RunBadge, Segmented, Spinner, StatusBadge, until, useToast, usePoll } from '../ui'

export default function Backups({ tab, go }: { tab: string; go: (to: string) => void }) {
  const tabs = [
    { id: 'jobs', label: 'Jobs', icon: CalendarClock },
    { id: 'targets', label: 'Targets', icon: Database },
    { id: 'snapshots', label: 'Restore', icon: ArchiveRestore },
    { id: 'history', label: 'History', icon: ListChecks },
  ]
  return (
    <div>
      <div className="page-head">
        <div>
          <h1>Backups</h1>
          <p>vzdump streamed straight to an S3 bucket, a folder or an SMB share, optionally encrypted, pruned automatically</p>
        </div>
      </div>
      <div className="tabs" role="tablist">
        {tabs.map((t) => (
          <button key={t.id} role="tab" aria-selected={tab === t.id} className={tab === t.id ? 'on' : ''} onClick={() => go(`backups/${t.id}`)}>
            <t.icon size={15} />{t.label}
          </button>
        ))}
      </div>
      {tab === 'targets' ? <TargetsTab /> : tab === 'snapshots' ? <SnapshotsTab /> : tab === 'history' ? <HistoryTab /> : <JobsTab go={go} />}
    </div>
  )
}

// =====================================================================
// Jobs
// =====================================================================

const emptyJob = (): Job => ({
  id: '', name: '', enabled: true, schedule: '30 2 * * *', targetId: '', vmids: [], all: false, mode: 'snapshot', compress: 'zstd',
  retention: { keepLast: 3, keepDaily: 7, keepWeekly: 4, keepMonthly: 6, keepYearly: 0 },
})

function JobsTab({ go }: { go: (to: string) => void }) {
  const me = useMe()
  const toast = useToast()
  const jobs = usePoll(() => api<Job[]>('/api/jobs'), 5000)
  const targets = usePoll(() => api<Target[]>('/api/targets'), 0)
  const [edit, setEdit] = useState<Job | null>(null)
  const [del, setDel] = useState<Job | null>(null)
  const [log, setLog] = useState<string | null>(null)
  const tname = (id: string) => targets.data?.find((t) => t.id === id)?.name || '—'

  const run = async (j: Job) => {
    try {
      const r = await api<{ runId: string }>(`/api/jobs/${j.id}/run`, { method: 'POST' })
      toast('ok', `“${j.name}” started`)
      setLog(r.runId)
      jobs.reload()
    } catch (e: any) { toast('err', e.message) }
  }

  if (targets.data && targets.data.length === 0) {
    return (
      <Card>
        <Empty icon={<Database size={20} />} title="Add a backup target first" action={me.rights.configure && <button className="btn primary" onClick={() => go('backups/targets')}><Plus size={15} />Add a target</button>}>
          Backups go to any S3-compatible object store: AWS S3, Cloudflare R2, Backblaze B2, Wasabi or your own MinIO.
        </Empty>
      </Card>
    )
  }

  return (
    <div className="stack">
      <div className="row">
        <span className="muted">{jobs.data?.length ?? 0} jobs</span>
        <div className="spacer" />
        {me.rights.configure && <button className="btn primary" onClick={() => setEdit({ ...emptyJob(), targetId: targets.data?.[0]?.id || '' })}><Plus size={15} />New backup job</button>}
      </div>
      {!jobs.data ? <Spinner /> : jobs.data.length === 0 ? (
        <Card><Empty icon={<CalendarClock size={20} />} title="No backup jobs yet">Create a job to back up guests to S3 on a schedule.</Empty></Card>
      ) : (
        <div className="grid g2">
          {jobs.data.map((j) => {
            const lr = j.lastRun
            const running = lr?.status === 'running'
            return (
              <div className="card" key={j.id}>
                <div className="card-head">
                  <div className="icon-tile"><CloudUpload size={16} /></div>
                  <div style={{ minWidth: 0 }}>
                    <h2 className="ellipsis">{j.name}</h2>
                    <div className="small muted">{describeSchedule(j.schedule)} → {tname(j.targetId)}</div>
                  </div>
                  <div className="spacer" />
                  {!j.enabled ? <span className="badge">Disabled</span> : lr ? <RunBadge status={lr.status} /> : <span className="badge">Never run</span>}
                </div>
                <div className="card-body stack" style={{ gap: 12 }}>
                  <div className="row wrap small" style={{ gap: 6 }}>
                    <span className="badge">{j.all ? 'All guests' : `${j.vmids.length} guest${j.vmids.length === 1 ? '' : 's'}`}</span>
                    <span className="badge">{j.mode}</span>
                    <span className="badge">{j.compress}</span>
                    {(j.encryptRecipient || j.hasPassphrase) && <span className="badge accent"><Lock size={11} />encrypted</span>}
                    <span className="badge">{retentionText(j.retention)}</span>
                    {!!j.options?.length && <span className="badge" title={j.options.map((o) => `--${o.key} ${o.value}`).join('\n')}><SlidersHorizontal size={11} />{j.options.length} vzdump option{j.options.length === 1 ? '' : 's'}</span>}
                  </div>
                  <div className="row small muted">
                    <span>Last: {lr ? `${ago(lr.started)} · ${(lr.guests || []).filter((g) => g.status === 'ok').length}/${(lr.guests || []).length} ok` : '—'}</span>
                    <div className="spacer" />
                    <span>{j.enabled && j.next ? `Next ${until(j.next)}` : ''}</span>
                  </div>
                  {(me.rights.backup || me.rights.configure || lr) && (
                    <div className="row">
                      {me.rights.backup && <button className="btn sm primary" onClick={() => run(j)} disabled={running}>{running ? <Spinner /> : <Play size={13} />}Run now</button>}
                      {lr && <button className="btn sm" onClick={() => setLog(lr.id)}><FileText size={13} />Log</button>}
                      <div className="spacer" />
                      {me.rights.configure && <>
                        <button className="btn sm ghost icon" title="Edit" onClick={() => setEdit(j)}><Pencil size={14} /></button>
                        <button className="btn sm ghost icon danger" title="Delete" onClick={() => setDel(j)}><Trash2 size={14} /></button>
                      </>}
                    </div>
                  )}
                </div>
              </div>
            )
          })}
        </div>
      )}
      {edit && <JobModal job={edit} targets={targets.data || []} onClose={() => setEdit(null)} onSaved={() => { setEdit(null); jobs.reload() }} />}
      {del && <Confirm title={`Delete “${del.name}”?`} danger confirm="Delete job" body="The job stops running. Backups it already made stay in the bucket." onClose={() => setDel(null)}
        onConfirm={async () => { await api(`/api/jobs/${del.id}`, { method: 'DELETE' }); toast('ok', 'Job deleted'); jobs.reload() }} />}
      {log && <RunModal id={log} onClose={() => setLog(null)} />}
    </div>
  )
}

function retentionText(r: Job['retention']) {
  const p = [r.keepLast && `${r.keepLast} last`, r.keepDaily && `${r.keepDaily}d`, r.keepWeekly && `${r.keepWeekly}w`, r.keepMonthly && `${r.keepMonthly}m`, r.keepYearly && `${r.keepYearly}y`].filter(Boolean)
  return p.length ? 'keep ' + p.join(' · ') : 'keep all'
}

function JobModal({ job, targets, onClose, onSaved }: { job: Job; targets: Target[]; onClose: () => void; onSaved: () => void }) {
  const toast = useToast()
  const { resources } = useResources()
  const { canRun, loaded } = useBackupNodes()
  const guests = resources.filter((r) => (r.type === 'qemu' || r.type === 'lxc') && !r.template).sort((a, b) => (a.node || '').localeCompare(b.node || '') || (a.vmid || 0) - (b.vmid || 0))
  const byNode = guests.reduce<Record<string, typeof guests>>((m, g) => { (m[g.node] ||= []).push(g); return m }, {})
  const [j, setJ] = useState<Job>(job)
  const [enc, setEnc] = useState<'none' | 'key' | 'pass'>(job.encryptRecipient ? 'key' : job.hasPassphrase ? 'pass' : 'none')
  const [keypair, setKeypair] = useState<{ publicKey: string; privateKey: string } | null>(null)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const set = (p: Partial<Job>) => setJ((x) => ({ ...x, ...p }))
  const setR = (k: keyof Job['retention'], v: string) => setJ((x) => ({ ...x, retention: { ...x.retention, [k]: Math.max(0, parseInt(v) || 0) } }))
  const toggle = (id: number) => set({ vmids: j.vmids.includes(id) ? j.vmids.filter((x) => x !== id) : [...j.vmids, id] })

  const save = async () => {
    setBusy(true)
    setErr('')
    const body: any = { ...j }
    if (enc === 'none') { body.encryptRecipient = ''; body.encryptPassphrase = ''; body.clearEncryption = true }
    if (enc === 'key') body.encryptPassphrase = ''
    if (enc === 'pass') body.encryptRecipient = ''
    try {
      await api(j.id ? `/api/jobs/${j.id}` : '/api/jobs', { method: j.id ? 'PUT' : 'POST', body })
      toast('ok', j.id ? 'Job saved' : 'Job created')
      onSaved()
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }

  return (
    <Modal wide title={j.id ? `Edit “${job.name}”` : 'New backup job'} onClose={onClose} footer={
      <>
        <label className="check" style={{ marginRight: 'auto' }}><input type="checkbox" checked={j.enabled} onChange={(e) => set({ enabled: e.target.checked })} />Enabled</label>
        <button className="btn" onClick={onClose}>Cancel</button>
        <button className="btn primary" onClick={save} disabled={busy}>{busy && <Spinner />}{j.id ? 'Save job' : 'Create job'}</button>
      </>
    }>
      {err && <Callout tone="err">{err}</Callout>}
      <div className="form-grid">
        <Field label="Name"><input className="input" value={j.name} onChange={(e) => set({ name: e.target.value })} placeholder="Nightly production" autoFocus /></Field>
        <Field label="Target">
          <select className="select input" value={j.targetId} onChange={(e) => set({ targetId: e.target.value })}>
            {targets.map((t) => <option key={t.id} value={t.id}>{t.name} · {targetWhere(t)}</option>)}
          </select>
        </Field>
        <div className="full"><ScheduleEditor value={j.schedule} onChange={(schedule) => set({ schedule })} /></div>
        <Field label="Mode" hint="Snapshot keeps guests running.">
          <Segmented value={j.mode} onChange={(v) => set({ mode: v })} options={[{ value: 'snapshot', label: 'Snapshot' }, { value: 'suspend', label: 'Suspend' }, { value: 'stop', label: 'Stop' }]} />
        </Field>

        <Field full label="Guests" hint={<>Each guest is backed up on the node it's on when the job runs, so jobs follow migrations. Nodes need Pylon: this one, or an agent (<a href="#/nodes">Nodes</a>).</>}>
          <div className="row wrap" style={{ marginBottom: 6 }}>
            <label className="check"><input type="checkbox" checked={j.all} onChange={(e) => set({ all: e.target.checked })} />All guests on nodes with Pylon (new guests are picked up automatically)</label>
          </div>
          <div className="stack" style={{ gap: 10, opacity: j.all ? 0.6 : 1 }}>
            {Object.entries(byNode).map(([node, list]) => {
              const ok = !loaded || canRun(node)
              return (
                <div key={node}>
                  <div className="small" style={{ fontWeight: 600, marginBottom: 4 }}>{node}{!ok && <span className="badge warn" style={{ marginLeft: 6 }}>no Pylon: {j.all ? 'skipped' : "can't back up"}</span>}</div>
                  <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(190px, 1fr))', gap: 6, opacity: ok ? 1 : 0.55 }}>
                    {list.map((g) => {
                      const on = j.all ? ok && !(j.exclude || []).includes(g.vmid!) : j.vmids.includes(g.vmid!)
                      return (
                        <label key={g.id} className="check card" style={{ padding: '7px 10px', borderColor: on ? 'var(--accent)' : undefined }}>
                          <input type="checkbox" checked={on} disabled={j.all && !ok} onChange={() => j.all ? set({ exclude: on ? [...(j.exclude || []), g.vmid!] : (j.exclude || []).filter((x) => x !== g.vmid) }) : toggle(g.vmid!)} />
                          <GuestIcon type={g.type} />
                          <span className="ellipsis"><b>{g.vmid}</b> {g.name}</span>
                        </label>
                      )
                    })}
                  </div>
                </div>
              )
            })}
          </div>
        </Field>

        <Field label="Compression">
          <select className="select input" value={j.compress} onChange={(e) => set({ compress: e.target.value })}>
            <option value="zstd">zstd (recommended)</option><option value="gzip">gzip</option><option value="lzo">lzo</option><option value="none">none</option>
          </select>
        </Field>
        <Field label="Bandwidth limit" hint="MiB/s, 0 = unlimited">
          <input className="input" type="number" min={0} value={j.bandwidthMBps || 0} onChange={(e) => set({ bandwidthMBps: parseInt(e.target.value) || 0 })} />
        </Field>
        <Field full label="Check backups" hint={<>Downloads each new archive again and checks its checksum, that it {enc === 'key' ? 'is intact (contents need the private key, which Pylon never has)' : 'decrypts, decompresses'} and that the archive inside reads through, before old backups are pruned. Costs one download per backup.</>}>
          <label className="check"><input type="checkbox" checked={!!j.verifyAfter} onChange={(e) => set({ verifyAfter: e.target.checked })} />Check each backup after it's uploaded</label>
        </Field>
        <Field full label="Email from Proxmox" hint="Proxmox emails a “vzdump backup status: backup successful” message for every guest it backs up. Untick to stop those; Pylon still alerts you when a backup fails (Settings → Email & alerts).">
          <label className="check"><input type="checkbox" checked={!j.noSuccessEmail} onChange={(e) => set({ noSuccessEmail: !e.target.checked })} />Email when a backup succeeds</label>
        </Field>

        <Field full label="Retention" hint="Same rules as Proxmox Backup Server. Older backups are deleted from the bucket after each run. All zeros keeps everything.">
          <div className="grid" style={{ gridTemplateColumns: 'repeat(5, minmax(0,1fr))', gap: 8 }}>
            {(['keepLast', 'keepDaily', 'keepWeekly', 'keepMonthly', 'keepYearly'] as const).map((k) => (
              <div key={k} className="field"><span className="small muted">{k.replace('keep', '')}</span><input className="input" type="number" min={0} value={j.retention[k]} onChange={(e) => setR(k, e.target.value)} /></div>
            ))}
          </div>
        </Field>

        <Field full label="Client-side encryption" hint="Encrypted with age on this host before upload. Your S3 provider only ever stores ciphertext.">
          <Segmented value={enc} onChange={setEnc} options={[{ value: 'none', label: 'Off' }, { value: 'key', label: 'Public key (recommended)' }, { value: 'pass', label: 'Passphrase' }]} />
        </Field>
        {enc === 'key' && (
          <Field full label="age public key" hint="Only the public key is stored. Keep the private key safe. Without it the backups can't be restored.">
            <div className="row">
              <input className="input mono" value={j.encryptRecipient || ''} onChange={(e) => set({ encryptRecipient: e.target.value })} placeholder="age1…" />
              <button className="btn" onClick={async () => { const k = await api('/api/keys/generate', { method: 'POST' }); setKeypair(k); set({ encryptRecipient: k.publicKey }) }}><KeyRound size={14} />Generate</button>
            </div>
          </Field>
        )}
        {keypair && enc === 'key' && (
          <div className="full">
            <Callout tone="warn">
              <b>Save this private key now.</b> It is shown only once and Pylon does not keep it. You need it to restore.
              <div className="row" style={{ marginTop: 8 }}>
                <div className="secret-box" style={{ flex: 1 }}>{keypair.privateKey}</div>
                <button className="btn sm" onClick={() => navigator.clipboard?.writeText(keypair.privateKey)}><Copy size={13} />Copy</button>
              </div>
            </Callout>
          </div>
        )}
        {enc === 'pass' && (
          <Field full label="Passphrase" hint={job.hasPassphrase ? 'Leave blank to keep the current passphrase.' : 'Stored on this host so scheduled jobs can encrypt. Needed again to restore.'}>
            <input className="input" type="password" value={j.encryptPassphrase || ''} onChange={(e) => set({ encryptPassphrase: e.target.value })} autoComplete="new-password" />
          </Field>
        )}
        <Field full label="Notes"><input className="input" value={j.notes || ''} onChange={(e) => set({ notes: e.target.value })} placeholder="Saved with each backup's manifest" /></Field>
        <div className="full"><OptionsEditor value={j.options || []} onChange={(options) => set({ options })} /></div>
      </div>
    </Modal>
  )
}

// =====================================================================
// Targets
// =====================================================================

const PROVIDERS: { id: string; name: string; endpoint: string; region: string; useSSL: boolean; pathStyle: boolean; hint: string }[] = [
  { id: 'aws', name: 'Amazon S3', endpoint: 's3.amazonaws.com', region: 'us-east-1', useSSL: true, pathStyle: false, hint: 'Use the bucket region, e.g. eu-west-2.' },
  { id: 'r2', name: 'Cloudflare R2', endpoint: '<account-id>.r2.cloudflarestorage.com', region: 'auto', useSSL: true, pathStyle: true, hint: 'No egress fees. Create an R2 API token with Object Read & Write.' },
  { id: 'b2', name: 'Backblaze B2', endpoint: 's3.us-west-004.backblazeb2.com', region: 'us-west-004', useSSL: true, pathStyle: false, hint: 'Use an application key ID and key. The endpoint is shown on the bucket page.' },
  { id: 'wasabi', name: 'Wasabi', endpoint: 's3.eu-central-1.wasabisys.com', region: 'eu-central-1', useSSL: true, pathStyle: false, hint: 'Wasabi bills a 90-day minimum per object, so plan retention to match.' },
  { id: 'minio', name: 'MinIO / self-hosted', endpoint: 'minio.lan:9000', region: 'us-east-1', useSSL: false, pathStyle: true, hint: 'Path-style addressing is usually needed for self-hosted servers.' },
  { id: 'custom', name: 'Other S3-compatible', endpoint: '', region: '', useSSL: true, pathStyle: false, hint: '' },
]

const NEW_TARGET: Record<'s3' | 'folder' | 'smb', Target> = {
  s3: { id: '', kind: 's3', name: '', endpoint: '', bucket: '', accessKey: '', useSSL: true, pathStyle: false },
  folder: { id: '', kind: 'folder', name: 'Local folder', path: '', endpoint: '', bucket: '', accessKey: '', useSSL: true, pathStyle: false },
  smb: { id: '', kind: 'smb', name: 'SMB share', share: '', endpoint: '', bucket: '', accessKey: '', useSSL: true, pathStyle: false },
}

function TargetsTab() {
  const me = useMe()
  const toast = useToast()
  const targets = usePoll(() => api<Target[]>('/api/targets'), 0)
  const [edit, setEdit] = useState<Target | null>(null)
  const [del, setDel] = useState<Target | null>(null)
  const [testing, setTesting] = useState('')

  const test = async (t: Target) => {
    setTesting(t.id)
    try {
      const r = await api('/api/targets/test', { body: { id: t.id } })
      r.ok ? toast('ok', `${t.name}: reachable, can read and write`) : toast('err', `${t.name}: ${r.error}`)
    } finally { setTesting('') }
  }

  return (
    <div className="stack">
      <div className="row wrap">
        <span className="muted">{targets.data?.length ?? 0} targets</span>
        <div className="spacer" />
        {me.rights.configure && <>
          <button className="btn" onClick={() => setEdit(NEW_TARGET.folder)}><FolderOpen size={15} />Add local folder</button>
          <button className="btn" onClick={() => setEdit(NEW_TARGET.smb)}><Network size={15} />Add SMB share</button>
          <button className="btn primary" onClick={() => setEdit(NEW_TARGET.s3)}><Plus size={15} />Add S3 bucket</button>
        </>}
      </div>
      {!targets.data ? <Spinner /> : targets.data.length === 0 ? (
        <Card><Empty icon={<Database size={20} />} title="No backup targets">Add an S3-compatible bucket, a folder on the node (a local or mounted disk) or an SMB share to send backups to.</Empty></Card>
      ) : (
        <Card flush>
          <table className="table">
            <thead><tr><th>Name</th><th>Kind</th><th>Where</th><th>Account</th><th /></tr></thead>
            <tbody>
              {targets.data.map((t) => (
                <tr key={t.id}>
                  <td><div className="guest-name"><div className="guest-icon">{t.kind === 'folder' ? <FolderOpen size={15} /> : t.kind === 'smb' ? <Network size={15} /> : <Database size={15} />}</div>{t.name}</div></td>
                  <td className="muted">{TARGET_KINDS[t.kind || 's3']}</td>
                  <td className="mono">{t.kind === 'folder' || t.kind === 'smb' ? targetWhere(t) : <>{t.bucket}{t.prefix ? <span className="muted">/{t.prefix.replace(/^\/|\/$/g, '')}</span> : ''}<div className="small muted">{t.useSSL ? 'https://' : 'http://'}{t.endpoint}</div></>}</td>
                  <td className="mono muted">{t.kind === 'folder' ? '—' : t.kind === 'smb' ? (t.accessKey ? (t.domain ? t.domain + '\\' : '') + t.accessKey : 'guest') : t.accessKey.slice(0, 6) + '…'}</td>
                  <td className="actions">
                    <button className="btn sm" onClick={() => test(t)} disabled={testing === t.id}>{testing === t.id ? <Spinner /> : <CheckCircle2 size={13} />}Test</button>
                    {me.rights.configure && <>
                      <button className="btn sm ghost icon" title="Edit" onClick={() => setEdit(t)}><Pencil size={14} /></button>
                      <button className="btn sm ghost icon danger" title="Remove" onClick={() => setDel(t)}><Trash2 size={14} /></button>
                    </>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </Card>
      )}
      {edit && <TargetModal target={edit} onClose={() => setEdit(null)} onSaved={() => { setEdit(null); targets.reload() }} />}
      {del && <Confirm title={`Remove “${del.name}”?`} danger confirm="Remove target" body="Pylon forgets this target. Backups already in it are not deleted." onClose={() => setDel(null)}
        onConfirm={async () => { try { await api(`/api/targets/${del.id}`, { method: 'DELETE' }); toast('ok', 'Target removed'); targets.reload() } catch (e: any) { toast('err', e.message) } }} />}
    </div>
  )
}

function TargetModal({ target, onClose, onSaved }: { target: Target; onClose: () => void; onSaved: () => void }) {
  const toast = useToast()
  const [t, setT] = useState<Target>({ ...target, secretKey: '' })
  const kind = t.kind || 's3'
  const [provider, setProvider] = useState(target.id ? 'custom' : 'aws')
  const [err, setErr] = useState('')
  const [test, setTest] = useState<{ ok: boolean; error?: string } | null>(null)
  const [busy, setBusy] = useState('')
  const set = (p: Partial<Target>) => { setT((x) => ({ ...x, ...p })); setTest(null) }
  const prov = PROVIDERS.find((p) => p.id === provider)!
  const tRef = useRef(t)
  tRef.current = t

  useEffect(() => {
    if (target.id || kind !== 's3') return
    const p = PROVIDERS.find((x) => x.id === provider)!
    const x0 = tRef.current
    const presetName = !x0.name || PROVIDERS.some((q) => q.name === x0.name)
    setT((x) => ({ ...x, endpoint: p.endpoint.includes('<') ? '' : p.endpoint, region: p.region, useSSL: p.useSSL, pathStyle: p.pathStyle, name: presetName ? (p.id !== 'custom' ? p.name : '') : x.name }))
  }, [provider, target.id, kind])

  const doTest = async () => {
    setBusy('test')
    try { setTest(await api('/api/targets/test', { body: t })) } catch (e: any) { setTest({ ok: false, error: e.message }) } finally { setBusy('') }
  }
  const save = async () => {
    setBusy('save')
    setErr('')
    try {
      await api(t.id ? `/api/targets/${t.id}` : '/api/targets', { method: t.id ? 'PUT' : 'POST', body: t })
      toast('ok', 'Target saved')
      onSaved()
    } catch (e: any) { setErr(e.message) } finally { setBusy('') }
  }

  const title = t.id ? `Edit ${target.name}` : kind === 'folder' ? 'Add a local folder' : kind === 'smb' ? 'Add an SMB share' : 'Add an S3 bucket'
  return (
    <Modal wide title={title} onClose={onClose} footer={
      <>
        {test && (test.ok ? <span className="badge ok" style={{ marginRight: 'auto' }}><CheckCircle2 size={13} />Reachable · read & write OK</span> : <span className="badge err ellipsis" style={{ marginRight: 'auto', maxWidth: 380 }} title={test.error}><XCircle size={13} />{test.error}</span>)}
        <button className="btn" onClick={doTest} disabled={!!busy}>{busy === 'test' && <Spinner />}Test</button>
        <button className="btn primary" onClick={save} disabled={!!busy}>{busy === 'save' && <Spinner />}Save</button>
      </>
    }>
      {err && <Callout tone="err">{err}</Callout>}
      {kind === 'folder' && <>
        <div className="small muted">A folder on the node Pylon runs on: a second disk, a USB drive or anything you've already mounted (NFS, a Proxmox storage under /mnt/pve/…). Backups use the same layout as a bucket, with the same retention, checks and restores. On other nodes, the agent uses the same path there.</div>
        <div className="form-grid">
          <Field label="Display name"><input className="input" value={t.name} onChange={(e) => set({ name: e.target.value })} /></Field>
          <Field label="Folder" hint="A full path that already exists. Pylon won't create it, so a disk that isn't mounted can't fill up the node."><input className="input mono" value={t.path || ''} onChange={(e) => set({ path: e.target.value })} placeholder="/mnt/backups" autoFocus /></Field>
          <Field label="Subfolder" hint="Optional"><input className="input mono" value={t.prefix || ''} onChange={(e) => set({ prefix: e.target.value })} placeholder="pylon" /></Field>
        </div>
      </>}
      {kind === 'smb' && <>
        <div className="small muted">A Windows or NAS share. Pylon mounts it itself (with mount.cifs, which Proxmox VE includes) when it needs it, and the password is stored encrypted.</div>
        <div className="form-grid">
          <Field label="Display name"><input className="input" value={t.name} onChange={(e) => set({ name: e.target.value })} /></Field>
          <Field label="Share" hint="//server/share or \\server\share"><input className="input mono" value={t.share || ''} onChange={(e) => set({ share: e.target.value })} placeholder="//nas.lan/backups" autoFocus /></Field>
          <Field label="Subfolder" hint="Optional folder inside the share"><input className="input mono" value={t.prefix || ''} onChange={(e) => set({ prefix: e.target.value })} placeholder="pylon" /></Field>
          <Field label="User name" hint="Blank to connect as a guest"><input className="input mono" value={t.accessKey} onChange={(e) => set({ accessKey: e.target.value })} autoComplete="off" /></Field>
          <Field label="Password" hint={target.hasSecret ? 'Leave blank to keep the saved password.' : undefined}><input className="input mono" type="password" value={t.secretKey || ''} onChange={(e) => set({ secretKey: e.target.value })} autoComplete="new-password" /></Field>
          <Field label="Domain" hint="Optional, e.g. WORKGROUP"><input className="input mono" value={t.domain || ''} onChange={(e) => set({ domain: e.target.value })} /></Field>
          <Field label="SMB version" hint="Blank lets the node choose; try 3.0 or 2.1 for older NAS boxes"><input className="input mono" value={t.smbVersion || ''} onChange={(e) => set({ smbVersion: e.target.value })} placeholder="3.0" /></Field>
        </div>
      </>}
      {kind === 's3' && <>
      {!t.id && (
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(150px, 1fr))', gap: 8 }}>
          {PROVIDERS.map((p) => (
            <button key={p.id} type="button" className="card" onClick={() => setProvider(p.id)} style={{ padding: '10px 12px', textAlign: 'left', cursor: 'pointer', borderColor: provider === p.id ? 'var(--accent)' : undefined, boxShadow: provider === p.id ? '0 0 0 3px var(--accent-soft)' : undefined }}>
              <b style={{ fontSize: 13 }}>{p.name}</b>
            </button>
          ))}
        </div>
      )}
      {prov.hint && !t.id && <div className="small muted">{prov.hint}</div>}
      <div className="form-grid">
        <Field label="Display name"><input className="input" value={t.name} onChange={(e) => set({ name: e.target.value })} /></Field>
        <Field label="Endpoint" hint="Host and optional port, without https://"><input className="input mono" value={t.endpoint} onChange={(e) => set({ endpoint: e.target.value })} placeholder={prov.endpoint || 's3.example.com'} /></Field>
        <Field label="Bucket"><input className="input mono" value={t.bucket} onChange={(e) => set({ bucket: e.target.value })} placeholder="my-proxmox-backups" /></Field>
        <Field label="Prefix" hint="Optional folder inside the bucket"><input className="input mono" value={t.prefix || ''} onChange={(e) => set({ prefix: e.target.value })} placeholder="homelab" /></Field>
        <Field label="Access key ID"><input className="input mono" value={t.accessKey} onChange={(e) => set({ accessKey: e.target.value })} autoComplete="off" /></Field>
        <Field label="Secret access key" hint={target.hasSecret ? 'Leave blank to keep the saved secret.' : undefined}><input className="input mono" type="password" value={t.secretKey || ''} onChange={(e) => set({ secretKey: e.target.value })} autoComplete="new-password" /></Field>
        <Field label="Region"><input className="input mono" value={t.region || ''} onChange={(e) => set({ region: e.target.value })} /></Field>
        <Field label="Storage class" hint="e.g. STANDARD_IA. Blank = default"><input className="input mono" value={t.storageClass || ''} onChange={(e) => set({ storageClass: e.target.value })} /></Field>
        <Field label="Multipart part size (MiB)" hint={`Largest backup ≈ ${bytes((t.partSizeMB || 64) * 1048576 * 10000, 0)} (S3 allows 10,000 parts). Each part is buffered in RAM.`}><input className="input" type="number" min={5} value={t.partSizeMB || 64} onChange={(e) => set({ partSizeMB: parseInt(e.target.value) || 64 })} /></Field>
        <Field label="Connection">
          <div className="stack" style={{ gap: 6, paddingTop: 4 }}>
            <label className="check"><input type="checkbox" checked={t.useSSL} onChange={(e) => set({ useSSL: e.target.checked })} />Use HTTPS</label>
            <label className="check"><input type="checkbox" checked={t.pathStyle} onChange={(e) => set({ pathStyle: e.target.checked })} />Path-style addressing</label>
          </div>
        </Field>
      </div>
      </>}
    </Modal>
  )
}

// =====================================================================
// Restore / browse
// =====================================================================

function SnapshotsTab() {
  const me = useMe()
  const toast = useToast()
  const { resources } = useResources()
  const targets = usePoll(() => api<Target[]>('/api/targets'), 0)
  const [tid, setTid] = useState('')
  const target = tid || targets.data?.[0]?.id || ''
  const list = usePoll(() => (target ? api<Backup[]>(`/api/targets/${target}/backups`) : Promise.resolve([])), 15000, [target])
  const [restore, setRestore] = useState<Backup | null>(null)
  const [info, setInfo] = useState<Backup | null>(null)
  const [del, setDel] = useState<Backup | null>(null)
  const [check, setCheck] = useState<Backup[] | null>(null)
  const [dl, setDl] = useState<Backup | null>(null)
  const [upload, setUpload] = useState(false)
  const [q, setQ] = useState('')

  const groups = useMemo(() => {
    const m = new Map<string, Backup[]>()
    for (const b of list.data || []) {
      const name = resources.find((r) => r.vmid === b.vmid && r.type === b.type)?.name || ''
      if (q && !`${b.vmid} ${name} ${b.node}`.toLowerCase().includes(q.toLowerCase())) continue
      const k = `${b.node}/${b.type}/${b.vmid}`
      m.set(k, [...(m.get(k) || []), b])
    }
    return [...m.entries()].sort((a, b) => a[1][0].vmid - b[1][0].vmid)
  }, [list.data, resources, q])
  const total = (list.data || []).reduce((a, b) => a + b.size, 0)

  if (targets.data && !targets.data.length) return <Card><Empty icon={<Database size={20} />} title="No S3 targets">Add a target to browse its backups.</Empty></Card>

  return (
    <div className="stack">
      <div className="row wrap">
        <select className="select input" style={{ width: 260 }} value={target} onChange={(e) => setTid(e.target.value)} aria-label="Target">
          {(targets.data || []).map((t) => <option key={t.id} value={t.id}>{t.name} · {t.bucket}</option>)}
        </select>
        <input className="input" style={{ width: 220 }} placeholder="Filter by guest…" value={q} onChange={(e) => setQ(e.target.value)} />
        <div className="spacer" />
        <span className="muted small">{list.data?.length ?? 0} archives · {bytes(total)} in bucket</span>
        {me.rights.backup && groups.length > 0 && (
          <button className="btn sm" title="Download the newest backup of each guest and check it" onClick={() => setCheck(groups.map(([, items]) => items[0]))}>
            <ShieldCheck size={13} />Check latest ({groups.length})
          </button>
        )}
        {me.rights.backup && target && <button className="btn sm" onClick={() => setUpload(true)}><Upload size={13} />Upload backup</button>}
      </div>
      {list.error && <Callout tone="err">{list.error}</Callout>}
      {list.loading && !list.data ? <Spinner /> : groups.length === 0 ? (
        <Card><Empty icon={<ArchiveRestore size={20} />} title="No backups in this bucket yet">Run a backup job and its archives appear here, or upload a vzdump file with Upload backup.</Empty></Card>
      ) : groups.map(([k, items]) => {
        const first = items[0]
        const name = resources.find((r) => r.vmid === first.vmid && r.type === first.type)?.name
        return (
          <Card key={k} flush title={<span className="guest-name"><GuestIcon type={first.type} />{first.vmid} {name || <span className="muted">(not on cluster)</span>}</span>}
            actions={<span className="small muted">{items.length} backup{items.length === 1 ? '' : 's'} · {bytes(items.reduce((a, b) => a + b.size, 0))} · from {first.node}</span>}>
            <table className="table">
              <tbody>
                {items.map((b) => (
                  <tr key={b.key}>
                    <td style={{ width: 220 }}><b>{dateTime(b.time)}</b> <span className="muted small">{ago(b.time)}</span></td>
                    <td className="mono muted small ellipsis" style={{ maxWidth: 360 }}>{b.key.split('/').pop()}</td>
                    <td className="nowrap">{bytes(b.size)}</td>
                    <td>{b.encrypted ? <span className="badge accent"><Lock size={11} />age</span> : <span className="badge">plain</span>}</td>
                    <td><VerifyBadge v={b.verify} /></td>
                    <td className="actions">
                      <button className="btn sm ghost icon" title="Details" onClick={() => setInfo(b)}><FileText size={14} /></button>
                      {me.rights.backup && <button className="btn sm ghost icon" title="Check this backup" aria-label="Check this backup" onClick={() => setCheck([b])}><ShieldCheck size={14} /></button>}
                      {me.rights.restore && <button className="btn sm ghost icon" title="Download to this computer" aria-label="Download" onClick={() => b.encrypted ? setDl(b) : downloadBackup(target, b.key).catch((e) => toast('err', e.message))}><Download size={14} /></button>}
                      {me.rights.restore && <button className="btn sm" onClick={() => setRestore(b)}><RotateCcw size={13} />Restore</button>}
                      {me.rights.configure && <button className="btn sm ghost icon danger" title="Delete" onClick={() => setDel(b)}><Trash2 size={14} /></button>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </Card>
        )
      })}
      {restore && <RestoreModal backup={restore} targetId={target} onClose={() => setRestore(null)} />}
      {check && <VerifyModal backups={check} targetId={target} onClose={() => { setCheck(null); list.reload() }} />}
      {info && <ManifestModal backup={info} targetId={target} onClose={() => setInfo(null)} />}
      {dl && <DownloadModal backup={dl} targetId={target} onClose={() => setDl(null)} />}
      {upload && <UploadModal targetId={target} onClose={() => setUpload(false)} onDone={() => { setUpload(false); list.reload() }} />}
      {del && <Confirm title="Delete this backup?" danger confirm="Delete from bucket" body={<>Permanently deletes <code>{del.key}</code> from S3. This can't be undone.</>} onClose={() => setDel(null)}
        onConfirm={async () => { await api(`/api/targets/${target}/backups?key=${encodeURIComponent(del.key)}`, { method: 'DELETE' }); toast('ok', 'Backup deleted'); list.reload() }} />}
    </div>
  )
}

function ManifestModal({ backup, targetId, onClose }: { backup: Backup; targetId: string; onClose: () => void }) {
  const m = usePoll(() => api<Manifest>(`/api/targets/${targetId}/manifest?key=${encodeURIComponent(backup.key)}`), 0)
  return (
    <Modal title="Backup details" onClose={onClose}>
      <dl className="kv">
        <dt>Object key</dt><dd>{backup.key}</dd>
        <dt>Size</dt><dd>{bytes(backup.size)} ({backup.size.toLocaleString()} bytes)</dd>
        <dt>Created</dt><dd>{new Date(backup.time).toLocaleString()}</dd>
        <dt>Format</dt><dd>{backup.format}</dd>
        {m.data && <>
          <dt>Guest name</dt><dd>{m.data.guestName}</dd>
          <dt>Job</dt><dd>{m.data.job || '–'}</dd>
          <dt>Encryption</dt><dd>{m.data.encryption || 'none'}</dd>
          <dt>SHA-256</dt><dd>{m.data.sha256}</dd>
          <dt>Duration</dt><dd>{duration(m.data.durationSeconds)}</dd>
          {m.data.notes && <><dt>Notes</dt><dd>{m.data.notes}</dd></>}
          <dt>Pylon</dt><dd>{m.data.pylonVersion}</dd>
        </>}
      </dl>
      {m.error && <div className="small muted">No manifest found ({m.error}).</div>}
    </Modal>
  )
}

export function RestoreModal({ backup, targetId, onClose }: { backup: Backup; targetId: string; onClose: () => void }) {
  const toast = useToast()
  const { resources } = useResources()
  const me = useMe()
  const exists = resources.some((r) => r.vmid === backup.vmid && (r.type === 'qemu' || r.type === 'lxc'))
  const nextFree = useMemo(() => {
    const used = new Set(resources.map((r) => r.vmid))
    let n = Math.max(100, backup.vmid + 1)
    while (used.has(n)) n++
    return n
  }, [resources, backup.vmid])
  const { nodes: pylonNodes, canRun } = useBackupNodes()
  const current = resources.find((r) => r.vmid === backup.vmid && (r.type === 'qemu' || r.type === 'lxc'))
  const [node, setNode] = useState(current?.node || me.node)
  const storages = resources.filter((r) => r.type === 'storage' && r.node === node && (r.content || '').match(/images|rootdir/))
  const [mode, setMode] = useState<'new' | 'overwrite'>(exists ? 'new' : 'overwrite')
  const [vmid, setVmid] = useState(exists ? nextFree : backup.vmid)
  const [storage, setStorage] = useState('')
  const [start, setStart] = useState(false)
  const [unique, setUnique] = useState(true)
  const [secret, setSecret] = useState('')
  const [secretKind, setSecretKind] = useState<'key' | 'pass'>('key')
  const [busy, setBusy] = useState(false)
  const [runId, setRunId] = useState('')

  if (runId) return <RunModal id={runId} onClose={onClose} />

  const go = async () => {
    setBusy(true)
    try {
      const r = await api<{ runId: string }>('/api/restore', {
        body: {
          targetId, key: backup.key, node: mode === 'overwrite' && current ? current.node : node, vmid: mode === 'overwrite' ? backup.vmid : vmid, storage, start, force: mode === 'overwrite' && exists,
          unique: mode === 'new' && unique, identity: secretKind === 'key' ? secret : '', passphrase: secretKind === 'pass' ? secret : '',
        },
      })
      setRunId(r.runId)
    } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
  }

  return (
    <Modal title={`Restore ${backup.type === 'qemu' ? 'VM' : 'container'} ${backup.vmid}`} onClose={onClose} footer={
      <>
        <button className="btn" onClick={onClose}>Cancel</button>
        <button className={`btn ${mode === 'overwrite' && exists ? 'danger solid' : 'primary'}`} onClick={go} disabled={busy || (backup.encrypted && !secret)}>{busy && <Spinner />}<RotateCcw size={14} />{mode === 'overwrite' && exists ? 'Overwrite and restore' : 'Restore'}</button>
      </>
    }>
      <div className="callout"><CloudUpload size={17} /><div><b>{dateTime(backup.time)}</b> · {bytes(backup.size)} · <span className="mono small">{backup.key.split('/').pop()}</span></div></div>
      <div className="form-grid">
        <Field full label="Restore as">
          <Segmented value={mode} onChange={setMode} options={[{ value: 'new', label: 'New guest' }, { value: 'overwrite', label: exists ? `Overwrite ${backup.vmid}` : `Original ID ${backup.vmid}` }]} />
        </Field>
        {mode === 'new' && <Field label="New VMID"><input className="input" type="number" value={vmid} onChange={(e) => setVmid(parseInt(e.target.value) || 0)} /></Field>}
        <Field label="Node" hint={mode === 'overwrite' && current ? `Guest ${backup.vmid} is on ${current.node}` : 'Where the guest is created'}>
          <select className="select input" value={mode === 'overwrite' && current ? current.node : node} disabled={mode === 'overwrite' && !!current} onChange={(e) => { setNode(e.target.value); setStorage('') }}>
            {pylonNodes.filter((n) => n.role !== 'none' || n.node === node).map((n) => <option key={n.node} value={n.node} disabled={!canRun(n.node)}>{n.node}{n.role === 'hub' ? ' (this Pylon)' : n.role === 'agent' ? (n.connected ? ' (agent)' : ' (agent offline)') : ' (no Pylon)'}</option>)}
            {!pylonNodes.length && <option value={node}>{node}</option>}
          </select>
        </Field>
        <Field label="Target storage" hint="Where the disks go">
          <select className="select input" value={storage} onChange={(e) => setStorage(e.target.value)}>
            <option value="">Same as in backup</option>
            {storages.map((s) => <option key={s.id} value={s.storage}>{s.storage} ({bytes((s.maxdisk || 0) - (s.disk || 0), 0)} free)</option>)}
          </select>
        </Field>
        {backup.encrypted && (
          <Field full label="Decryption" hint="Used only for this restore. It is not stored.">
            <div className="row">
              <Segmented value={secretKind} onChange={setSecretKind} options={[{ value: 'key', label: 'age private key' }, { value: 'pass', label: 'Passphrase' }]} />
              <input className="input mono" type="password" value={secret} onChange={(e) => setSecret(e.target.value)} placeholder={secretKind === 'key' ? 'AGE-SECRET-KEY-1…' : 'passphrase'} autoComplete="off" />
            </div>
          </Field>
        )}
        <div className="full stack" style={{ gap: 6 }}>
          <label className="check"><input type="checkbox" checked={start} onChange={(e) => setStart(e.target.checked)} />Start after restore</label>
          {mode === 'new' && <label className="check"><input type="checkbox" checked={unique} onChange={(e) => setUnique(e.target.checked)} />Generate new MAC addresses (avoids conflicts with the original)</label>}
        </div>
      </div>
      {mode === 'overwrite' && exists && <Callout tone="warn">Guest {backup.vmid} exists and will be <b>replaced</b>, disks included. Stop it first.</Callout>}
      <div className="small muted">The archive downloads to a backup storage on {mode === 'overwrite' && current ? current.node : node}, Proxmox restores it there, then the staged copy is deleted.</div>
    </Modal>
  )
}

// =====================================================================
// History
// =====================================================================

function HistoryTab() {
  const me = useMe()
  const toast = useToast()
  const runs = usePoll(() => api<Run[]>('/api/runs'), 4000)
  const [open, setOpen] = useState<string | null>(null)
  const [kind, setKind] = useState<'all' | 'backup' | 'restore' | 'verify' | 'files' | 'failed'>('all')
  const [confirmFailed, setConfirmFailed] = useState(false)
  const [del, setDel] = useState<Run | null>(null)
  const list = (runs.data || []).filter((r) => kind === 'all' || (kind === 'failed' ? r.status === 'error' : kind === 'files' ? r.kind === 'library' || r.kind === 'host' : r.kind === kind))
  const failed = (runs.data || []).filter((r) => r.status === 'error').length
  return (
    <div className="stack">
      <div className="row wrap">
        <Segmented value={kind} onChange={setKind} options={[{ value: 'all', label: 'All' }, { value: 'backup', label: 'Backups' }, { value: 'restore', label: 'Restores' }, { value: 'verify', label: 'Checks' }, { value: 'files', label: 'Library & hosts' }, { value: 'failed', label: `Failed${failed ? ` (${failed})` : ''}` }]} />
        {me.rights.configure && failed > 0 && <button className="btn sm danger" onClick={() => setConfirmFailed(true)}><Trash2 size={13} />Delete failed ({failed})</button>}
        <div className="spacer" />
        <RunTimeline runs={runs.data || []} />
      </div>
      <Card flush>
        {!runs.data ? <div className="card-body"><Spinner /></div> : list.length === 0 ? <Empty icon={<ListChecks size={20} />} title="Nothing has run yet" /> : (
          <table className="table">
            <thead><tr><th>Job</th><th>Status</th><th>Guests</th><th>Transferred</th><th>Started</th><th>Duration</th><th>Trigger</th>{me.rights.configure && <th />}</tr></thead>
            <tbody>
              {list.map((r) => {
                const g = r.guests || []
                const end = r.finished ? Date.parse(r.finished) : Date.now()
                return (
                  <tr key={r.id} className="clickable" onClick={() => setOpen(r.id)}>
                    <td><div className="row">{r.kind === 'restore' ? <RotateCcw size={14} className="muted" /> : r.kind === 'verify' ? <ShieldCheck size={14} className="muted" /> : r.kind === 'library' ? <Disc3 size={14} className="muted" /> : r.kind === 'host' ? <ServerCog size={14} className="muted" /> : <CloudUpload size={14} className="muted" />}<b>{r.jobName}</b></div></td>
                    <td><RunBadge status={r.status} /></td>
                    <td className="muted">{g.filter((x) => x.status === 'ok').length}/{g.length}{g.some((x) => x.status === 'error') && <span style={{ color: 'var(--err)' }}> · {g.filter((x) => x.status === 'error').length} failed</span>}</td>
                    <td className="muted">{bytes(g.reduce((a, x) => a + x.bytes, 0))}</td>
                    <td className="muted nowrap">{dateTime(r.started)}</td>
                    <td className="muted">{duration((end - Date.parse(r.started)) / 1000)}</td>
                    <td className="muted small">{r.trigger}{r.user ? ` · ${r.user}` : ''}</td>
                    {me.rights.configure && (
                      <td className="actions" onClick={(e) => e.stopPropagation()}>
                        {r.status !== 'running' && <button className="btn sm ghost icon danger" title="Delete from history" aria-label="Delete from history" onClick={() => setDel(r)}><Trash2 size={14} /></button>}
                      </td>
                    )}
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      </Card>
      {open && <RunModal id={open} onClose={() => setOpen(null)} onDeleted={runs.reload} />}
      {confirmFailed && (
        <Confirm title={`Delete ${failed} failed run${failed === 1 ? '' : 's'}?`} danger confirm="Delete failed runs" onClose={() => setConfirmFailed(false)}
          body="Removes failed runs and their logs from the history. Nothing in S3 is touched: a failed backup never leaves an archive behind."
          onConfirm={async () => { const r = await api<{ deleted: number }>('/api/runs/delete-failed', { method: 'POST' }); toast('ok', `Deleted ${r.deleted} failed run${r.deleted === 1 ? '' : 's'}`); runs.reload() }} />
      )}
      {del && (
        <Confirm title={`Delete “${del.jobName}” from history?`} danger confirm="Delete" onClose={() => setDel(null)}
          body={<>Removes this run ({dateTime(del.started)}) and its log. {del.status === 'error' ? 'Nothing in S3 is touched.' : 'Backups it made stay in S3.'}</>}
          onConfirm={async () => { await api(`/api/runs/${del.id}`, { method: 'DELETE' }); toast('ok', 'Run deleted'); runs.reload() }} />
      )}
    </div>
  )
}

function RunTimeline({ runs }: { runs: Run[] }) {
  const last = runs.filter((r) => r.kind === 'backup').slice(0, 30).reverse()
  if (!last.length) return null
  return (
    <div className="row small muted" title="Last 30 backup runs">
      <span>Last {last.length} runs</span>
      <div className="timeline">
        {last.map((r) => <span key={r.id} className={r.status === 'ok' ? '' : r.status === 'running' ? 'running' : r.status === 'warning' ? 'warn' : 'err'} style={{ height: r.status === 'ok' ? 26 : 18 }} />)}
      </div>
    </div>
  )
}

export function RunModal({ id, onClose, onDeleted }: { id: string; onClose: () => void; onDeleted?: () => void }) {
  const run = usePoll(() => api<Run>(`/api/runs/${id}`), 1500, [id])
  const me = useMe()
  const toast = useToast()
  const r = run.data
  return (
    <Modal wide title={r ? r.jobName : 'Run'} onClose={onClose} footer={
      <>
        {r?.status === 'running' && me.rights.backup && <button className="btn danger" onClick={() => api(`/api/runs/${id}/cancel`, { method: 'POST' })}><Square size={13} />Cancel run</button>}
        {r && r.status !== 'running' && me.rights.configure && (
          <button className="btn danger" style={{ marginRight: 'auto' }} onClick={async () => {
            try { await api(`/api/runs/${id}`, { method: 'DELETE' }); toast('ok', 'Run deleted'); onDeleted?.(); onClose() } catch (e: any) { toast('err', e.message) }
          }}><Trash2 size={13} />Delete from history</button>
        )}
        <button className="btn" onClick={onClose}>Close</button>
      </>
    }>
      {!r ? <Spinner /> : (
        <>
          <div className="row wrap"><RunBadge status={r.status} /><span className="muted small">Started {dateTime(r.started)} · {r.trigger}{r.user ? ` by ${r.user}` : ''}</span></div>
          <div className="card">
            <table className="table">
              <tbody>
                {(r.guests || []).map((g) => (
                  <Fragment key={g.vmid || g.name}>
                    <tr>
                      <td><div className="guest-name"><GuestIcon type={g.type} /><div>{g.vmid ? `${g.vmid} ` : ''}{g.name}{g.node && <div className="small muted" style={{ fontWeight: 400 }}>on {g.node}</div>}</div></div></td>
                      <td>{g.status === 'running' ? <span className="badge info"><span className="dot pulse" style={{ background: 'var(--info)' }} />{r.kind === 'restore' || r.jobName.startsWith('Send ') ? 'downloading' : 'uploading'}</span> : <StatusBadge status={g.status} />}</td>
                      <td className="muted">{bytes(g.bytes)}</td>
                      <td className="muted">{g.durationSeconds ? duration(g.durationSeconds) : ''}</td>
                      <td className="muted small">{g.pruned ? `${g.pruned} pruned` : ''}</td>
                    </tr>
                    {g.error && <tr><td colSpan={5} style={{ color: 'var(--err)', paddingTop: 0 }} className="small">{g.error}</td></tr>}
                    {!g.error && g.note && <tr><td colSpan={5} style={{ paddingTop: 0 }} className="small muted">{g.check && <VerifyBadge v={{ status: g.check, detail: g.note } as Verification} compact />} {g.note}</td></tr>}
                  </Fragment>
                ))}
              </tbody>
            </table>
          </div>
          <LogView lines={r.log || []} />
        </>
      )}
    </Modal>
  )
}

function LogView({ lines }: { lines: string[] }) {
  const [el, setEl] = useState<HTMLDivElement | null>(null)
  useEffect(() => { if (el) el.scrollTop = el.scrollHeight }, [el, lines.length])
  return (
    <div className="log" ref={setEl}>
      {lines.map((l, i) => (
        <div key={i} className={l.includes('✓') ? 'l-ok' : l.includes('ERROR') || l.includes('✗') ? 'l-err' : l.includes('▶') || l.includes('Job "') ? 'l-hd' : ''}>{l}</div>
      ))}
      {!lines.length && <span className="muted">No output yet…</span>}
    </div>
  )
}

// =====================================================================
// vzdump options editor (jobs and one-off backups)
// =====================================================================

let specCache: Promise<OptionSpec[]> | null = null
const loadSpecs = () => (specCache ??= api<OptionSpec[]>('/api/backup-options').catch((e) => { specCache = null; throw e }))

export function OptionsEditor({ value, onChange }: { value: VzdumpOption[]; onChange: (v: VzdumpOption[]) => void }) {
  const [specs, setSpecs] = useState<OptionSpec[]>([])
  const [open, setOpen] = useState(value.length > 0)
  useEffect(() => { loadSpecs().then(setSpecs).catch(() => {}) }, [])
  const byKey = Object.fromEntries(specs.map((s) => [s.key, s]))
  const used = new Set(value.map((o) => o.key))
  const available = specs.filter((s) => s.repeatable || !used.has(s.key))
  const setRow = (i: number, p: Partial<VzdumpOption>) => onChange(value.map((o, k) => (k === i ? { ...o, ...p } : o)))
  const add = () => {
    const next = available[0]
    if (next) onChange([...value, { key: next.key, value: '' }])
  }

  if (!open) {
    return (
      <button type="button" className="btn sm ghost" onClick={() => { setOpen(true); if (!value.length) add() }}>
        <SlidersHorizontal size={14} />Advanced vzdump options
      </button>
    )
  }
  return (
    <div className="field">
      <label>Advanced vzdump options</label>
      <div className="hint" style={{ marginTop: -2 }}>Passed to vzdump for each guest. Only options that are safe with streaming to S3 can be set.</div>
      <div className="stack" style={{ gap: 8, marginTop: 4 }}>
        {value.map((o, i) => {
          const spec = byKey[o.key]
          return (
            <div key={i}>
              <div className="row">
                <select className="select input" style={{ width: 230, flex: 'none' }} value={o.key} aria-label="Option"
                  onChange={(e) => setRow(i, { key: e.target.value, value: '' })}>
                  {specs.filter((s) => s.key === o.key || s.repeatable || !used.has(s.key)).map((s) => <option key={s.key} value={s.key}>{s.label}</option>)}
                </select>
                <input className="input mono" value={o.value} aria-label={spec?.label || o.key}
                  type={spec?.kind === 'int' ? 'number' : 'text'} min={spec?.min} max={spec?.max} placeholder={spec?.placeholder}
                  onChange={(e) => setRow(i, { value: e.target.value })} />
                <button type="button" className="btn ghost icon" title="Remove" aria-label="Remove option" onClick={() => onChange(value.filter((_, k) => k !== i))}><X size={15} /></button>
              </div>
              {spec && <div className="hint" style={{ marginTop: 4 }}><code>--{spec.key}</code> · {spec.help}</div>}
            </div>
          )
        })}
        <div><button type="button" className="btn sm" onClick={add} disabled={!available.length}><Plus size={13} />Add option</button></div>
      </div>
    </div>
  )
}

// =====================================================================
// Schedule editor
// =====================================================================

const FREQS: { value: Freq; label: string }[] = [
  { value: 'daily', label: 'Daily' },
  { value: 'weekly', label: 'Weekly' },
  { value: 'monthly', label: 'Monthly' },
  { value: 'hours', label: 'Every few hours' },
  { value: 'hourly', label: 'Hourly' },
  { value: 'custom', label: 'Custom (cron)' },
  { value: 'manual', label: 'Manual only' },
]

interface Preview { next: string[]; labels: string[]; timezone: string; zone: string; error?: string }

export function ScheduleEditor({ value, onChange }: { value: string; onChange: (cron: string) => void }) {
  // Keep the builder state locally so switching frequency remembers the time.
  const [s, setS] = useState<Schedule>(() => parseSchedule(value))
  const [preview, setPreview] = useState<Preview | null>(null)
  const update = (p: Partial<Schedule>) => {
    const next = { ...s, ...p }
    if (p.freq === 'custom' && s.freq !== 'custom') next.custom = buildSchedule(s) || '30 2 * * *'
    setS(next)
    onChange(buildSchedule(next))
  }
  useEffect(() => {
    const t = setTimeout(() => {
      api<Preview>(`/api/schedule/preview?spec=${encodeURIComponent(value)}`)
        .then(setPreview)
        .catch((e) => setPreview({ next: [], labels: [], timezone: '', zone: '', error: e.message }))
    }, 250)
    return () => clearTimeout(t)
  }, [value])

  const time = (
    <input className="input" type="time" style={{ width: 130 }} aria-label="Time" value={hhmm(s.hour, s.minute)} required
      onChange={(e) => { const [h, m] = e.target.value.split(':').map(Number); if (!isNaN(h) && !isNaN(m)) update({ hour: h, minute: m }) }} />
  )

  return (
    <div className="field">
      <label>Schedule</label>
      <div className="row wrap" style={{ gap: 10 }}>
        <select className="select input" style={{ width: 180 }} aria-label="Frequency" value={s.freq} onChange={(e) => update({ freq: e.target.value as Freq })}>
          {FREQS.map((f) => <option key={f.value} value={f.value}>{f.label}</option>)}
        </select>

        {s.freq === 'daily' && <><span className="muted">at</span>{time}</>}

        {s.freq === 'weekly' && (
          <>
            <div className="segmented" role="group" aria-label="Days">
              {WEEK_ORDER.map((d) => (
                <button key={d} type="button" className={s.days.includes(d) ? 'on' : ''} aria-pressed={s.days.includes(d)}
                  onClick={() => update({ days: s.days.includes(d) ? s.days.filter((x) => x !== d) : [...s.days, d] })}>{DAY_NAMES[d]}</button>
              ))}
            </div>
            <span className="muted">at</span>{time}
          </>
        )}

        {s.freq === 'monthly' && (
          <>
            <span className="muted">on day</span>
            <select className="select input" style={{ width: 80 }} aria-label="Day of month" value={s.dayOfMonth} onChange={(e) => update({ dayOfMonth: Number(e.target.value) })}>
              {Array.from({ length: 28 }, (_, i) => i + 1).map((d) => <option key={d} value={d}>{d}</option>)}
            </select>
            <span className="muted">at</span>{time}
          </>
        )}

        {s.freq === 'hours' && (
          <>
            <span className="muted">every</span>
            <select className="select input" style={{ width: 80 }} aria-label="Hours between runs" value={s.everyHours} onChange={(e) => update({ everyHours: Number(e.target.value) })}>
              {EVERY_HOURS.map((n) => <option key={n} value={n}>{n}</option>)}
            </select>
            <span className="muted">hours, starting at</span>{time}
          </>
        )}

        {s.freq === 'hourly' && (
          <>
            <span className="muted">at minute</span>
            <select className="select input" style={{ width: 80 }} aria-label="Minute" value={s.minute} onChange={(e) => update({ minute: Number(e.target.value) })}>
              {Array.from({ length: 12 }, (_, i) => i * 5).map((m) => <option key={m} value={m}>:{String(m).padStart(2, '0')}</option>)}
            </select>
          </>
        )}

        {s.freq === 'custom' && (
          <input className="input mono" style={{ flex: 1, minWidth: 180 }} aria-label="Cron expression" value={s.custom} placeholder="30 2 * * *"
            onChange={(e) => update({ custom: e.target.value })} />
        )}
      </div>
      <div className="hint">
        {s.freq === 'custom' && <>Cron: minute hour day-of-month month weekday. </>}
        {s.freq === 'weekly' && s.days.length === 0 && <>No days picked, so it runs every day. </>}
        {s.freq === 'monthly' && <>Days 29–31 aren't offered because some months don't have them. </>}
        {s.freq === 'manual' ? 'Runs only when you click Run now.'
          : preview?.error ? <span style={{ color: 'var(--err)' }}>{preview.error}</span>
          : preview?.next.length ? <>Next: {preview.labels.join(' · ')} <span className="muted">({preview.timezone}, the node's time zone)</span></>
          : null}
      </div>
    </div>
  )
}

// =====================================================================
// Backup checks
// =====================================================================

/** The latest check of a backup, as a badge with the details on hover. */
export function VerifyBadge({ v, compact }: { v?: Verification; compact?: boolean }) {
  if (!v) return compact ? null : <span className="small muted">not checked</span>
  const when = v.checked ? ` · ${dateTime(v.checked)}` : ''
  if (v.status === 'failed') return <span className="badge err" title={`${v.error}${when}`}><ShieldAlert size={11} />{compact ? '' : 'check failed'}</span>
  if (v.status === 'partial') return <span className="badge warn" title={`${v.detail}${when}`}><ShieldQuestion size={11} />{compact ? '' : 'checksum ok'}</span>
  return <span className="badge ok" title={`${v.detail}${when}`}><ShieldCheck size={11} />{compact ? '' : 'checked'}</span>
}

export function VerifyModal({ backups, targetId, onClose }: { backups: Backup[]; targetId: string; onClose: () => void }) {
  const toast = useToast()
  const [secret, setSecret] = useState('')
  const [kind, setKind] = useState<'key' | 'pass'>('key')
  const [busy, setBusy] = useState(false)
  const [runId, setRunId] = useState('')
  if (runId) return <RunModal id={runId} onClose={onClose} />
  const encrypted = backups.filter((b) => b.encrypted).length
  const size = backups.reduce((a, b) => a + b.size, 0)
  return (
    <Modal title={backups.length === 1 ? `Check backup of ${backups[0].vmid}` : `Check ${backups.length} backups`} onClose={onClose} footer={
      <>
        <button className="btn" onClick={onClose}>Cancel</button>
        <button className="btn primary" disabled={busy} onClick={async () => {
          setBusy(true)
          try {
            const r = await api<{ runId: string }>('/api/verify', { body: { targetId, keys: backups.map((b) => b.key), identity: kind === 'key' ? secret : '', passphrase: kind === 'pass' ? secret : '' } })
            setRunId(r.runId)
          } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
        }}>{busy ? <Spinner /> : <ShieldCheck size={15} />}Check {backups.length === 1 ? 'backup' : `${backups.length} backups`}</button>
      </>
    }>
      <div className="stack" style={{ gap: 12 }}>
        <div className="small">
          Pylon downloads {backups.length === 1 ? 'the archive' : 'each archive'} ({bytes(size)} in all) from S3 and checks, without restoring anything:
          <ul style={{ margin: '6px 0 0', paddingLeft: 20, lineHeight: 1.7 }}>
            <li>its size and SHA-256 match what was recorded when it was uploaded;</li>
            <li>it decrypts, if it's encrypted and Pylon has the key;</li>
            <li>it decompresses to the end, and the VM image (VMA) or container archive (tar) inside reads through.</li>
          </ul>
        </div>
        {encrypted > 0 && (
          <Field label={`Key for the ${encrypted === 1 ? 'encrypted backup' : `${encrypted} encrypted backups`} (optional)`}
            hint="Without it, encrypted backups get the checksum check only. Jobs encrypted with a passphrase: enter the passphrase. Used for this check only; not stored.">
            <div className="row">
              <Segmented value={kind} onChange={setKind} options={[{ value: 'key', label: 'age private key' }, { value: 'pass', label: 'Passphrase' }]} />
              <input className="input mono" type="password" value={secret} onChange={(e) => setSecret(e.target.value)} placeholder={kind === 'key' ? 'AGE-SECRET-KEY-1…' : 'passphrase'} autoComplete="off" />
            </div>
          </Field>
        )}
        <div className="small muted">S3 providers may charge for the download. Restoring is still the only full proof that a guest boots.</div>
      </div>
    </Modal>
  )
}
