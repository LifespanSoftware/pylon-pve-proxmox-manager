import { useEffect, useState } from 'react'
import { CheckCircle2, Copy, Link2, PlugZap, Server, Trash2, Unplug } from 'lucide-react'
import { api, NodeInfo } from '../api'
import { useMe } from '../App'
import { ago, Callout, Card, Confirm, Empty, Modal, Spinner, usePoll, useToast } from '../ui'

export function useBackupNodes() {
  const res = usePoll(() => api<{ nodes: NodeInfo[]; hub: string; version: string }>('/api/nodes'), 15000)
  const nodes = res.data?.nodes || []
  const canRun = (node?: string) => !!node && nodes.some((n) => n.node === node && (n.role === 'hub' || n.role === 'agent'))
  return { nodes, hub: res.data?.hub || '', canRun, loaded: !!res.data, reload: res.reload }
}

const INSTALL = 'curl -fsSL https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/releases/latest/download/install.sh | sh'

function NodeStatus({ n }: { n: NodeInfo }) {
  if (n.role === 'hub') return <span className="badge accent">This Pylon (hub)</span>
  if (n.role === 'agent') {
    return n.connected
      ? <span className="badge ok"><span className="dot ok" />Agent connected</span>
      : <span className="badge err">Agent offline{n.lastSeen ? ` · seen ${ago(n.lastSeen)}` : ''}</span>
  }
  return <span className="badge warn">No Pylon</span>
}

