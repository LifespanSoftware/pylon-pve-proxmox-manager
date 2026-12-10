import { ReactNode, useEffect, useState } from 'react'
import { AlertTriangle, CheckCircle2, ChevronDown, ChevronRight, Clock, Eraser, Eye, Save } from 'lucide-react'
import { api, CleanupCategory, CleanupReport, CleanupSettings, CleanupStatus } from '../api'
import { useMe } from '../App'
import { ago, bytes, Callout, Card, Confirm, dateTime, Segmented, Spinner, until, usePoll, useToast } from '../ui'

const HELP: Record<string, string> = {
  logs: 'Files log rotation has finished with under /var/log, like syslog.2.gz or pveproxy/access.log.1. Live log files are never touched.',
  journal: 'Closed systemd journal files (journalctl keeps the current one). Same as journalctl --vacuum-time.',
  tasks: 'Logs of finished Proxmox tasks in /var/log/pve/tasks. The tasks still appear in Proxmox, with an empty log.',
  backups: 'vzdump archives Proxmox wrote to the node’s backup storages (local, NFS, CIFS…), with their .log and .notes. Protected backups and Proxmox Backup Server are skipped; shared storage is cleaned from this Pylon’s node only. Your S3 backups are never touched.',
}

function NumberBox({ value, min, max, disabled, onChange, unit }: { value: number; min: number; max: number; disabled?: boolean; onChange: (n: number) => void; unit: string }) {
  return (
    <span className="row" style={{ gap: 6 }}>
      <input className="input" type="number" min={min} max={max} value={value} disabled={disabled} style={{ width: 84 }}
        onChange={(e) => onChange(parseInt(e.target.value || '0', 10))} />
      <span className="small muted">{unit}</span>
    </span>
  )
}

