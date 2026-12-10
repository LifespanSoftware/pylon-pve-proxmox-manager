import { FormEvent, useEffect, useState } from 'react'
import { CheckCircle2, UserPlus, Zap } from 'lucide-react'
import { api } from '../api'
import { Callout, Field, Spinner } from '../ui'

/** The page an invite link opens: choose a password, then sign in. No sign-in needed. */
export default function Invite({ token }: { token: string }) {
  const [info, setInfo] = useState<{ username: string; email: string; role: string; by: string; expires: string } | null>(null)
  const [err, setErr] = useState('')
  const [pw, setPw] = useState('')
  const [pw2, setPw2] = useState('')
  const [busy, setBusy] = useState(false)
  const [done, setDone] = useState('')
  useEffect(() => {
    api<typeof info>('/api/invite/' + encodeURIComponent(token)).then(setInfo).catch((e) => setErr(e.message))
  }, [token])

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (pw !== pw2) { setErr("The two passwords don't match."); return }
    setBusy(true)
    setErr('')
    try {
      const r = await api<{ username: string }>('/api/invite/' + encodeURIComponent(token), { body: { password: pw } })
      setDone(r.username)
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }

  return (
    <div className="login-wrap">
      <div className="login-art">
        <div className="brand" style={{ padding: 0 }}>
          <div className="brand-mark"><Zap size={17} color="#fff" /></div>
          <div>Pylon<small>for Proxmox VE</small></div>
        </div>
        <div className="stack" style={{ gap: 24 }}>
          <h1>You're invited.</h1>
          <p>Choose a password to finish setting up your account. You sign in to Pylon with it, and to Proxmox VE's own interface too.</p>
        </div>
        <div />
      </div>
      <div className="login-panel">
        {done ? (
          <div className="login-box">
            <CheckCircle2 size={28} color="var(--ok)" />
            <h1>All set</h1>
            <p className="muted" style={{ margin: 0 }}>Sign in as <b>{done}</b> with the realm <b>Proxmox VE (pve)</b>.</p>
            <a className="btn primary" style={{ height: 40, justifyContent: 'center' }} href="#/">Go to sign in</a>
          </div>
        ) : (
          <form className="login-box" onSubmit={submit}>
            <div>
              <h1><UserPlus size={20} style={{ verticalAlign: -3 }} /> Set your password</h1>
              {info && <p className="muted" style={{ margin: '6px 0 0' }}>For <b>{info.username}</b> ({info.email}), invited by {info.by} as <b>{info.role}</b>.</p>}
            </div>
            {err && <Callout tone="err">{err}</Callout>}
            {!info && !err && <Spinner />}
            {info && <>
              <Field label="Password" hint="At least 8 characters.">
                <input className="input" type="password" value={pw} onChange={(e) => setPw(e.target.value)} autoComplete="new-password" autoFocus />
              </Field>
              <Field label="The same password again">
                <input className="input" type="password" value={pw2} onChange={(e) => setPw2(e.target.value)} autoComplete="new-password" />
              </Field>
              <input type="text" name="username" autoComplete="username" value={info.username} readOnly hidden />
              <button className="btn primary" style={{ height: 40 }} disabled={busy || pw.length < 8 || !pw2}>{busy && <Spinner />}Set password</button>
            </>}
            <a className="small" href="#/">Back to sign in</a>
          </form>
        )}
      </div>
    </div>
  )
}