export default function Nodes() {
  const me = useMe()
  const toast = useToast()
  const res = usePoll(() => api<{ nodes: NodeInfo[]; hub: string; version: string; warning?: string }>('/api/nodes'), 5000)
  const [pair, setPair] = useState<string | null>(null) // node name, or '' for any
  const [del, setDel] = useState<NodeInfo | null>(null)
  const nodes = res.data?.nodes || []
  const without = nodes.filter((n) => n.role === 'none' && n.online)

  return (
    <div className="stack">
      <div className="page-head">
        <div><h1>Nodes</h1><p>Backups of a guest run on the node it's on: here on {res.data?.hub || me.node}, and through a Pylon agent on each other node.</p></div>
        {me.rights.configure && <button className="btn primary" onClick={() => setPair('')}><PlugZap size={15} />Add agent</button>}
      </div>
      {res.data?.warning && <Callout tone="warn">{res.data.warning}</Callout>}
      {without.length > 0 && (
        <Callout tone="info">
          {without.map((n) => n.node).join(', ')} {without.length === 1 ? 'has' : 'have'} no Pylon agent, so {without.length === 1 ? 'its' : 'their'} guests
          aren't backed up. "All guests" jobs skip them and say so in the run log; jobs that name one of their guests fail for it.
        </Callout>
      )}
      <Card flush>
        {!res.data ? <div className="card-body"><Spinner /></div> : nodes.length === 0 ? <Empty icon={<Server size={20} />} title="No nodes" /> : (
          <div style={{ overflowX: 'auto' }}>
            <table className="table">
              <thead><tr><th>Node</th><th>Pylon</th><th>Version</th><th>Details</th><th /></tr></thead>
              <tbody>
                {nodes.map((n) => (
                  <tr key={n.node}>
                    <td><div className="row" style={{ gap: 8 }}><span className={`dot ${n.online ? 'ok' : 'err'}`} title={n.online ? 'Online in Proxmox' : 'Offline in Proxmox'} /><b>{n.node}</b></div></td>
                    <td><NodeStatus n={n} /></td>
                    <td className="small">{n.version ? <span className={n.versionMismatch ? '' : 'muted'} style={n.versionMismatch ? { color: 'var(--warn)' } : undefined}>{n.version}{n.versionMismatch ? ` (hub: ${res.data!.version})` : ''}</span> : <span className="muted">—</span>}</td>
                    <td className="small muted">
                      {n.role === 'agent' && <>Paired {n.pairedAt ? ago(n.pairedAt) : ''}{n.pairedBy ? ` by ${n.pairedBy}` : ''}{n.remote ? ` · from ${n.remote}` : ''}</>}
                      {n.role === 'hub' && 'Runs the UI, schedules and history'}
                      {n.role === 'none' && (n.online ? 'Guests here are not backed up' : 'Offline')}
                    </td>
                    <td className="actions nowrap">
                      {me.rights.configure && n.role === 'none' && <button className="btn sm" onClick={() => setPair(n.node)}><Link2 size={13} />Add agent</button>}
                      {me.rights.configure && n.role === 'agent' && !n.connected && <button className="btn sm" onClick={() => setPair(n.node)}><Link2 size={13} />Pair again</button>}
                      {me.rights.configure && n.role === 'agent' && <button className="btn sm ghost icon danger" title="Remove agent" aria-label={`Remove the agent on ${n.node}`} onClick={() => setDel(n)}><Trash2 size={14} /></button>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      <div className="small muted">
        Agents connect out to this Pylon, so nothing needs to listen on them, and they send backups straight to S3: backup data never passes
        through here. Each agent only gets the S3 keys and encryption settings of the jobs it runs, never a private key.
      </div>
      {pair !== null && <PairModal node={pair} nodes={nodes} onClose={() => { setPair(null); res.reload() }} />}
      {del && (
        <Confirm title={`Remove the agent on ${del.node}?`} danger confirm="Remove agent" onClose={() => setDel(null)}
          body={<>Backups of guests on {del.node} stop running until you pair it again. On {del.node}, run <code>pylon agent unpair</code> and restart Pylon to stop the agent.</>}
          onConfirm={async () => { try { await api(`/api/agents/${del.agentId}`, { method: 'DELETE' }); toast('ok', `Agent on ${del.node} removed`); res.reload() } catch (e: any) { toast('err', e.message) } }} />
      )}
    </div>
  )
}

function CopyBlock({ text }: { text: string }) {
  const toast = useToast()
  return (
    <div className="row" style={{ alignItems: 'stretch', gap: 6 }}>
      <pre className="mono small" style={{ flex: 1, margin: 0, padding: '8px 10px', background: 'var(--bg-sunken)', border: '1px solid var(--border)', borderRadius: 8, whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>{text}</pre>
      <button className="btn sm" title="Copy" aria-label="Copy" onClick={async () => { try { await navigator.clipboard.writeText(text); toast('ok', 'Copied') } catch { toast('err', 'Copy failed: select the text instead') } }}><Copy size={13} /></button>
    </div>
  )
}

function PairModal({ node, nodes, onClose }: { node: string; nodes: NodeInfo[]; onClose: () => void }) {
  const [code, setCode] = useState<{ code: string; expires: string; command: string; plainHTTP: boolean; fingerprint: string } | null>(null)
  const [err, setErr] = useState('')
  const watch = usePoll(() => api<{ nodes: NodeInfo[] }>('/api/nodes'), 2000)
  const before = nodes.find((n) => n.node === node)
  useEffect(() => {
    api<typeof code>('/api/agents/pair-code', { body: { node } }).then(setCode).catch((e) => setErr(e.message))
  }, [node])
  // Done once an agent for this node (or any new one) is paired after we opened.
  const paired = (watch.data?.nodes || []).find((n) => n.role === 'agent' && n.connected && (node ? n.node === node : !nodes.some((o) => o.node === n.node && o.role === 'agent')) &&
    (!before?.pairedAt || n.pairedAt !== before.pairedAt))

  return (
    <Modal title={node ? `Add a Pylon agent on ${node}` : 'Add a Pylon agent'} onClose={onClose} wide footer={<button className="btn primary" onClick={onClose}>{paired ? 'Done' : 'Close'}</button>}>
      <div className="stack" style={{ gap: 14 }}>
        {err && <Callout tone="err">{err}</Callout>}
        {paired ? (
          <Callout tone="info"><CheckCircle2 size={15} color="var(--ok)" style={{ verticalAlign: -2 }} /> <b>{paired.node} is paired and connected.</b> Its guests are backed up from now on.</Callout>
        ) : !code ? <Spinner /> : (
          <>
            <ol className="stack" style={{ gap: 14, margin: 0, paddingLeft: 20 }}>
              <li>
                <div style={{ marginBottom: 6 }}>On {node || 'the node'}, as root, install Pylon (skip if it's already installed):</div>
                <CopyBlock text={INSTALL} />
              </li>
              <li>
                <div style={{ marginBottom: 6 }}>Pair it with this Pylon. The code works once and expires {new Date(code.expires).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}.</div>
                <CopyBlock text={code.command} />
              </li>
              <li>
                <div style={{ marginBottom: 6 }}>Restart Pylon there. It then runs as an agent, with no web UI of its own:</div>
                <CopyBlock text="systemctl restart pylon" />
              </li>
            </ol>
            {code.plainHTTP && <Callout tone="warn">This Pylon is on plain HTTP, so S3 keys would reach the agent unencrypted. Use the https address.</Callout>}
            {code.fingerprint && !code.command.includes('--fingerprint') && <Callout tone="info">You're on a custom domain, so the agent checks this address's certificate against its trusted CAs instead of pinning it.</Callout>}
            <div className="row small muted" style={{ gap: 6 }}><Spinner /><span><Unplug size={12} style={{ verticalAlign: -1 }} /> Waiting for the agent to connect…</span></div>
          </>
        )}
      </div>
    </Modal>
  )
}
