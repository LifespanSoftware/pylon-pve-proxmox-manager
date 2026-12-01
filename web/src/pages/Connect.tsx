import { useState } from 'react'
import { Bot, Check, ShieldCheck, X } from 'lucide-react'
import { api } from '../api'
import { Callout, Card, Spinner, usePoll } from '../ui'

interface ConsentInfo { client: string; redirectHost: string; user: string; canApprove: boolean; allowRequests: boolean }

/** The OAuth consent page: an MCP client (Claude) asks to connect to Pylon. */
export default function Connect({ id }: { id: string }) {
  const info = usePoll(() => api<ConsentInfo>(`/api/oauth/consent/${encodeURIComponent(id)}`), 0)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const decide = async (allow: boolean) => {
    setBusy(true); setErr('')
    try {
      const r = await api<{ redirect: string }>('/api/oauth/decide', { body: { id, allow } })
      location.href = r.redirect
    } catch (e: any) { setErr(e.message); setBusy(false) }
  }
  if (info.error) return <div style={{ maxWidth: 560 }}><Callout tone="err">{info.error}</Callout></div>
  if (!info.data) return <Spinner />
  const d = info.data
  return (
    <div style={{ maxWidth: 560, margin: '24px auto' }}>
      <Card title={<>Connect {d.client} to Pylon?</>} icon={<Bot size={18} />}>
        <div className="stack">
          <div>
            <b>{d.client}</b> (returning to <span className="mono">{d.redirectHost}</span>) wants to use Pylon as <b>{d.user}</b>.
          </div>
          <div className="small stack" style={{ gap: 6 }}>
            <div className="row" style={{ gap: 8, alignItems: 'flex-start' }}><Check size={15} color="var(--ok)" /><span>Read Pylon's status, errors, activity log, backups, jobs, runs and targets. Never secrets or keys.</span></div>
            {d.allowRequests ? (
              <div className="row" style={{ gap: 8, alignItems: 'flex-start' }}><ShieldCheck size={15} color="var(--info)" /><span>Ask for changes (run or pause a job, check backups, take a host config copy) and leave suggestions. Nothing changes until an admin approves it in Pylon.</span></div>
            ) : (
              <div className="row" style={{ gap: 8, alignItems: 'flex-start' }}><X size={15} className="muted" /><span className="muted">No changes: "Let Claude suggest and request changes" is off.</span></div>
            )}
          </div>
          <div className="small muted">You can disconnect it at any time under System → Claude connector.</div>
          {!d.canApprove && <Callout tone="warn">Only a Pylon admin (Sys.Modify in Proxmox) can connect Claude. Sign in with an admin account.</Callout>}
          {err && <Callout tone="err">{err}</Callout>}
          <div className="row" style={{ justifyContent: 'flex-end' }}>
            <button className="btn" disabled={busy} onClick={() => decide(false)}>Deny</button>
            <button className="btn primary" disabled={busy || !d.canApprove} onClick={() => decide(true)}>{busy ? <Spinner /> : <Check size={15} />}Allow</button>
          </div>
        </div>
      </Card>
    </div>
  )
}
