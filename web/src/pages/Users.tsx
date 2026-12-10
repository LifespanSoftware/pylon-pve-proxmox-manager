import { useState } from 'react'
import { KeyRound, Mail, Pencil, Plus, Save, ShieldAlert, ShieldCheck, ShieldOff, Trash2, UserPlus, Users as UsersIcon } from 'lucide-react'
import { api, featureOn, Invite, PylonRole, UserAccount } from '../api'
import { useMe } from '../App'
import type { TfaSummary } from './TwoStep'
import { ago, Callout, Card, Confirm, dateTime, Empty, Field, Modal, Spinner, usePoll, useToast } from '../ui'

const ROLE_TONE: Record<string, string> = { admin: 'accent', operator: 'ok', viewer: '', custom: 'warn', none: 'warn' }

function roleLabel(u: UserAccount, roles: PylonRole[]) {
  if (u.role === 'custom') return `Custom (${(u.other || []).join(', ')})`
  if (u.role === 'none') return 'No access'
  return roles.find((r) => r.id === u.role)?.label || u.role
}

const fullName = (u: UserAccount) => [u.firstname, u.lastname].filter(Boolean).join(' ')

export default function Users() {
  const me = useMe()
  const toast = useToast()
  const res = usePoll(() => api<{ users: UserAccount[]; roles: PylonRole[] }>('/api/users'), 0)
  const [adding, setAdding] = useState(false)
  const [edit, setEdit] = useState<UserAccount | null>(null)
  const [pw, setPw] = useState<UserAccount | null>(null)
  const [del, setDel] = useState<UserAccount | null>(null)
  const [resetTfa, setResetTfa] = useState<UserAccount | null>(null)
  const [inviting, setInviting] = useState(false)
  const invitesOn = featureOn(me, 'invites')
  const inv = usePoll(() => invitesOn ? api<{ invites: Invite[]; emailReady: boolean }>('/api/invites') : Promise.resolve({ invites: [] as Invite[], emailReady: false }), 0, [invitesOn])
  const waiting = (inv.data?.invites || []).filter((i) => i.status === 'waiting')
  const tfa = usePoll(() => api<Record<string, TfaSummary>>('/api/users/tfa').catch(() => ({} as Record<string, TfaSummary>)), 0)
  const users = res.data?.users || []
  const roles = res.data?.roles || []
  const otherAdmins = users.filter((u) => !u.isRoot && u.role === 'admin' && u.enabled)

  return (
    <div className="stack">
      <div className="page-head">
        <div><h1>Users</h1><p>Proxmox accounts that can sign in to Pylon, and what each may do.</p></div>
        <div className="row">
          {invitesOn && <button className="btn" onClick={() => setInviting(true)}><Mail size={15} />Invite by email</button>}
          <button className="btn primary" onClick={() => setAdding(true)}><UserPlus size={15} />Add user</button>
        </div>
      </div>
      {res.error && <Callout tone="err">{res.error}</Callout>}
      {res.data && otherAdmins.length === 0 && (
        <Callout tone="warn">
          <b>Add an Administrator account for yourself.</b> root@pam can't sign in when Pylon is opened by a domain name
          (for example through a tunnel), only on {me.node}'s IP address or its own name. A named account can have two-factor
          sign-in and can be disabled without touching root.
        </Callout>
      )}
      <Card flush>
        {!res.data ? <div className="card-body"><Spinner /></div> : users.length === 0 ? (
          <Empty icon={<UsersIcon size={20} />} title="No users" />
        ) : (
          <div style={{ overflowX: 'auto' }}>
            <table className="table">
              <thead><tr><th>User</th><th>Role</th><th>Status</th><th>Two-step</th><th /></tr></thead>
              <tbody>
                {users.map((u) => (
                  <tr key={u.userid}>
                    <td>
                      <div className="row" style={{ gap: 8 }}>
                        <div className="avatar" style={{ width: 28, height: 28, fontSize: 12 }}>{u.userid.slice(0, 1).toUpperCase()}</div>
                        <div style={{ minWidth: 0 }}>
                          <div><b>{u.userid}</b>{u.isYou && <span className="badge" style={{ marginLeft: 6 }}>you</span>}</div>
                          <div className="small muted ellipsis" style={{ maxWidth: 320 }}>{[fullName(u), u.email, u.comment].filter(Boolean).join(' · ') || '—'}</div>
                        </div>
                      </div>
                    </td>
                    <td><span className={`badge ${ROLE_TONE[u.role] || ''}`}>{roleLabel(u, roles)}</span></td>
                    <td className="small">
                      {!u.enabled ? <span className="badge err">disabled</span>
                        : u.expire && u.expire * 1000 < Date.now() ? <span className="badge err">expired</span>
                        : u.isRoot ? <span className="row muted" style={{ gap: 4 }}><ShieldAlert size={13} />Local addresses only</span>
                        : <span className="muted">Active</span>}
                    </td>
                    <td className="small">
                      {!tfa.data ? null : tfa.data[u.userid]?.enabled
                        ? <span className="row" style={{ gap: 4 }}><ShieldCheck size={13} color="var(--ok)" />{tfa.data[u.userid].totp > 0 ? 'App' : 'On'}{tfa.data[u.userid].recovery ? ' + codes' : ''}</span>
                        : <span className="muted">Off</span>}
                    </td>
                    <td className="actions">
                      {tfa.data?.[u.userid]?.enabled && !u.isYou && <button className="btn sm ghost icon" title="Reset two-step sign-in" aria-label={`Reset two-step sign-in for ${u.userid}`} onClick={() => setResetTfa(u)}><ShieldOff size={14} /></button>}
                      {!u.isRoot && <button className="btn sm ghost icon" title="Edit" aria-label={`Edit ${u.userid}`} onClick={() => setEdit(u)}><Pencil size={14} /></button>}
                      {u.realm === 'pve' && <button className="btn sm ghost icon" title="Set password" aria-label={`Set password for ${u.userid}`} onClick={() => setPw(u)}><KeyRound size={14} /></button>}
                      {!u.isRoot && !u.isYou && <button className="btn sm ghost icon danger" title="Remove" aria-label={`Remove ${u.userid}`} onClick={() => setDel(u)}><Trash2 size={14} /></button>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {waiting.length > 0 && (
        <Card title="Waiting for an answer" icon={<Mail size={16} />} flush>
          <table className="table">
            <thead><tr><th>User</th><th>Email</th><th>Role</th><th>Sent</th><th>Link works until</th><th /></tr></thead>
            <tbody>
              {waiting.map((i) => (
                <tr key={i.id}>
                  <td><b>{i.userid}</b></td>
                  <td className="small">{i.email}</td>
                  <td className="small">{roles.find((r) => r.id === i.role)?.label || i.role}</td>
                  <td className="small muted" title={dateTime(i.created)}>{ago(i.created)} by {i.by}</td>
                  <td className="small muted">{dateTime(i.expires)}</td>
                  <td className="actions"><button className="btn sm ghost" onClick={async () => {
                    try { await api('/api/invites/' + i.id, { method: 'DELETE' }); toast('ok', `Invite to ${i.email} cancelled`); inv.reload(); res.reload() } catch (e: any) { toast('err', e.message) }
                  }}>Cancel invite</button></td>
                </tr>
              ))}
            </tbody>
          </table>
        </Card>
      )}
      <div className="small muted">
        New accounts are in the <b>Proxmox VE (pve)</b> realm: choose that realm when signing in. Each person sets up two-step
        sign-in (an authenticator app and recovery codes) in Pylon under <b>Settings</b>; it's their Proxmox two-factor
        authentication, so it works in Proxmox's own interface too. Roles are Proxmox permissions on <code>/</code>; other
        permissions you set in Proxmox are kept.
      </div>

      {inviting && <InviteModal roles={roles} emailReady={!!inv.data?.emailReady} onClose={() => setInviting(false)} onSent={() => { setInviting(false); inv.reload(); res.reload() }} />}
      {adding && <UserModal roles={roles} onClose={() => setAdding(false)} onSaved={() => { setAdding(false); res.reload() }} />}
      {edit && <UserModal user={edit} roles={roles} onClose={() => setEdit(null)} onSaved={() => { setEdit(null); res.reload() }} />}
      {pw && <PasswordModal user={pw} self={pw.isYou} onClose={() => setPw(null)} />}
      {resetTfa && <ResetTfaModal user={resetTfa} onClose={() => setResetTfa(null)} onDone={() => { setResetTfa(null); tfa.reload() }} />}
      {del && (
        <Confirm title={`Remove ${del.userid}?`} danger confirm="Remove user" onClose={() => setDel(null)}
          body={<>The account is deleted from Proxmox, with its permissions and API tokens, and signed out of Pylon. Its entries in the audit log stay.</>}
          onConfirm={async () => {
            try { await api(`/api/users/${encodeURIComponent(del.userid)}`, { method: 'DELETE' }); toast('ok', `${del.userid} removed`); res.reload() } catch (e: any) { toast('err', e.message) }
          }} />
      )}
    </div>
  )
}

function InviteModal({ roles, emailReady, onClose, onSent }: { roles: PylonRole[]; emailReady: boolean; onClose: () => void; onSent: () => void }) {
  const toast = useToast()
  const [f, setF] = useState({ username: '', email: '', role: 'viewer', firstname: '', lastname: '' })
  const [busy, setBusy] = useState(false)
  const set = (p: Partial<typeof f>) => setF({ ...f, ...p })
  const send = async () => {
    setBusy(true)
    try { await api('/api/invites', { body: f }); toast('ok', `Invite sent to ${f.email}`); onSent() } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
  }
  return (
    <Modal title="Invite by email" onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn primary" disabled={busy || !emailReady || !f.username || !f.email} onClick={send}>{busy ? <Spinner /> : <Mail size={14} />}Send invite</button></>}>
      <div className="stack" style={{ gap: 14 }}>
        {!emailReady && <Callout tone="warn">Set up email first, in <a href="#/settings/alerts">Settings → Email &amp; alerts</a>.</Callout>}
        <div className="small">Pylon creates the account now and emails a link. The person chooses their own password with it; the link works for 7 days and only once. Until then the account can't be used.</div>
        <div className="form-grid">
          <Field label="User name" hint="They sign in as this, in the pve realm"><input className="input" value={f.username} onChange={(e) => set({ username: e.target.value.trim() })} autoFocus spellCheck={false} /></Field>
          <Field label="Email"><input className="input" type="email" value={f.email} onChange={(e) => set({ email: e.target.value.trim() })} /></Field>
          <Field label="First name"><input className="input" value={f.firstname} onChange={(e) => set({ firstname: e.target.value })} /></Field>
          <Field label="Last name"><input className="input" value={f.lastname} onChange={(e) => set({ lastname: e.target.value })} /></Field>
        </div>
        <Field label="Role"><RolePicker roles={roles} value={f.role} onChange={(role) => set({ role })} /></Field>
      </div>
    </Modal>
  )
}

function RolePicker({ roles, value, onChange, disabled }: { roles: PylonRole[]; value: string; onChange: (v: string) => void; disabled?: boolean }) {
  return (
    <div className="stack" style={{ gap: 6 }} role="radiogroup" aria-label="Role">
      {roles.map((r) => (
        <label key={r.id} className="check" style={{ alignItems: 'flex-start', opacity: disabled ? 0.6 : 1 }}>
          <input type="radio" name="role" checked={value === r.id} disabled={disabled} onChange={() => onChange(r.id)} style={{ marginTop: 3 }} />
          <span><b>{r.label}</b><span className="small muted" style={{ display: 'block' }}>{r.help}</span></span>
        </label>
      ))}
    </div>
  )
}

function UserModal({ user, roles, onClose, onSaved }: { user?: UserAccount; roles: PylonRole[]; onClose: () => void; onSaved: () => void }) {
  const toast = useToast()
  const editing = !!user
  const [f, setF] = useState({
    username: '', password: '', password2: '',
    role: user && ['admin', 'operator', 'viewer'].includes(user.role) ? user.role : editing ? '' : 'operator',
    firstname: user?.firstname || '', lastname: user?.lastname || '', email: user?.email || '', comment: user?.comment || '',
    enabled: user ? user.enabled : true,
  })
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const set = (p: Partial<typeof f>) => setF({ ...f, ...p })
  const mismatch = !editing && f.password2 !== '' && f.password !== f.password2

  const save = async () => {
    setErr('')
    if (!editing && f.password !== f.password2) { setErr("The passwords don't match"); return }
    setBusy(true)
    try {
      const body = { role: f.role, firstname: f.firstname, lastname: f.lastname, email: f.email, comment: f.comment }
      if (editing) {
        await api(`/api/users/${encodeURIComponent(user!.userid)}`, { method: 'PUT', body: { ...body, enabled: f.enabled } })
        toast('ok', `${user!.userid} saved`)
      } else {
        const r = await api<{ userid: string }>('/api/users', { body: { ...body, username: f.username, password: f.password } })
        toast('ok', `${r.userid} added`)
      }
      onSaved()
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }

  return (
    <Modal title={editing ? `Edit ${user!.userid}` : 'Add user'} onClose={onClose} footer={
      <>
        {editing && !user!.isYou && <label className="check" style={{ marginRight: 'auto' }}><input type="checkbox" checked={f.enabled} onChange={(e) => set({ enabled: e.target.checked })} />Can sign in</label>}
        <button className="btn" onClick={onClose}>Cancel</button>
        <button className="btn primary" disabled={busy || (!editing && (!f.username || f.password.length < 8 || mismatch)) || !f.role} onClick={save}>{busy ? <Spinner /> : editing ? <Save size={15} /> : <Plus size={15} />}{editing ? 'Save' : 'Add user'}</button>
      </>
    }>
      <div className="stack" style={{ gap: 14 }}>
        {err && <Callout tone="err">{err}</Callout>}
        {!editing && (
          <div className="form-grid">
            <Field label="User name" hint={f.username ? <>Signs in as <code>{f.username.replace(/@pve$/, '')}@pve</code></> : 'Letters, numbers, . _ -'}>
              <input className="input" value={f.username} onChange={(e) => set({ username: e.target.value.trim() })} autoComplete="off" spellCheck={false} autoFocus />
            </Field>
            <div />
            <Field label="Password" hint="At least 8 characters">
              <input className="input" type="password" value={f.password} onChange={(e) => set({ password: e.target.value })} autoComplete="new-password" />
            </Field>
            <Field label="Password again" hint={mismatch ? <span style={{ color: 'var(--err)' }}>Doesn't match</span> : undefined}>
              <input className="input" type="password" value={f.password2} onChange={(e) => set({ password2: e.target.value })} autoComplete="new-password" />
            </Field>
          </div>
        )}
        <Field label="Role" full>
          {user?.isYou && <div className="small muted" style={{ marginBottom: 6 }}>You can't change your own role.</div>}
          {editing && user!.role === 'custom' && <div className="small muted" style={{ marginBottom: 6 }}>Has Proxmox roles {(user!.other || []).join(', ')}. Choosing a role here adds it; those stay.</div>}
          <RolePicker roles={roles} value={f.role} onChange={(role) => set({ role })} disabled={user?.isYou} />
        </Field>
        <div className="form-grid">
          <Field label="First name"><input className="input" value={f.firstname} onChange={(e) => set({ firstname: e.target.value })} /></Field>
          <Field label="Last name"><input className="input" value={f.lastname} onChange={(e) => set({ lastname: e.target.value })} /></Field>
          <Field label="Email" hint="Proxmox sends notifications here"><input className="input" type="email" value={f.email} onChange={(e) => set({ email: e.target.value })} /></Field>
          <Field label="Comment"><input className="input" value={f.comment} onChange={(e) => set({ comment: e.target.value })} /></Field>
        </div>
      </div>
    </Modal>
  )
}

function PasswordModal({ user, self, onClose }: { user: UserAccount; self: boolean; onClose: () => void }) {
  const toast = useToast()
  const [pw, setPw] = useState('')
  const [pw2, setPw2] = useState('')
  const [mine, setMine] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  return (
    <Modal title={`Set password for ${user.userid}`} onClose={onClose} footer={
      <>
        <button className="btn" onClick={onClose}>Cancel</button>
        <button className="btn primary" disabled={busy || pw.length < 8 || pw !== pw2 || !mine} onClick={async () => {
          setBusy(true); setErr('')
          try {
            await api(`/api/users/${encodeURIComponent(user.userid)}/password`, { body: { password: pw, confirmPassword: mine } })
            toast('ok', self ? 'Your password was changed' : `Password set; ${user.userid} was signed out`)
            onClose()
          } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
        }}>{busy ? <Spinner /> : <KeyRound size={15} />}Set password</button>
      </>
    }>
      <div className="stack" style={{ gap: 14 }}>
        {err && <Callout tone="err">{err}</Callout>}
        <div className="form-grid">
          <Field label="New password" hint="At least 8 characters"><input className="input" type="password" value={pw} onChange={(e) => setPw(e.target.value)} autoComplete="new-password" autoFocus /></Field>
          <Field label="New password again" hint={pw2 && pw !== pw2 ? <span style={{ color: 'var(--err)' }}>Doesn't match</span> : undefined}><input className="input" type="password" value={pw2} onChange={(e) => setPw2(e.target.value)} autoComplete="new-password" /></Field>
          <Field label={self ? 'Current password' : 'Your password'} hint="Proxmox asks for it to confirm the change" full><input className="input" type="password" value={mine} onChange={(e) => setMine(e.target.value)} autoComplete="current-password" /></Field>
        </div>
      </div>
    </Modal>
  )
}

function ResetTfaModal({ user, onClose, onDone }: { user: UserAccount; onClose: () => void; onDone: () => void }) {
  const toast = useToast()
  const [mine, setMine] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const go = async () => {
    setBusy(true); setErr('')
    try {
      const r = await api<{ removed: number }>(`/api/users/${encodeURIComponent(user.userid)}/tfa/reset`, { body: { confirmPassword: mine } })
      toast('ok', `Two-step sign-in reset for ${user.userid} (${r.removed} removed)`)
      onDone()
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  return (
    <Modal title={`Reset two-step sign-in for ${user.userid}?`} onClose={onClose} footer={
      <><button className="btn" onClick={onClose}>Cancel</button><button className="btn danger solid" onClick={go} disabled={busy || !mine}>{busy ? <Spinner /> : <ShieldOff size={15} />}Reset</button></>
    }>
      <div className="stack" style={{ gap: 12 }}>
        <div className="small">Removes their authenticator apps, recovery codes and any security keys, so they can sign in with just their password and set it up again under <b>Settings</b>. Use this when they've lost their phone and their codes. It's in the audit log.</div>
        {err && <Callout tone="err">{err}</Callout>}
        <Field label="Your own password"><input className="input" type="password" value={mine} onChange={(e) => setMine(e.target.value)} autoComplete="current-password" autoFocus /></Field>
      </div>
    </Modal>
  )
}
