import { useEffect, useState } from 'react'
import { BellRing, BookOpen, CheckCircle2, Construction, Laptop, LogOut, Mail, Send, ToggleLeft } from 'lucide-react'
import { AlertSettings, api, EmailSettings, Feature, KBStatus, Maintenance, SessionInfo } from '../api'
import { useMe, useRefreshMe } from '../App'
import { ago, Callout, Card, Confirm, dateTime, Field, Spinner, usePoll, useToast } from '../ui'

// ---------- signed-in devices ----------

function SessionTable({ list, onEnd, showUser }: { list: SessionInfo[]; onEnd: (s: SessionInfo) => void; showUser?: boolean }) {
  return (
    <table className="table">
      <thead><tr>{showUser && <th>User</th>}<th>Device</th><th>Address</th><th>Signed in</th><th>Last active</th><th /></tr></thead>
      <tbody>
        {list.map((s) => (
          <tr key={s.id}>
            {showUser && <td className="small"><b>{s.user}</b></td>}
            <td className="small">{s.device}{s.current && <span className="badge ok" style={{ marginLeft: 8 }}>This device</span>}</td>
            <td className="mono small muted">{s.remote || '–'}</td>
            <td className="small muted" title={dateTime(s.created)}>{ago(s.created)}</td>
            <td className="small muted" title={dateTime(s.lastSeen)}>{ago(s.lastSeen)}</td>
            <td className="actions">{!s.current && <button className="btn sm ghost" onClick={() => onEnd(s)}><LogOut size={13} />Sign out</button>}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

export function DevicesCard() {
  const toast = useToast()
  const st = usePoll(() => api<SessionInfo[]>('/api/me/sessions'), 30000)
  const [confirm, setConfirm] = useState(false)
  const list = st.data || []
  const others = list.filter((s) => !s.current).length
  const end = async (s: SessionInfo) => {
    try { await api('/api/me/sessions/' + s.id, { method: 'DELETE' }); toast('ok', `${s.device} signed out`); st.reload() } catch (e: any) { toast('err', e.message) }
  }
  return (
    <Card title="Signed-in devices" icon={<Laptop size={16} />} flush
      actions={others > 0 && <button className="btn sm" onClick={() => setConfirm(true)}><LogOut size={13} />Sign out other devices</button>}>
      {!st.data ? <div className="card-body"><Spinner /></div> : <SessionTable list={list} onEnd={end} />}
      <div className="card-body small muted" style={{ paddingTop: 8 }}>Where you're signed in to Pylon. A session ends after 8 hours without use, or 24 hours after signing in. Signing out a device doesn't change your password.</div>
      {confirm && <Confirm title="Sign out other devices?" body={`Your ${others} other session${others === 1 ? '' : 's'} end now. This one stays signed in.`} confirm="Sign them out"
        onClose={() => setConfirm(false)} onConfirm={async () => {
          try { const r = await api<{ signedOut: number }>('/api/me/sessions/others', { method: 'POST' }); toast('ok', `${r.signedOut} signed out`); st.reload() } catch (e: any) { toast('err', e.message) }
        }} />}
    </Card>
  )
}

export function AllSessionsCard() {
  const toast = useToast()
  const st = usePoll(() => api<SessionInfo[]>('/api/sessions'), 30000)
  const end = async (s: SessionInfo) => {
    try { await api('/api/sessions/' + s.id, { method: 'DELETE' }); toast('ok', `${s.user} signed out on ${s.device}`); st.reload() } catch (e: any) { toast('err', e.message) }
  }
  return (
    <Card title="Everyone signed in" icon={<Laptop size={16} />} flush>
      {!st.data ? <div className="card-body"><Spinner /></div> : <SessionTable list={st.data} onEnd={end} showUser />}
      <div className="card-body small muted" style={{ paddingTop: 8 }}>Disabling or removing a user on the Users page signs them out everywhere too.</div>
    </Card>
  )
}

// ---------- email ----------

export function EmailCard() {
  const me = useMe()
  const toast = useToast()
  const st = usePoll(() => api<EmailSettings>('/api/email'), 0)
  const [f, setF] = useState<EmailSettings | null>(null)
  const [busy, setBusy] = useState(false)
  const [testTo, setTestTo] = useState('')
  const [testing, setTesting] = useState(false)
  useEffect(() => { if (st.data) setF({ ...st.data, password: '' }) }, [st.data])
  if (!f) return <Card title="Email" icon={<Mail size={16} />}><Spinner /></Card>
  const set = (p: Partial<EmailSettings>) => setF({ ...f, ...p })
  const can = me.rights.configure
  const save = async () => {
    setBusy(true)
    try { const r = await api<EmailSettings>('/api/email', { method: 'PUT', body: f }); st.setData(r); toast('ok', 'Email settings saved') } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
  }
  const test = async () => {
    setTesting(true)
    try { await api('/api/email/test', { body: { to: testTo } }); toast('ok', `Test email sent to ${testTo}`) } catch (e: any) { toast('err', e.message) } finally { setTesting(false) }
  }
  const defPort = f.security === 'tls' ? 465 : f.security === 'none' ? 25 : 587
  return (
    <Card title="Email" icon={<Mail size={16} />}>
      <div className="stack" style={{ gap: 14 }}>
        <div className="small">The mail server Pylon sends alerts and invites through. Any SMTP server works: your mail provider's, or a relay on your network.</div>
        <div className="form-grid">
          <Field label="SMTP server" hint="e.g. smtp.fastmail.com"><input className="input mono" value={f.host || ''} disabled={!can} onChange={(e) => set({ host: e.target.value })} spellCheck={false} /></Field>
          <Field label="Security">
            <select className="select input" value={f.security || 'starttls'} disabled={!can} onChange={(e) => set({ security: e.target.value as EmailSettings['security'] })}>
              <option value="starttls">STARTTLS (usually port 587)</option>
              <option value="tls">TLS (usually port 465)</option>
              <option value="none">None (a relay on your own network)</option>
            </select>
          </Field>
          <Field label="Port" hint={`Empty for ${defPort}`}><input className="input mono" inputMode="numeric" value={f.port || ''} disabled={!can} onChange={(e) => set({ port: Number(e.target.value.replace(/\D/g, '')) || 0 })} placeholder={String(defPort)} /></Field>
          <Field label="From" hint="e.g. Pylon <pylon@example.com>"><input className="input" value={f.from || ''} disabled={!can} onChange={(e) => set({ from: e.target.value })} /></Field>
          <Field label="User name" hint="Empty if the server doesn't need a sign-in"><input className="input" value={f.username || ''} disabled={!can} onChange={(e) => set({ username: e.target.value })} autoComplete="off" /></Field>
          <Field label="Password" hint={f.hasPassword ? 'Saved. Leave empty to keep it.' : 'Stored encrypted; never shown again.'}>
            <input className="input" type="password" value={f.password || ''} disabled={!can} onChange={(e) => set({ password: e.target.value })} placeholder={f.hasPassword ? '••••••••' : ''} autoComplete="new-password" />
          </Field>
        </div>
        <label className="check"><input type="checkbox" checked={!!f.skipVerify} disabled={!can} onChange={(e) => set({ skipVerify: e.target.checked })} />Accept a self-signed certificate (only for a relay you run)</label>
        {can && <div className="row wrap">
          <button className="btn primary" disabled={busy} onClick={save}>{busy && <Spinner />}Save</button>
          <div className="spacer" />
          <input className="input" style={{ width: 240 }} placeholder="you@example.com" value={testTo} onChange={(e) => setTestTo(e.target.value)} aria-label="Send a test email to" />
          <button className="btn" disabled={testing || !testTo || !st.data?.host} onClick={test} title={!st.data?.host ? 'Save the settings first' : ''}>{testing ? <Spinner /> : <Send size={14} />}Send test email</button>
        </div>}
      </div>
    </Card>
  )
}

// ---------- alerts ----------

export function AlertsCard() {
  const me = useMe()
  const toast = useToast()
  const st = usePoll(() => api<AlertSettings>('/api/alerts/settings'), 0)
  const [f, setF] = useState<(AlertSettings & { to: string }) | null>(null)
  const [busy, setBusy] = useState(false)
  const [testing, setTesting] = useState(false)
  useEffect(() => { if (st.data) setF({ ...st.data, ntfyToken: '', to: (st.data.emailTo || []).join(', ') }) }, [st.data])
  if (!f) return <Card title="Alerts" icon={<BellRing size={16} />}><Spinner /></Card>
  const set = (p: Partial<typeof f>) => setF({ ...f, ...p })
  const can = me.rights.configure
  const save = async () => {
    setBusy(true)
    try {
      const r = await api<AlertSettings>('/api/alerts/settings', { method: 'PUT', body: { ...f, emailTo: f.to.split(/[,;\s]+/).filter(Boolean) } })
      st.setData(r); toast('ok', 'Alert settings saved')
    } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
  }
  const test = async () => {
    setTesting(true)
    try { const r = await api<{ sent: string[] }>('/api/alerts/test', { method: 'POST' }); toast('ok', 'Test alert sent by ' + r.sent.join(' and ')) } catch (e: any) { toast('err', e.message) } finally { setTesting(false) }
  }
  return (
    <Card title="Alerts" icon={<BellRing size={16} />}>
      <div className="stack" style={{ gap: 14 }}>
        <div className="small">New problems always show in the bell at the top of every page: new errors, failed or partly failed backups, storage over 90% full, a node or agent offline, an overdue job, a target that can't be reached, a failed backup check, and new releases. Send them on as well:</div>
        <label className="check"><input type="checkbox" checked={f.email} disabled={!can} onChange={(e) => set({ email: e.target.checked })} />By email</label>
        {f.email && <>
          {!f.emailReady && <Callout tone="warn">Set up the mail server in the Email card first.</Callout>}
          <Field label="Send to" hint="One or more addresses, separated by commas"><input className="input" value={f.to} disabled={!can} onChange={(e) => set({ to: e.target.value })} placeholder="you@example.com" /></Field>
        </>}
        <Field label="Push notifications (ntfy)" hint={<>A topic URL, e.g. <code>https://ntfy.sh/your-secret-topic</code>, or your own ntfy server. Subscribe to it in the ntfy app on your phone. Empty for none.</>}>
          <input className="input mono" value={f.ntfyUrl || ''} disabled={!can} onChange={(e) => set({ ntfyUrl: e.target.value })} spellCheck={false} />
        </Field>
        {f.ntfyUrl && <Field label="ntfy access token" hint={f.hasNtfyToken ? 'Saved. Leave empty to keep it.' : 'Only if your topic needs one.'}>
          <input className="input mono" type="password" value={f.ntfyToken || ''} disabled={!can} onChange={(e) => set({ ntfyToken: e.target.value })} placeholder={f.hasNtfyToken ? '••••••••' : 'tk_…'} autoComplete="off" />
        </Field>}
        <label className="check"><input type="checkbox" checked={!!f.warnings} disabled={!can} onChange={(e) => set({ warnings: e.target.checked })} />Send warnings too (partly failed backups, storage over 90%), not only failures</label>
        {can && <div className="row">
          <button className="btn primary" disabled={busy} onClick={save}>{busy && <Spinner />}Save</button>
          <button className="btn" disabled={testing || !((st.data?.email && st.data?.emailTo?.length) || st.data?.ntfyUrl)} onClick={test}>{testing ? <Spinner /> : <Send size={14} />}Send a test alert</button>
        </div>}
      </div>
    </Card>
  )
}

// ---------- Knowledge Bank ----------

export function KnowledgeBankCard() {
  const me = useMe()
  const toast = useToast()
  const st = usePoll(() => api<KBStatus>('/api/knowledge-bank'), 0)
  const [url, setUrl] = useState('')
  const [key, setKey] = useState('')
  const [busy, setBusy] = useState(false)
  const [testing, setTesting] = useState(false)
  useEffect(() => { if (st.data) setUrl(st.data.savedUrl || '') }, [st.data])
  const s = st.data
  if (!s) return <Card title="Knowledge Bank" icon={<BookOpen size={16} />}><Spinner /></Card>
  const can = me.rights.configure && s.from !== 'environment'
  const save = async () => {
    setBusy(true)
    try { const r = await api<KBStatus>('/api/knowledge-bank', { method: 'PUT', body: { url, key } }); st.setData(r); setKey(''); toast('ok', 'Saved') } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
  }
  const test = async () => {
    setTesting(true)
    try { const r = await api<{ memories: number }>('/api/knowledge-bank/test', { method: 'POST' }); toast('ok', `Connected. The bank knows ${r.memories} thing${r.memories === 1 ? '' : 's'} for Pylon.`) } catch (e: any) { toast('err', e.message) } finally { setTesting(false) }
  }
  return (
    <Card title="Knowledge Bank" icon={<BookOpen size={16} />}>
      <div className="stack" style={{ gap: 14 }}>
        <div className="small">Your Knowledge Bank learns from your apps. Pylon has no AI of its own, so it sends feedback and lasting facts only: when you approve or turn down one of Claude's requests or suggestions, and settings that show a preference (when updates run, where alerts go). Nothing about your guests or backups' contents is sent.</div>
        {s.configured
          ? <div className="row small"><CheckCircle2 size={16} color="var(--ok)" />Connected to <code>{s.url}</code>{s.from === 'environment' ? ' (from TAVVI_APP_KEY in /etc/default/pylon)' : ''}.</div>
          : <div className="small muted">Not connected.</div>}
        {s.from === 'environment'
          ? <div className="small muted">To change it, edit /etc/default/pylon on the node and restart Pylon.</div>
          : <div className="form-grid">
            <Field label="Tavvi.app API address" hint="Leave empty for https://api.tavvi.app"><input className="input mono" value={url} placeholder="https://api.tavvi.app" disabled={!can} onChange={(e) => setUrl(e.target.value)} spellCheck={false} /></Field>
            <Field label="App key" hint={s.savedHasKey ? 'Saved. Leave empty to keep it.' : 'Network Manager → Apps → Pylon → New key'}>
              <input className="input mono" type="password" value={key} disabled={!can} onChange={(e) => setKey(e.target.value)} placeholder={s.savedHasKey ? '••••••••' : 'tk_pylon_…'} autoComplete="off" />
            </Field>
          </div>}
        {me.rights.configure && <div className="row">
          {can && <button className="btn primary" disabled={busy} onClick={save}>{busy && <Spinner />}Save</button>}
          <button className="btn" disabled={testing || !s.configured} onClick={test}>{testing && <Spinner />}Test connection</button>
        </div>}
      </div>
    </Card>
  )
}

// ---------- feature flags ----------

export function FeaturesCard() {
  const me = useMe()
  const refreshMe = useRefreshMe()
  const toast = useToast()
  const st = usePoll(() => api<Feature[]>('/api/features'), 0)
  const flip = async (f: Feature) => {
    try {
      const r = await api<Feature[]>('/api/features', { method: 'PUT', body: { [f.id]: !f.on } })
      st.setData(r); refreshMe(); toast('ok', `${f.label} ${f.on ? 'off' : 'on'}`)
    } catch (e: any) { toast('err', e.message) }
  }
  return (
    <Card title="Features" icon={<ToggleLeft size={16} />} flush>
      {!st.data ? <div className="card-body"><Spinner /></div> : (
        <table className="table">
          <tbody>
            {st.data.map((f) => (
              <tr key={f.id}>
                <td style={{ width: 44 }}><input type="checkbox" role="switch" aria-label={f.label} checked={f.on} disabled={!me.rights.configure} onChange={() => flip(f)} /></td>
                <td><b>{f.label}</b>{f.on !== f.default && <span className="badge warn" style={{ marginLeft: 8 }}>changed</span>}<div className="small muted">{f.help}</div></td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <div className="card-body small muted" style={{ paddingTop: 8 }}>Switching a feature off hides it and stops it, without an update. Its settings are kept for when it's back on.</div>
    </Card>
  )
}

// ---------- maintenance mode ----------

export function MaintenanceCard() {
  const me = useMe()
  const refreshMe = useRefreshMe()
  const toast = useToast()
  const st = usePoll(() => api<Maintenance>('/api/maintenance'), 0)
  const [msg, setMsg] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => { if (st.data) setMsg(st.data.message || '') }, [st.data])
  const m = st.data
  if (!m) return <Card title="Maintenance mode" icon={<Construction size={16} />}><Spinner /></Card>
  const save = async (enabled: boolean) => {
    setBusy(true)
    try { const r = await api<Maintenance>('/api/maintenance', { method: 'PUT', body: { enabled, message: msg } }); st.setData(r); refreshMe(); toast('ok', enabled ? 'Maintenance mode on' : 'Maintenance mode off') } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
  }
  return (
    <Card title="Maintenance mode" icon={<Construction size={16} />}>
      <div className="stack" style={{ gap: 14 }}>
        <div className="small">While it's on, only administrators can use Pylon. Everyone else sees your message instead, on the sign-in page and on every page if they're signed in. Scheduled backups, checks and updates keep running.</div>
        {m.enabled && <Callout tone="warn">On since {dateTime(m.since)}{m.by ? `, turned on by ${m.by}` : ''}.</Callout>}
        <Field label="Message" hint="Empty for: Pylon is being looked after and will be back shortly.">
          <textarea className="input" rows={2} maxLength={500} value={msg} disabled={!me.rights.configure} onChange={(e) => setMsg(e.target.value)} placeholder="e.g. Moving backups to the new NAS, back by 3pm." />
        </Field>
        {me.rights.configure && <div className="row">
          {m.enabled
            ? <><button className="btn primary" disabled={busy} onClick={() => save(false)}>Turn off</button><button className="btn" disabled={busy} onClick={() => save(true)}>Update message</button></>
            : <button className="btn" disabled={busy} onClick={() => save(true)}><Construction size={14} />Turn on maintenance mode</button>}
        </div>}
      </div>
    </Card>
  )
}
