import { useState } from 'react'
import { Bot, Check, Copy, Lightbulb, Plug, Unplug, X } from 'lucide-react'
import { api } from '../api'
import { ago, Callout, Card, Confirm, dateTime, Empty, Spinner, usePoll, useToast } from '../ui'

interface Settings { enabled: boolean; allowRequests: boolean; runJobsNow: boolean }
interface Client { id: string; clientName: string; user: string; created: string; lastUsed?: string; active: boolean }
interface Req { id: string; kind: string; summary: string; reason: string; status: string; created: string; by: string; client: string; decidedBy?: string; decidedAt?: string; result?: string }
interface Sugg { id: string; title: string; detail: string; status: string; created: string; by: string; note?: string }
interface State { settings: Settings; url: string; clients: Client[]; requests: Req[]; suggestions: Sugg[]; tools: { name: string; title: string; changes: boolean }[]; hasApiToken: boolean }

const TONE: Record<string, string> = { pending: 'warn', done: 'ok', rejected: '', failed: 'err', deciding: 'info' }

export default function Connector() {
  const toast = useToast()
  const st = usePoll(() => api<State>('/api/connector'), 15000)
  const [busy, setBusy] = useState('')
  const [disc, setDisc] = useState<Client | null>(null)
  if (!st.data) return <Spinner />
  const s = st.data
  const save = async (p: Partial<Settings>) => {
    setBusy('settings')
    try { await api('/api/connector', { method: 'PUT', body: { ...s.settings, ...p } }); st.reload() } catch (e: any) { toast('err', e.message) } finally { setBusy('') }
  }
  const decide = async (r: Req, d: 'approve' | 'reject') => {
    setBusy(r.id)
    try {
      const out = await api<Req>(`/api/connector/requests/${r.id}/${d}`, { method: 'POST' })
      toast(out.status === 'failed' ? 'err' : 'ok', out.status === 'failed' ? `Failed: ${out.result}` : d === 'approve' ? `Done: ${out.summary}` : 'Rejected')
      st.reload()
    } catch (e: any) { toast('err', e.message) } finally { setBusy('') }
  }
  const setSugg = async (x: Sugg, status: string) => {
    try { await api(`/api/connector/suggestions/${x.id}`, { method: 'PUT', body: { status } }); st.reload() } catch (e: any) { toast('err', e.message) }
  }
  const pending = s.requests.filter((r) => r.status === 'pending')
  const history = s.requests.filter((r) => r.status !== 'pending')
  const openSugg = s.suggestions.filter((x) => x.status === 'open')

  return (
    <div className="stack" style={{ maxWidth: 1000 }}>
      <div className="page-head">
        <div><h1>Claude connector</h1><p>Let Claude read Pylon's status and backups, and ask for changes that you approve here.</p></div>
      </div>

      <Card title="Connection" icon={<Bot size={16} />}>
        <div className="stack" style={{ gap: 14 }}>
          <label className="check"><input type="checkbox" checked={s.settings.enabled} disabled={!!busy} onChange={(e) => save({ enabled: e.target.checked })} /><b>Allow Claude to connect</b></label>
          {s.settings.enabled && (
            <div className="stack" style={{ gap: 6, paddingLeft: 24 }}>
              <div className="row" style={{ gap: 8 }}>
                <input className="input mono" readOnly value={s.url} onFocus={(e) => e.target.select()} style={{ flex: 1 }} />
                <button className="btn" onClick={() => { navigator.clipboard?.writeText(s.url); toast('ok', 'Copied') }}><Copy size={15} />Copy</button>
              </div>
              <div className="small muted">In Claude: Settings → Connectors → Add custom connector, and paste this address. Claude opens Pylon to sign in; an admin approves the connection there. Use the address Claude can reach (e.g. your Cloudflare Tunnel's https:// name), not a local IP.</div>
              {!s.url.startsWith('https://') && <Callout tone="warn">This page was opened over plain http. Claude needs an https:// address: open Pylon through your tunnel or reverse proxy to get the right one.</Callout>}
            </div>
          )}
          <label className="check"><input type="checkbox" checked={s.settings.allowRequests} disabled={!!busy || !s.settings.enabled} onChange={(e) => save({ allowRequests: e.target.checked })} />Let Claude suggest and request changes</label>
          <div className="small muted" style={{ paddingLeft: 24, marginTop: -8 }}>Requests (run or pause a job, check backups, take a host config copy) wait below until an admin approves them, and then run with that admin's Proxmox rights.</div>
          <label className="check"><input type="checkbox" checked={s.settings.runJobsNow} disabled={!!busy || !s.settings.allowRequests} onChange={(e) => save({ runJobsNow: e.target.checked })} />Backup runs Claude asks for may start at once, without approval</label>
          {s.settings.enabled && !s.hasApiToken && <Callout tone="warn">Claude reads nodes and storage with the API token from Settings, and none is set, so its status leaves them out.</Callout>}
        </div>
      </Card>

      <Card title={<>Waiting for approval {pending.length > 0 && <span className="badge warn">{pending.length}</span>}</>} flush>
        {pending.length === 0 ? <div className="card-body small muted">Nothing is waiting.</div> : (
          <div className="attention">
            {pending.map((r) => (
              <div key={r.id} className="attention-item" style={{ cursor: 'default' }}>
                <Plug size={16} color="var(--warn)" />
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div style={{ fontWeight: 600 }}>{r.summary}</div>
                  <div className="small">“{r.reason}”</div>
                  <div className="small muted">{r.by} · {r.client} · {ago(r.created)}</div>
                </div>
                <button className="btn sm" disabled={busy === r.id} onClick={() => decide(r, 'reject')}><X size={13} />Reject</button>
                <button className="btn sm primary" disabled={busy === r.id} onClick={() => decide(r, 'approve')}>{busy === r.id ? <Spinner /> : <Check size={13} />}Approve</button>
              </div>
            ))}
          </div>
        )}
      </Card>

      <Card title="Connected" flush>
        {s.clients.length === 0 ? <div className="card-body small muted">No client is connected.</div> : (
          <div className="table-wrap">
            <table className="table">
              <thead><tr><th>Client</th><th>Approved by</th><th>Connected</th><th>Last used</th><th /></tr></thead>
              <tbody>
                {s.clients.map((c) => (
                  <tr key={c.id}>
                    <td><b>{c.clientName}</b>{!c.active && <span className="badge" style={{ marginLeft: 6 }}>expired</span>}</td>
                    <td className="small">{c.user}</td>
                    <td className="small muted">{dateTime(c.created)}</td>
                    <td className="small muted">{c.lastUsed ? ago(c.lastUsed) : 'never'}</td>
                    <td className="actions"><button className="btn sm danger" onClick={() => setDisc(c)}><Unplug size={13} />Disconnect</button></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      <Card title={<>Suggestions {openSugg.length > 0 && <span className="badge accent">{openSugg.length} open</span>}</>} icon={<Lightbulb size={16} />} flush>
        {s.suggestions.length === 0 ? <div className="card-body"><Empty icon={<Lightbulb size={20} />} title="No suggestions yet">Ideas Claude leaves with suggest_improvement appear here. When Claude works in Pylon's repository it adds open ones to ROADMAP.md and marks them added.</Empty></div> : (
          <div className="attention">
            {s.suggestions.map((x) => (
              <div key={x.id} className="attention-item" style={{ cursor: 'default' }}>
                <Lightbulb size={16} className="muted" />
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div style={{ fontWeight: 600 }}>{x.title} <span className={`badge ${x.status === 'open' ? 'accent' : x.status === 'added' ? 'ok' : ''}`}>{x.status}</span></div>
                  <div className="small" style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{x.detail}</div>
                  <div className="small muted">{x.by} · {ago(x.created)}{x.note ? ` · ${x.note}` : ''}</div>
                </div>
                {x.status === 'open' ? <>
                  <button className="btn sm ghost" onClick={() => setSugg(x, 'dismissed')}>Dismiss</button>
                  <button className="btn sm" onClick={() => setSugg(x, 'added')}><Check size={13} />Added</button>
                </> : <button className="btn sm ghost" onClick={() => setSugg(x, 'open')}>Reopen</button>}
              </div>
            ))}
          </div>
        )}
      </Card>

      {history.length > 0 && (
        <Card title="Past requests" flush>
          <div className="table-wrap">
            <table className="table">
              <thead><tr><th>Request</th><th>Result</th><th>Decided</th></tr></thead>
              <tbody>
                {history.slice(0, 50).map((r) => (
                  <tr key={r.id}>
                    <td><b>{r.summary}</b><div className="small muted">“{r.reason}” · {r.by}</div></td>
                    <td><span className={`badge ${TONE[r.status] || ''}`}>{r.status}</span>{r.result && <div className="small muted" style={{ overflowWrap: 'anywhere' }}>{r.result}</div>}</td>
                    <td className="small muted">{r.decidedBy ? `${r.decidedBy}, ${ago(r.decidedAt!)}` : ''}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}

      <Card title="What Claude can use">
        <div className="small stack" style={{ gap: 8 }}>
          <div><b>Read:</b> {s.tools.filter((t) => !t.changes).map((t) => t.name).join(', ')}</div>
          <div className={s.settings.allowRequests ? '' : 'muted'}><b>Ask and suggest</b>{s.settings.allowRequests ? '' : ' (off)'}: {s.tools.filter((t) => t.changes).map((t) => t.name).join(', ')}</div>
          <div className="muted">Everything Claude asks for, and every approval, is in the audit log as “claude (via &lt;admin&gt;)”. Secrets and keys are never shown to it.</div>
        </div>
      </Card>

      {disc && <Confirm title={`Disconnect ${disc.clientName}?`} danger confirm="Disconnect" onClose={() => setDisc(null)}
        body={<>Its tokens stop working at once. To use it again, add the connector in Claude again and approve it.</>}
        onConfirm={async () => { await api(`/api/connector/clients/${disc.id}`, { method: 'DELETE' }); toast('ok', 'Disconnected'); st.reload() }} />}
    </div>
  )
}