export default function Cleanup() {
  const me = useMe()
  const toast = useToast()
  const st = usePoll(() => api<CleanupStatus>('/api/cleanup'), 60000)
  const [f, setF] = useState<CleanupSettings | null>(null)
  const [dirty, setDirty] = useState(false)
  const [busy, setBusy] = useState<'' | 'save' | 'preview' | 'run'>('')
  const [preview, setPreview] = useState<CleanupReport | null>(null)
  const [result, setResult] = useState<CleanupReport | null>(null)
  const [confirm, setConfirm] = useState(false)
  const [node, setNode] = useState('')

  useEffect(() => { if (st.data && !dirty) setF(st.data.settings) }, [st.data])
  if (st.error && !st.data) return <Callout tone="err">{String(st.error)}</Callout>
  if (!st.data || !f) return <Spinner />
  const s = st.data
  const can = me.rights.configure
  const sel = s.nodes.find((n) => n.node === node) || s.nodes[0]
  const pick = (n: string) => { setNode(n); setPreview(null); setResult(null) }

  const set = (fn: (c: CleanupSettings) => void) => {
    const c: CleanupSettings = JSON.parse(JSON.stringify(f))
    fn(c)
    setF(c); setDirty(true); setPreview(null)
  }
  const save = async () => {
    setBusy('save')
    try { await api('/api/cleanup', { method: 'PUT', body: f }); setDirty(false); toast('ok', 'Cleanup rules saved'); st.reload() } catch (e: any) { toast('err', e.message) } finally { setBusy('') }
  }
  const doPreview = async () => {
    setBusy('preview'); setResult(null)
    try { setPreview(await api<CleanupReport>(`/api/cleanup/preview?node=${encodeURIComponent(sel.node)}`, { body: f })) } catch (e: any) { toast('err', e.message) } finally { setBusy('') }
  }
  const run = async () => {
    setBusy('run')
    try {
      const r = await api<CleanupReport>(`/api/cleanup/run?node=${encodeURIComponent(sel.node)}`, { body: f })
      setResult(r); setPreview(null)
      toast(r.failed ? 'err' : 'ok', r.failed ? `Freed ${bytes(r.freed)}; ${r.failed} item(s) couldn't be deleted` : `Freed ${bytes(r.freed)} on ${r.node}`)
      st.reload()
    } catch (e: any) { toast('err', e.message) } finally { setBusy('') }
  }
  const anyOn = f.logs.enabled || f.journal.enabled || f.tasks.enabled || f.backups.enabled

  const rule = (id: 'logs' | 'journal' | 'tasks', label: string, min: number) => (
    <div className="cleanup-rule" key={id}>
      <label className="check"><input type="checkbox" checked={f[id].enabled} disabled={!can} onChange={(e) => set((c) => { c[id].enabled = e.target.checked })} /><b>{label}</b></label>
      <div className="row wrap" style={{ gap: 8 }}>
        <span className="small">older than</span>
        <NumberBox value={f[id].days} min={min} max={3650} unit="days" disabled={!can || !f[id].enabled} onChange={(n) => set((c) => { c[id].days = n })} />
      </div>
      <div className="small muted full">{HELP[id]}</div>
    </div>
  )

  return (
    <div className="stack" style={{ maxWidth: 960 }}>
      <div className="page-head">
        <div><h1>Host cleanup</h1><p>Frees disk space on your Proxmox nodes: old logs and old local vzdump backups. Nothing in your backup targets is touched.</p></div>
        {s.nodes.length > 1 && <Segmented value={sel.node} options={s.nodes.map((n) => ({ value: n.node, label: n.node + (n.role === 'agent' && !n.connected ? ' (offline)' : '') }))} onChange={pick} />}
      </div>

      {!s.available && <Callout tone="warn">Cleanup isn't available in this Pylon.</Callout>}
      {sel.role === 'agent' && !sel.connected && <Callout tone="warn">The Pylon agent on {sel.node} isn't connected, so it can't be cleaned up right now. Check <code>systemctl status pylon</code> on {sel.node}.</Callout>}

      <Card title="What to clean" icon={<Eraser size={16} />}>
        <div className="stack" style={{ gap: 16 }}>
          {rule('logs', 'Rotated log files', 1)}
          {rule('journal', 'Archived system journal', 1)}
          {rule('tasks', 'Proxmox task logs', 7)}
          <div className="cleanup-rule">
            <label className="check"><input type="checkbox" checked={f.backups.enabled} disabled={!can} onChange={(e) => set((c) => { c.backups.enabled = e.target.checked })} /><b>Local vzdump backups</b></label>
            <div className="row wrap" style={{ gap: 8 }}>
              <span className="small">older than</span>
              <NumberBox value={f.backups.days} min={1} max={3650} unit="days" disabled={!can || !f.backups.enabled} onChange={(n) => set((c) => { c.backups.days = n })} />
              <span className="small">but keep the newest</span>
              <NumberBox value={f.backups.keepPerGuest} min={1} max={100} unit="per guest" disabled={!can || !f.backups.enabled} onChange={(n) => set((c) => { c.backups.keepPerGuest = n })} />
            </div>
            <div className="small muted full">{HELP.backups}</div>
          </div>

          <div style={{ borderTop: '1px solid var(--border)', paddingTop: 14 }} className="stack">
            <label className="check"><input type="checkbox" checked={f.auto} disabled={!can} onChange={(e) => set((c) => { c.auto = e.target.checked })} />Run these rules automatically every day at 04:20{s.nodes.length > 1 ? ', on every node' : ''}</label>
            <div className="small muted" style={{ paddingLeft: 24 }}>
              {s.settings.auto && s.nextAuto && !dirty ? <><Clock size={12} style={{ verticalAlign: -1 }} /> Next run {dateTime(s.nextAuto)} ({until(s.nextAuto)}). {s.nodes.length > 1 ? `Runs on ${s.nodes.map((n) => n.node).join(', ')}. ` : ''}Each run is in the audit log.</> : 'Off unless you tick it and save. You can always clean up by hand below.'}
            </div>
            {f.auto && f.backups.enabled && !s.hasApiToken && (
              <Callout tone="warn">Scheduled cleanups delete local backups with the API token from Settings, and none is set, so they'd skip backups. Add the token under Settings → API token.</Callout>
            )}
          </div>

          {can && (
            <div className="row wrap" style={{ gap: 8 }}>
              <button className="btn" disabled={!!busy || !dirty} onClick={save}>{busy === 'save' ? <Spinner /> : <Save size={15} />}Save rules</button>
              <div className="spacer" />
              <button className="btn" disabled={!!busy || !anyOn || (sel.role === 'agent' && !sel.connected)} onClick={doPreview}>{busy === 'preview' ? <Spinner /> : <Eye size={15} />}Preview {s.nodes.length > 1 ? sel.node : ''}</button>
              <button className="btn primary" disabled={!!busy || !anyOn || !preview || preview.found === 0} title={!preview ? 'Preview first to see what will be deleted' : undefined} onClick={() => setConfirm(true)}>
                {busy === 'run' ? <Spinner /> : <Eraser size={15} />}Clean up {s.nodes.length > 1 ? sel.node : 'now'}
              </button>
            </div>
          )}
        </div>
      </Card>

      {preview && <ReportCard rep={preview} title={preview.found ? `Preview: ${preview.found} item(s), ${bytes(preview.bytes)} would be freed` : 'Preview: nothing to clean'} />}
      {result && <ReportCard rep={result} title={`Cleaned up: freed ${bytes(result.freed)}`} />}

      {!result && sel.last && (
        <ReportCard key={sel.node} rep={sel.last} collapsed title={<>Last cleanup of {sel.node} {ago(sel.last.time)} <span className="small muted" style={{ fontWeight: 400 }}>· {sel.last.trigger === 'schedule' ? 'automatic' : `by ${sel.last.user}`} · freed {bytes(sel.last.freed)}</span></>} />
      )}

      {confirm && preview && (
        <Confirm title="Clean up now?" danger confirm={`Delete ${preview.found} item(s)`} onClose={() => setConfirm(false)} onConfirm={run}
          body={<div className="stack" style={{ gap: 8 }}>
            <div>This permanently deletes from <b>{preview.node}</b>:</div>
            <ul style={{ margin: 0, paddingLeft: 20 }}>
              {preview.categories.filter((c) => c.found > 0).map((c) => <li key={c.id}>{c.label}: {c.found} ({bytes(c.bytes)})</li>)}
            </ul>
            {preview.categories.some((c) => c.id === 'backups' && c.found > 0) && <Callout tone="warn">Local backups can't be brought back. Copies in S3 aren't affected.</Callout>}
          </div>} />
      )}
    </div>
  )
}

function ReportCard({ rep, title, collapsed }: { rep: CleanupReport; title: ReactNode; collapsed?: boolean }) {
  const [open, setOpen] = useState<string>('')
  const [shown, setShown] = useState(!collapsed)
  const cats = rep.categories.filter((c) => c.enabled)
  return (
    <Card title={title} flush actions={collapsed ? <button className="btn sm ghost" onClick={() => setShown(!shown)}>{shown ? 'Hide' : 'Details'}</button> : undefined}>
      {shown && (
        <table className="table">
          <thead><tr><th style={{ width: 24 }} /><th>What</th><th>Rule</th><th>{rep.dryRun ? 'Would delete' : 'Deleted'}</th><th>Space</th></tr></thead>
          <tbody>
            {cats.length === 0 && <tr><td colSpan={5} className="small muted">No rules were on.</td></tr>}
            {cats.map((c) => <CatRows key={c.id} c={c} dry={rep.dryRun} open={open === c.id} toggle={() => setOpen(open === c.id ? '' : c.id)} />)}
          </tbody>
        </table>
      )}
    </Card>
  )
}

function CatRows({ c, dry, open, toggle }: { c: CleanupCategory; dry: boolean; open: boolean; toggle: () => void }) {
  const n = dry ? c.found : c.deleted
  const size = dry ? c.bytes : c.freed
  return (
    <>
      <tr className={c.items.length ? 'clickable' : ''} onClick={c.items.length ? toggle : undefined}>
        <td>{c.items.length ? (open ? <ChevronDown size={14} /> : <ChevronRight size={14} />) : null}</td>
        <td>
          <b>{c.label}</b>
          {c.error && <div className="small" style={{ color: 'var(--err)' }}><AlertTriangle size={12} style={{ verticalAlign: -1 }} /> {c.error}</div>}
          {c.note && <div className="small muted">{c.note}</div>}
        </td>
        <td className="small muted">{c.rule}</td>
        <td>{n === 0 && !c.failed ? <span className="small muted">nothing</span> : <span className="row" style={{ gap: 6 }}>{!dry && !c.failed && <CheckCircle2 size={13} color="var(--ok)" />}{n}{c.failed ? <span className="badge err">{c.failed} failed</span> : null}</span>}</td>
        <td className="mono small" style={{ whiteSpace: 'nowrap' }}>{size ? bytes(size) : '—'}</td>
      </tr>
      {open && (
        <tr>
          <td />
          <td colSpan={4} style={{ paddingTop: 0 }}>
            <div className="table-wrap" style={{ maxHeight: 320, overflowY: 'auto' }}>
              <table className="table">
                <tbody>
                  {c.items.map((it) => (
                    <tr key={it.path}>
                      <td className="mono small" style={{ wordBreak: 'break-all' }}>{it.path}{it.error && <div style={{ color: 'var(--err)' }}>{it.error}</div>}</td>
                      <td className="small muted" style={{ whiteSpace: 'nowrap' }}>{dateTime(it.time)}</td>
                      <td className="mono small" style={{ whiteSpace: 'nowrap' }}>{bytes(it.size)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {c.more ? <div className="small muted" style={{ padding: '6px 0' }}>…and {c.more} more</div> : null}
          </td>
        </tr>
      )}
    </>
  )
}
