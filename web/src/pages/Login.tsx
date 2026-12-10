import { FormEvent, useEffect, useState } from 'react'
import { CloudUpload, KeyRound, Lock, ShieldCheck, Zap } from 'lucide-react'
import { api, ApiError } from '../api'
import { Callout, Field, Spinner } from '../ui'

export default function Login({ onLogin }: { onLogin: () => void }) {
  const [username, setUsername] = useState('root')
  const [password, setPassword] = useState('')
  const [realm, setRealm] = useState('pam')
  const [rootBlocked, setRootBlocked] = useState(false)
  const [host, setHost] = useState('')
  const [maintenance, setMaintenance] = useState('')
  useEffect(() => {
    api<{ rootBlocked: boolean; host: string; maintenance?: { message: string } }>('/api/login-info').then((i) => {
      if (i.maintenance) setMaintenance(i.maintenance.message)
      if (!i.rootBlocked) return
      setRootBlocked(true)
      setHost(i.host)
      setUsername((u) => (u === 'root' ? '' : u))
      setRealm('pve')
    }).catch(() => {})
  }, [])
  const typedRoot = rootBlocked && (username === 'root' ? realm === 'pam' : username.toLowerCase() === 'root@pam')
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
      else if (e instanceof ApiError && e.body?.maintenance) { setMaintenance(e.message); setErr('') }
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
          {maintenance && <Callout tone="warn"><b>Pylon is in maintenance mode.</b> {maintenance} Only administrators can sign in until it's over.</Callout>}
          {err && <Callout tone="err">{err}</Callout>}
          {rootBlocked && !err && <Callout tone="info">Sign in with your own account. <b>root@pam</b> can't sign in on {host || location.hostname}; it works on the node's IP address.</Callout>}
          <Field label="Username" hint={typedRoot ? <span style={{ color: 'var(--err)' }}>root@pam can't sign in on this address</span> : undefined}>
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
            <Field label="Code from your authenticator app" hint="Or one of your recovery codes, if you don't have your phone.">
              <div className="search">
                <KeyRound size={15} />
                <input className="input" style={{ width: '100%' }} value={otp} onChange={(e) => setOtp(e.target.value)} autoComplete="one-time-code" spellCheck={false} autoFocus />
              </div>
            </Field>
          )}
          <button className="btn primary" style={{ height: 40 }} disabled={busy || !password || typedRoot}>{busy && <Spinner />}Sign in</button>
        </form>
      </div>
    </div>
  )
}
