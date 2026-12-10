import { useState } from 'react'
import { CheckCircle2, Copy, Download, KeyRound, ShieldCheck, Smartphone, Trash2 } from 'lucide-react'
import { api } from '../api'
import { useMe } from '../App'
import { Callout, Card, Field, Modal, Spinner, dateTime, usePoll, useToast } from '../ui'

export interface TfaEntry { id: string; type: string; description?: string; created?: number; enable?: number }
export interface TfaSummary { enabled: boolean; totp: number; recovery: boolean; other: number; entries?: TfaEntry[] }

const TYPE_LABEL: Record<string, string> = { totp: 'Authenticator app', recovery: 'Recovery codes', webauthn: 'Security key', yubico: 'YubiKey OTP', u2f: 'U2F key' }

/** Settings → Two-step sign-in: set up an authenticator app and recovery codes. */
export default function TwoStepCard() {
  const toast = useToast()
  const st = usePoll(() => api<TfaSummary>('/api/me/tfa'), 0)
  const [adding, setAdding] = useState(false)
  const [codes, setCodes] = useState<string[] | null>(null)
  const [ask, setAsk] = useState<null | { title: string; body: string; confirm: string; run: (password: string) => Promise<void> }>(null)

  const newCodes = () => setAsk({
    title: st.data?.recovery ? 'Make new recovery codes?' : 'Make recovery codes',
    body: st.data?.recovery ? 'Your old codes stop working. You\'ll see the new ones once, so save them somewhere safe.' : 'Ten codes, each works once, for when you don\'t have your phone. You\'ll see them once, so save them somewhere safe.',
    confirm: 'Make codes',
    run: async (password) => { const r = await api<{ codes: string[] }>('/api/me/tfa/recovery', { body: { password } }); setCodes(r.codes); st.reload() },
  })
  const remove = (e: TfaEntry) => setAsk({
    title: `Remove ${TYPE_LABEL[e.type] || e.type}?`,
    body: e.type === 'recovery' ? 'Your recovery codes stop working.' : 'Signing in won\'t ask for this app\'s codes any more.',
    confirm: 'Remove',
    run: async (password) => { await api('/api/me/tfa/remove', { body: { id: e.id, password } }); toast('ok', 'Removed'); st.reload() },
  })

  const d = st.data
  return (
    <Card title="Two-step sign-in" icon={<ShieldCheck size={16} />}>
      <div className="stack" style={{ gap: 12 }}>
        {st.error ? <Callout tone="err">{st.error}</Callout> : !d ? <Spinner /> : <>
          {d.enabled ? (
            <div className="row small"><CheckCircle2 size={16} color="var(--ok)" />Signing in asks for a code from your authenticator app{d.recovery ? ', or one of your recovery codes' : ''}.</div>
          ) : (
            <Callout tone="warn"><b>Two-step sign-in is off.</b> Anyone with your password can sign in. Add an authenticator app (Google Authenticator, 1Password, Authy, Bitwarden…) so signing in also needs a code from your phone.</Callout>
          )}
          {d.totp > 0 && !d.recovery && <Callout tone="warn">Make recovery codes too, so you can still sign in if you lose your phone.</Callout>}
          <div className="small muted">This is your Proxmox account's two-factor authentication: the same codes work in Proxmox's own web interface.</div>
          {(d.entries || []).length > 0 && (
            <table className="table">
              <tbody>
                {(d.entries || []).map((e) => (
                  <tr key={e.id}>
                    <td style={{ width: 28 }}>{e.type === 'recovery' ? <KeyRound size={16} /> : <Smartphone size={16} />}</td>
                    <td><b>{TYPE_LABEL[e.type] || e.type}</b>{e.description && <div className="small muted">{e.description}</div>}</td>
                    <td className="small muted">{e.created ? 'Added ' + dateTime(e.created * 1000) : ''}</td>
                    <td className="actions">
                      {(e.type === 'totp' || e.type === 'recovery') && <button className="btn sm ghost icon danger" title="Remove" aria-label="Remove" onClick={() => remove(e)}><Trash2 size={14} /></button>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          <div className="row wrap">
            <button className={`btn ${d.totp === 0 ? 'primary' : ''}`} onClick={() => setAdding(true)}><Smartphone size={15} />{d.totp === 0 ? 'Set up an authenticator app' : 'Add another app'}</button>
            {d.totp > 0 && <button className={`btn ${d.recovery ? '' : 'primary'}`} onClick={newCodes}><KeyRound size={15} />{d.recovery ? 'New recovery codes' : 'Make recovery codes'}</button>}
          </div>
        </>}
      </div>
      {adding && <AddApp onClose={() => setAdding(false)} onDone={() => { setAdding(false); st.reload(); if (!st.data?.recovery) newCodes() }} />}
      {codes && <RecoveryCodes codes={codes} onClose={() => setCodes(null)} />}
      {ask && <PasswordConfirm {...ask} onClose={() => setAsk(null)} />}
    </Card>
  )
}

function AddApp({ onClose, onDone }: { onClose: () => void; onDone: () => void }) {
  const toast = useToast()
  const n = usePoll(() => api<{ secret: string; uri: string; qr: string }>('/api/me/tfa/totp/new', { method: 'POST' }), 0)
  const [code, setCode] = useState('')
  const [password, setPassword] = useState('')
  const [desc, setDesc] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const save = async () => {
    setBusy(true); setErr('')
    try {
      await api('/api/me/tfa/totp', { body: { secret: n.data?.secret, code, password, description: desc } })
      toast('ok', 'Authenticator app added')
      onDone()
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  return (
    <Modal title="Set up an authenticator app" onClose={onClose} footer={
      <><button className="btn" onClick={onClose}>Cancel</button><button className="btn primary" onClick={save} disabled={busy || code.replace(/\s/g, '').length !== 6 || !password}>{busy && <Spinner />}Turn on</button></>
    }>
      {!n.data ? <Spinner /> : <div className="stack" style={{ gap: 12 }}>
        <ol className="small" style={{ margin: 0, paddingLeft: 20, lineHeight: 1.7 }}>
          <li>In your authenticator app, add an account and scan this code.</li>
          <li>Type the 6-digit code it shows, and your password to confirm.</li>
        </ol>
        <div style={{ display: 'flex', justifyContent: 'center' }}>
          <img alt="QR code for your authenticator app" width={200} height={200} style={{ borderRadius: 8 }} src={'data:image/svg+xml;utf8,' + encodeURIComponent(n.data.qr)} />
        </div>
        <details>
          <summary className="small" style={{ cursor: 'pointer' }}>Can't scan it? Type this key instead</summary>
          <div className="row" style={{ marginTop: 6 }}>
            <code className="mono" style={{ wordBreak: 'break-all' }}>{n.data.secret.replace(/(.{4})/g, '$1 ').trim()}</code>
            <button className="btn sm ghost icon" title="Copy" aria-label="Copy key" onClick={() => { navigator.clipboard?.writeText(n.data!.secret); toast('ok', 'Copied') }}><Copy size={14} /></button>
          </div>
        </details>
        {err && <Callout tone="err">{err}</Callout>}
        <div className="form-grid">
          <Field label="Code from the app"><input className="input mono" value={code} onChange={(e) => setCode(e.target.value)} inputMode="numeric" autoComplete="one-time-code" placeholder="123456" autoFocus /></Field>
          <Field label="Your password"><input className="input" type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="current-password" /></Field>
          <Field full label="Name" hint="Optional, to tell your apps apart"><input className="input" value={desc} onChange={(e) => setDesc(e.target.value)} placeholder="Phone" /></Field>
        </div>
      </div>}
    </Modal>
  )
}

function RecoveryCodes({ codes, onClose }: { codes: string[]; onClose: () => void }) {
  const me = useMe()
  const toast = useToast()
  const text = `Pylon (${me.node}) recovery codes for ${me.user}\nEach works once. Made ${new Date().toLocaleString()}.\n\n` + codes.join('\n') + '\n'
  const download = () => {
    const a = document.createElement('a')
    a.href = URL.createObjectURL(new Blob([text], { type: 'text/plain' }))
    a.download = `pylon-recovery-codes-${me.user.replace(/[^A-Za-z0-9._-]/g, '_')}.txt`
    a.click()
    setTimeout(() => URL.revokeObjectURL(a.href), 1000)
  }
  return (
    <Modal title="Your recovery codes" onClose={onClose} footer={
      <>
        <button className="btn" onClick={() => { navigator.clipboard?.writeText(text); toast('ok', 'Copied') }}><Copy size={15} />Copy</button>
        <button className="btn" onClick={download}><Download size={15} />Download</button>
        <button className="btn primary" onClick={onClose}>I've saved them</button>
      </>
    }>
      <div className="stack" style={{ gap: 12 }}>
        <Callout tone="warn">You won't see these again. Keep them somewhere safe, like a password manager. Each code works once, in place of a code from your app.</Callout>
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: '6px 16px' }} className="mono">
          {codes.map((c) => <div key={c}>{c}</div>)}
        </div>
      </div>
    </Modal>
  )
}

function PasswordConfirm({ title, body, confirm, run, onClose }: { title: string; body: string; confirm: string; run: (password: string) => Promise<void>; onClose: () => void }) {
  const [password, setPassword] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const go = async () => {
    setBusy(true); setErr('')
    try { await run(password); onClose() } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  return (
    <Modal title={title} onClose={onClose} footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn primary" onClick={go} disabled={busy || !password}>{busy && <Spinner />}{confirm}</button></>}>
      <div className="stack" style={{ gap: 12 }}>
        <div className="small">{body}</div>
        {err && <Callout tone="err">{err}</Callout>}
        <Field label="Your password"><input className="input" type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="current-password" autoFocus onKeyDown={(e) => { if (e.key === 'Enter' && password) go() }} /></Field>
      </div>
    </Modal>
  )
}
