import { useEffect, useState } from 'react'
import { Save } from 'lucide-react'
import { api, Settings as S } from '../api'
import { useMe } from '../App'
import { Callout, Card, Field, Spinner, useToast, usePoll } from '../ui'

export default function Settings() {
  const me = useMe()
  const toast = useToast()
  const st = usePoll(() => api<S>('/api/settings'), 0)
  const [f, setF] = useState<S | null>(null)
  const [busy, setBusy] = useState(false)
  useEffect(() => { if (st.data) setF({ ...st.data, apiToken: '' }) }, [st.data])
  if (!f) return <Spinner />
  const set = (p: Partial<S>) => setF({ ...f, ...p })

  return (
    <div className="stack" style={{ maxWidth: 820 }}>
      <div className="page-head"><div><h1>Settings</h1><p>Pylon {me.version} on {me.node}</p></div></div>
      {!f.hasApiToken && (
        <Callout tone="warn">
          <b>Scheduled backups need an API token.</b> Scheduled jobs run with nobody logged in. In Proxmox go to Datacenter → Permissions → API Tokens,
          create <code>root@pam!pylon</code> (or a user with VM.Backup, VM.Audit, Datastore.AllocateSpace and VM.Allocate for restores), then paste it below.
        </Callout>
      )}
      <Card title="Proxmox connection">
        <div className="form-grid">
          <Field label="API URL" hint="Set at startup in config.json"><input className="input mono" value={f.pveUrl} disabled /></Field>
          <Field label="This node" hint="Backups run for guests on this node"><input className="input mono" value={f.node} onChange={(e) => set({ node: e.target.value })} /></Field>
          <Field full label="API token for scheduled jobs" hint={f.hasApiToken ? `Saved: ${f.apiTokenId}=••••. Paste a new one to replace it.` : 'Format: user@realm!tokenid=uuid-secret'}>
            <input className="input mono" type="password" value={f.apiToken || ''} onChange={(e) => set({ apiToken: e.target.value })} placeholder={f.hasApiToken ? '••••••••' : 'root@pam!pylon=xxxxxxxx-xxxx-…'} autoComplete="off" />
          </Field>
        </div>
      </Card>
      <Card title="Restore staging fallback">
        <p className="small muted" style={{ marginTop: 0 }}>Restores download the archive into a storage on this node that accepts backups, which Pylon finds through the Proxmox API. These settings are used only if it can't ask.</p>
        <div className="form-grid">
          <Field label="Dump directory" hint="Restores download here temporarily"><input className="input mono" value={f.dumpDir} onChange={(e) => set({ dumpDir: e.target.value })} /></Field>
          <Field label="PVE storage ID for that directory" hint="Usually “local” for /var/lib/vz/dump"><input className="input mono" value={f.dumpStorage} onChange={(e) => set({ dumpStorage: e.target.value })} /></Field>
        </div>
      </Card>
      {me.admin && (
        <div className="row">
          <div className="spacer" />
          <button className="btn primary" disabled={busy} onClick={async () => {
            setBusy(true)
            try { await api('/api/settings', { method: 'PUT', body: f }); toast('ok', 'Settings saved'); st.reload() } catch (e: any) { toast('err', e.message) } finally { setBusy(false) }
          }}>{busy ? <Spinner /> : <Save size={15} />}Save settings</button>
        </div>
      )}
    </div>
  )
}
