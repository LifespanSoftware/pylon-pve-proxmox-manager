import { FormEvent, useState } from 'react'
import { CloudUpload, KeyRound, Lock, ShieldCheck, Zap } from 'lucide-react'
import { api, ApiError } from '../api'
import { Callout, Field, Spinner } from '../ui'

export default function Login({ onLogin }: { onLogin: () => void }) {
  const [username, setUsername] = useState('root')
  const [password, setPassword] = useState('')
  const [realm, setRealm] = useState('pam')
  const [otp, setOtp] = useState('')
  const [needOtp, setNeedOtp] = useState(false)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setErr('')
    try {
      await api('/api/login', { body: { username, password, realm, otp } })
      onLogin()
    } catch (e) {
      if (e instanceof ApiError && e.body?.needOTP) setNeedOtp(true)
      else setErr(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="login-wrap">
      <div className="login-art">
        <div className="brand" style={{ padding: 0 }}>
          <div className="brand-mark"><Zap size={17} color="#fff" /></div>
          <div>Pylon<small>for Proxmox VE</small></div>
        </div>
        <div className="stack" style={{ gap: 24 }}>
          <h1>Your Proxmox cluster, with off-site backups built in.</h1>
          <p>A fast, modern console for your nodes, VMs and containers. It streams vzdump backups straight to any S3-compatible bucket.</p>
          <div className="login-feats">
            <div><CloudUpload size={18} /><span><b>Streams to S3.</b> AWS, Cloudflare R2, Backblaze B2, Wasabi, MinIO. No local staging disk needed.</span></div>
            <div><Lock size={18} /><span><b>Encrypted on the host.</b> age encryption before upload, so your bucket only ever holds ciphertext.</span></div>
            <div><ShieldCheck size={18} /><span><b>Retention like PBS.</b> Keep last, daily, weekly, monthly and yearly backups, pruned automatically.</span></div>
          </div>
        </div>
        <div className="small" style={{ color: '#6f7594' }}>Signs in with your Proxmox VE account. Pylon never stores your password.</div>
      </div>
      <div className="login-panel">
        <form className="login-box" onSubmit={submit}>
          <div>
            <h1>Sign in</h1>
            <p className="muted" style={{ margin: '6px 0 0' }}>Use your Proxmox VE credentials.</p>
          </div>
          {err && <Callout tone="err">{err}</Callout>}
          <Field label="Username">
            <input className="input" value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="username" autoFocus />
          </Field>
          <Field label="Password">
            <input className="input" type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="current-password" />
          </Field>
          <Field label="Realm">
            <select className="select input" value={realm} onChange={(e) => setRealm(e.target.value)}>
              <option value="pam">Linux PAM (pam)</option>
              <option value="pve">Proxmox VE (pve)</option>
            </select>
          </Field>
          {needOtp && (
            <Field label="Two-factor code" hint="Your account has TOTP enabled.">
              <div className="search">
                <KeyRound size={15} />
                <input className="input" style={{ width: '100%' }} value={otp} onChange={(e) => setOtp(e.target.value)} inputMode="numeric" autoFocus />
              </div>
            </Field>
          )}
          <button className="btn primary" style={{ height: 40 }} disabled={busy || !password}>{busy && <Spinner />}Sign in</button>
        </form>
      </div>
    </div>
  )
}
