import { useEffect, useState } from 'react'
import { BellRing, BookOpen, CheckCircle2, CircleMinus, Globe, Shield, SlidersHorizontal, ToggleLeft } from 'lucide-react'
import { Save } from 'lucide-react'
import { api, Settings as S } from '../api'
import { useMe } from '../App'
import { Callout, Card, Field, Spinner, useToast, usePoll } from '../ui'
import TwoStepCard from './TwoStep'
import { AlertsCard, AllSessionsCard, DevicesCard, EmailCard, FeaturesCard, KnowledgeBankCard, MaintenanceCard } from './AdminCards'

const TABS = [
  { id: 'general', label: 'General', icon: SlidersHorizontal },
  { id: 'security', label: 'Sign-in & devices', icon: Shield },
  { id: 'alerts', label: 'Email & alerts', icon: BellRing, right: 'configure' },
  { id: 'features', label: 'Features & maintenance', icon: ToggleLeft },
  { id: 'knowledge', label: 'Knowledge Bank', icon: BookOpen, right: 'configure' },
] as const

export default function Settings({ tab, go }: { tab: string; go: (to: string) => void }) {
  const me = useMe()
  const tabs = TABS.filter((t) => !('right' in t) || me.rights[t.right])
  const cur = tabs.some((t) => t.id === tab) ? tab : 'general'
  return (
    <div className="stack" style={{ maxWidth: 900 }}>
      <div className="page-head"><div><h1>Settings</h1><p>Pylon {me.version} on {me.node}</p></div></div>
      <div className="tabs" role="tablist">
        {tabs.map((t) => (
          <button key={t.id} role="tab" aria-selected={cur === t.id} className={cur === t.id ? 'on' : ''} onClick={() => go('settings/' + t.id)}>
            <t.icon size={15} />{t.label}
          </button>
        ))}
      </div>
      {cur === 'security' ? <><TwoStepCard /><DevicesCard />{me.rights.users && <AllSessionsCard />}</>
        : cur === 'alerts' ? <><AlertsCard /><EmailCard /></>
        : cur === 'features' ? <><MaintenanceCard /><FeaturesCard /></>
        : cur === 'knowledge' ? <KnowledgeBankCard />
        : <General />}
    </div>
  )
}

