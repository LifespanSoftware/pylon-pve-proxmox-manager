import { useMemo, useRef, useState } from 'react'
import { Download, Upload, X } from 'lucide-react'
import { api, Backup, Job } from '../api'
import { useMe, useResources } from '../App'
import { bytes, Callout, Field, Modal, Segmented, usePoll, useToast } from '../ui'

/** Starts a browser download from a one-time URL the server handed out. */
function saveFrom(url: string) {
  const a = document.createElement('a')
  a.href = url
  a.rel = 'noopener'
  document.body.appendChild(a)
  a.click()
  a.remove()
}

export async function downloadBackup(targetId: string, key: string, opts: { decrypt?: boolean; identity?: string; passphrase?: string } = {}) {
  const r = await api<{ url: string }>(`/api/targets/${encodeURIComponent(targetId)}/backups/download`, { body: { key, ...opts } })
  saveFrom(r.url)
}

/** Download an encrypted backup as stored, or decrypted on the way. */
export function DownloadModal({ backup, targetId, onClose }: { backup: Backup; targetId: string; onClose: () => void }) {
  const toast = useToast()
  const [mode, setMode] = useState<'stored' | 'decrypt'>('stored')
  const [kind, setKind] = useState<'key' | 'pass'>('key')
  const [secret, setSecret] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const name = backup.key.split('/').pop()!
  const go = async () => {
    setBusy(true); setErr('')
    try {
      await downloadBackup(targetId, backup.key, mode === 'decrypt' ? { decrypt: true, identity: kind === 'key' ? secret : '', passphrase: kind === 'pass' ? secret : '' } : {})
      toast('ok', 'Download started')
      onClose()
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  return (
    <Modal title="Download backup" onClose={onClose} footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn primary" disabled={busy || (mode === 'decrypt' && !secret)} onClick={go}><Download size={15} />{busy ? 'Starting…' : 'Download'}</button></>}>
      <div className="stack">
        <div className="mono small" style={{ wordBreak: 'break-all' }}>{name} · {bytes(backup.size)}</div>
        <Segmented value={mode} onChange={setMode} options={[{ value: 'stored', label: 'As stored (encrypted)' }, { value: 'decrypt', label: 'Decrypted' }]} />
        {mode === 'stored' ? (
          <div className="small muted">You get the <code>.age</code> file. Decrypt it later with <code>age -d -i key.txt</code> (or <code>age -d</code> for a passphrase), then restore it with <code>qmrestore</code> or <code>pct restore</code>.</div>
        ) : (
          <>
            <Segmented value={kind} onChange={setKind} options={[{ value: 'key', label: 'age private key' }, { value: 'pass', label: 'Passphrase' }]} />
            <input className="input mono" type="password" value={secret} onChange={(e) => setSecret(e.target.value)} placeholder={kind === 'key' ? 'AGE-SECRET-KEY-1…' : 'passphrase'} autoComplete="off" autoFocus />
            <div className="small muted">Pylon checks the key first, then decrypts as it sends, so you get a plain <code>{name.replace(/\.age$/, '')}</code>. The key isn't stored.</div>
          </>
        )}
        {err && <Callout tone="err">{err}</Callout>}
      </div>
    </Modal>
  )
}

const NAME = /^vzdump-(qemu|lxc)-(\d+)-(\d{4})_(\d{2})_(\d{2})-(\d{2})_(\d{2})_(\d{2})\.(.+?)(\.age)?$/

/** Upload a vzdump archive from this computer into a target. */
export function UploadModal({ targetId, onClose, onDone }: { targetId: string; onClose: () => void; onDone: () => void }) {
  const me = useMe()
  const toast = useToast()
  const { resources } = useResources()
  const jobs = usePoll(() => api<Job[]>('/api/jobs'), 0)
  const encJobs = (jobs.data || []).filter((j) => j.targetId === targetId && (j.encryptRecipient || j.hasPassphrase))
  const nodes = resources.filter((r) => r.type === 'node').map((r) => r.node!).sort()
  const [file, setFile] = useState<File | null>(null)
  const [enc, setEnc] = useState<'job' | 'key' | 'passphrase' | 'none'>('job')
  const [jobId, setJobId] = useState('')
  const [recipient, setRecipient] = useState('')
  const [pass, setPass] = useState('')
  const [node, setNode] = useState('')
  const [note, setNote] = useState('')
  const [progress, setProgress] = useState<number | null>(null)
  const [err, setErr] = useState('')
  const xhr = useRef<XMLHttpRequest | null>(null)

  const m = file ? NAME.exec(file.name) : null
  const info = useMemo(() => {
    if (!m) return null
    const vmid = +m[2]
    const guest = resources.find((r) => r.vmid === vmid && r.type === m[1])
    return { type: m[1], vmid, time: new Date(Date.UTC(+m[3], +m[4] - 1, +m[5], +m[6], +m[7], +m[8])), format: m[9], encrypted: !!m[10], guest }
  }, [file, resources])
  const mode = encJobs.length ? enc : enc === 'job' ? 'key' : enc
  const job = jobId || encJobs[0]?.id || ''
  const targetNode = node || info?.guest?.node || me.node

  const start = async () => {
    if (!file || !info) return
    setErr('')
    try {
      const prep = await api<{ token: string; key: string }>(`/api/targets/${encodeURIComponent(targetId)}/uploads`, {
        body: { name: file.name, size: file.size, node: targetNode, note, encryption: info.encrypted ? 'none' : mode, jobId: job, recipient, passphrase: pass },
      })
      setProgress(0)
      await new Promise<void>((resolve, reject) => {
        const x = new XMLHttpRequest()
        xhr.current = x
        x.open('PUT', `/api/transfers/${prep.token}`)
        x.setRequestHeader('X-Pylon', '1')
        x.setRequestHeader('Content-Type', 'application/octet-stream')
        x.upload.onprogress = (e) => e.lengthComputable && setProgress(e.loaded / e.total)
        x.onload = () => {
          if (x.status >= 200 && x.status < 300) resolve()
          else { try { reject(new Error(JSON.parse(x.responseText).error)) } catch { reject(new Error(x.statusText || 'upload failed')) } }
        }
        x.onerror = () => reject(new Error('the connection to Pylon was lost'))
        x.onabort = () => reject(new Error('cancelled'))
        x.send(file)
      })
      toast('ok', `${file.name} uploaded`)
      onDone()
    } catch (e: any) {
      setErr(e.message); setProgress(null)
    } finally { xhr.current = null }
  }
  const uploading = progress !== null

  return (
    <Modal title="Upload a backup" onClose={() => { if (uploading) xhr.current?.abort(); onClose() }} wide
      footer={uploading ? <button className="btn" onClick={() => xhr.current?.abort()}><X size={15} />Cancel upload</button>
        : <><button className="btn" onClick={onClose}>Cancel</button><button className="btn primary" disabled={!info || (mode === 'key' && !recipient && !info.encrypted) || (mode === 'passphrase' && !pass && !info.encrypted)} onClick={start}><Upload size={15} />Upload {file ? bytes(file.size) : ''}</button></>}>
      <div className="stack">
        <Field label="vzdump archive" hint="As Proxmox names it, e.g. vzdump-qemu-101-2026_11_27-02_30_00.vma.zst, from a node's dump folder or an earlier download.">
          <input className="input" type="file" disabled={uploading} accept=".zst,.gz,.lzo,.vma,.tar,.tgz,.age" onChange={(e) => { setFile(e.target.files?.[0] || null); setErr('') }} />
        </Field>
        {file && !info && <Callout tone="err">{file.name} isn't a vzdump archive name, so Pylon can't tell which guest and time it is. Rename it the way vzdump does: vzdump-&lt;qemu|lxc&gt;-&lt;id&gt;-&lt;YYYY_MM_DD-HH_MM_SS&gt;.&lt;format&gt;</Callout>}
        {info && (
          <>
            <dl className="kv">
              <dt>Guest</dt><dd>{info.type === 'lxc' ? 'Container' : 'VM'} {info.vmid}{info.guest ? ` (${info.guest.name})` : ' (not on this cluster)'}</dd>
              <dt>Taken</dt><dd>{info.time.toLocaleString()}</dd>
              <dt>Format</dt><dd>{info.format}{info.encrypted ? ' · already age-encrypted' : ''}</dd>
            </dl>
            <div className="form-grid">
              <Field label="File it under node" hint="Where the backup is listed in the bucket; it can be restored to any node">
                <select className="select input" value={targetNode} disabled={uploading} onChange={(e) => setNode(e.target.value)}>
                  {[...new Set([targetNode, ...nodes])].map((n) => <option key={n} value={n}>{n}</option>)}
                </select>
              </Field>
              <Field label="Note (optional)"><input className="input" value={note} disabled={uploading} onChange={(e) => setNote(e.target.value)} placeholder="e.g. from the old server" /></Field>
            </div>
            {info.encrypted ? (
              <Callout tone="info">It's already encrypted, so it's stored as it is. Restoring it needs the key it was encrypted with.</Callout>
            ) : (
              <Field label="Encryption" hint={mode === 'none' ? undefined : 'Encrypted on the way, before it reaches the bucket.'}>
                <div className="stack" style={{ gap: 8 }}>
                  <Segmented value={mode} onChange={setEnc} options={[...(encJobs.length ? [{ value: 'job' as const, label: 'Like a job' }] : []), { value: 'key', label: 'age public key' }, { value: 'passphrase', label: 'Passphrase' }, { value: 'none', label: 'None' }]} />
                  {mode === 'job' && <select className="select input" value={job} disabled={uploading} onChange={(e) => setJobId(e.target.value)}>{encJobs.map((j) => <option key={j.id} value={j.id}>{j.name} ({j.encryptRecipient ? 'public key' : 'passphrase'})</option>)}</select>}
                  {mode === 'key' && <input className="input mono" value={recipient} disabled={uploading} onChange={(e) => setRecipient(e.target.value)} placeholder="age1…" spellCheck={false} />}
                  {mode === 'passphrase' && <input className="input" type="password" value={pass} disabled={uploading} onChange={(e) => setPass(e.target.value)} placeholder="passphrase" autoComplete="new-password" />}
                  {mode === 'none' && <div className="small" style={{ color: 'var(--warn)' }}>The bucket will hold the backup unencrypted.</div>}
                </div>
              </Field>
            )}
          </>
        )}
        {uploading && (
          <div className="meter-row">
            <span className="muted">{progress! < 1 ? `Uploading ${Math.floor(progress! * 100)}%` : 'Finishing in S3…'}</span>
            <span className="right">{bytes((progress || 0) * file!.size)} of {bytes(file!.size)}</span>
            <div className="meter"><div style={{ width: `${(progress || 0) * 100}%` }} /></div>
          </div>
        )}
        {err && <Callout tone="err">{err}</Callout>}
      </div>
    </Modal>
  )
}