function General() {
  const me = useMe()
  const toast = useToast()
  const st = usePoll(() => api<S>('/api/settings'), 0)
  const [f, setF] = useState<S | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [warning, setWarning] = useState('')
  useEffect(() => { if (st.data) setF({ ...st.data, apiToken: '', apiTokenSecret: '' }) }, [st.data])
  if (!f) return <Spinner />
  const set = (p: Partial<S>) => setF({ ...f, ...p })

  return (
    <div className="stack">
      <Card title="Your access">
        <div className="stack" style={{ gap: 10 }}>
          <div className="small">Signed in as <b>{me.user}</b> · <b>{me.role}</b>. Each right comes from a Proxmox privilege on <code>/</code>, set under <b>Datacenter → Permissions</b>. Changes there apply within an hour, or straight away when you sign in again.</div>
          <table className="table">
            <tbody>
              {me.privileges.map((p) => (
                <tr key={p.Right}>
                  <td style={{ width: 28 }}>{me.rights[p.Right] ? <CheckCircle2 size={16} color="var(--ok)" aria-label="Allowed" /> : <CircleMinus size={16} className="muted" aria-label="Not allowed" />}</td>
                  <td>{p.Label}</td>
                  <td className="mono small muted">{p.Privilege}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </Card>
      <Card title="API token for scheduled backups">
        <div className="stack" style={{ gap: 14 }}>
          {f.hasApiToken && !warning ? (
            <div className="row small"><CheckCircle2 size={16} color="var(--ok)" />Using token <code>{f.apiTokenId}</code>. Fill in both boxes below to replace it.</div>
          ) : !f.hasApiToken && (
            <Callout tone="warn"><b>Scheduled backups need an API token.</b> They run with nobody logged in, so Pylon signs in to Proxmox with a token instead.</Callout>
          )}
          {warning && <Callout tone="warn">{warning}</Callout>}
          {err && <Callout tone="err">{err}</Callout>}
          <details open={!f.hasApiToken}>
            <summary className="small" style={{ cursor: 'pointer', fontWeight: 600 }}>How to create the token in Proxmox</summary>
            <ol className="small" style={{ margin: '8px 0 0', paddingLeft: 20, lineHeight: 1.8 }}>
              <li>Go to <b>Datacenter → Permissions → API Tokens</b> and click <b>Add</b>.</li>
              <li><b>User:</b> <code>root@pam</code></li>
              <li><b>Token ID:</b> <code>pylon</code>. Just the short name: letters, numbers, <code>-</code>, <code>_</code> or <code>.</code>, starting with a letter.</li>
              <li><b>Untick Privilege Separation</b> so the token can back up and restore like root. (Or leave it ticked and grant the token VM.Audit, VM.Backup, VM.Allocate and Datastore.AllocateSpace under Permissions → Add → API Token Permission.)</li>
              <li>Click <b>Add</b>. Proxmox shows the <b>Token ID</b> (<code>root@pam!pylon</code>) and the <b>Secret</b> once. Copy both into the boxes below.</li>
            </ol>
          </details>
          <div className="form-grid">
            <Field label="Token ID" hint="As Proxmox shows it, e.g. root@pam!pylon">
              <input className="input mono" value={f.apiToken || ''} onChange={(e) => set({ apiToken: e.target.value })} placeholder={f.hasApiToken ? f.apiTokenId : 'root@pam!pylon'} autoComplete="off" spellCheck={false} />
            </Field>
            <Field label="Secret" hint="Shown once by Proxmox, e.g. 0f1e2d3c-…">
              <input className="input mono" type="password" value={f.apiTokenSecret || ''} onChange={(e) => set({ apiTokenSecret: e.target.value })} placeholder={f.hasApiToken ? '••••••••' : 'xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx'} autoComplete="new-password" />
            </Field>
          </div>
          <div className="small muted">Pylon checks the token with Proxmox before saving it.</div>
        </div>
      </Card>
      <Card title="Sign-in on custom domains" icon={<Globe size={16} />}>
        <div className="stack" style={{ gap: 14 }}>
          <div className="small">
            When Pylon is opened by a domain name, for example <code>pylon.example.com</code> through a tunnel or reverse proxy, root@pam
            is refused so the one account that can't be limited or locked out never faces the internet. On localhost, an IP
            address or the node's own name, root works as usual. Requests through a Cloudflare Tunnel always count as a domain.
          </div>
          <div className="row small" style={{ gap: 6 }}>
            {me.customDomain
              ? <><Globe size={14} />You're on <code>{me.host}</code>, which counts as a custom domain{me.rootBlockedHere ? ': root is refused here.' : '.'}</>
              : <><CheckCircle2 size={14} color="var(--ok)" />You're on <code>{me.host || location.hostname}</code>, a local address: root can sign in here.</>}
          </div>
          <label className="check"><input type="checkbox" checked={!!f.allowRootOnCustomDomain} disabled={!me.rights.configure} onChange={(e) => set({ allowRootOnCustomDomain: e.target.checked })} />Allow root@pam on custom domains too (not recommended)</label>
          <Field label="Also treat these names as local" hint="One per line, e.g. an internal DNS name like pve.home.lan. The node's hostname and its names in /etc/hosts are already local.">
            <textarea className="input mono" rows={2} value={(f.localNames || []).join('\n')} disabled={!me.rights.configure}
              onChange={(e) => set({ localNames: e.target.value.split('\n') })} spellCheck={false} />
          </Field>
        </div>
      </Card>
      <Card title="Proxmox connection">
        <div className="form-grid">
          <Field label="API URL" hint="Set at startup in config.json"><input className="input mono" value={f.pveUrl} disabled /></Field>
          <Field label="This node" hint="The node this Pylon runs on; other nodes use agents"><input className="input mono" value={f.node} onChange={(e) => set({ node: e.target.value })} /></Field>
        </div>
      </Card>
      <Card title="Restore staging fallback">
        <p className="small muted" style={{ marginTop: 0 }}>Restores download the archive into a storage on this node that accepts backups, which Pylon finds through the Proxmox API. These settings are used only if it can't ask.</p>
        <div className="form-grid">
          <Field label="Dump directory" hint="Restores download here temporarily"><input className="input mono" value={f.dumpDir} onChange={(e) => set({ dumpDir: e.target.value })} /></Field>
          <Field label="PVE storage ID for that directory" hint="Usually “local” for /var/lib/vz/dump"><input className="input mono" value={f.dumpStorage} onChange={(e) => set({ dumpStorage: e.target.value })} /></Field>
        </div>
      </Card>
      {me.rights.configure && (
        <div className="row">
          <div className="spacer" />
          <button className="btn primary" disabled={busy} onClick={async () => {
            setBusy(true)
            setErr('')
            setWarning('')
            // apiTokenId comes back from the server; only send a token when the user typed one.
            const body = { ...f, apiTokenId: '' }
            try {
              const res = await api<S>('/api/settings', { method: 'PUT', body })
              if (res.warning) setWarning(res.warning)
              toast(res.warning ? 'info' : 'ok', f.apiToken || f.apiTokenSecret ? (res.warning ? 'Token saved, with a warning' : 'Token checked and saved') : 'Settings saved')
              st.reload()
            } catch (e: any) { setErr(e.message); window.scrollTo({ top: 0, behavior: 'smooth' }) } finally { setBusy(false) }
          }}>{busy ? <Spinner /> : <Save size={15} />}Save settings</button>
        </div>
      )}
    </div>
  )
}
