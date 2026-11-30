import { useEffect, useMemo, useState } from 'react'
import { AlertTriangle, Cable, Pencil, Plus, RefreshCw, RotateCcw, Search, Trash2, Zap } from 'lucide-react'
import { api, pve, Resource } from '../api'
import { useMe, useResources } from '../App'
import { Callout, Card, Confirm, Empty, Field, GuestIcon, Modal, Segmented, Spinner, StatusBadge, useToast } from '../ui'

/** One entry of /etc/network/interfaces, as /nodes/<node>/network lists it. */
interface NetIface {
  iface: string; type: string; active?: number; autostart?: number; method?: string
  cidr?: string; gateway?: string; cidr6?: string; gateway6?: string
  bridge_ports?: string; bridge_vlan_aware?: number; slaves?: string; bond_mode?: string
  'vlan-raw-device'?: string; 'vlan-id'?: string; comments?: string; exists?: number
}

/** A guest's network device (netN), with the addresses it has right now. */
interface GuestNic {
  guest: Resource; key: string; name?: string; model?: string; mac: string; bridge: string
  tag?: string; firewall: boolean; down: boolean; ips: string[]; ipSource: 'live' | 'config' | ''; ipNote?: string
}

const TYPE_LABEL: Record<string, string> = { eth: 'Ethernet', bridge: 'Linux bridge', bond: 'Bond', vlan: 'VLAN', OVSBridge: 'OVS bridge', OVSPort: 'OVS port', OVSIntPort: 'OVS internal port', OVSBond: 'OVS bond', alias: 'Alias', unknown: 'Other' }
const isBridge = (i: NetIface) => i.type === 'bridge' || i.type === 'OVSBridge'

function kv(conf: string): Record<string, string> {
  const out: Record<string, string> = {}
  for (const part of conf.split(',')) {
    const i = part.indexOf('=')
    if (i > 0) out[part.slice(0, i)] = part.slice(i + 1)
  }
  return out
}

const QEMU_MODELS = ['virtio', 'e1000', 'e1000e', 'rtl8139', 'vmxnet3', 'i82551', 'i82557b', 'i82559er', 'ne2k_isa', 'ne2k_pci', 'pcnet']

function parseNic(g: Resource, key: string, conf: string): Omit<GuestNic, 'ips' | 'ipSource'> {
  const m = kv(conf)
  let model: string | undefined, mac = m.hwaddr || m.macaddr || ''
  if (g.type === 'qemu') {
    model = QEMU_MODELS.find((x) => x in m) || m.model
    if (model && m[model]) mac = m[model]
  }
  return { guest: g, key, name: m.name, model, mac: mac.toLowerCase(), bridge: m.bridge || '', tag: m.tag, firewall: m.firewall === '1', down: m.link_down === '1' }
}

const usefulIP = (ip: string) => !!ip && !ip.startsWith('127.') && ip !== '::1' && !ip.toLowerCase().startsWith('fe80')

/** Reads each guest's NICs from its config and, while it runs, its live addresses. */
async function loadNics(node: string, guests: Resource[]): Promise<GuestNic[]> {
  const one = async (g: Resource): Promise<GuestNic[]> => {
    const base = `/nodes/${node}/${g.type}/${g.vmid}`
    let cfg: Record<string, any> = {}
    try { cfg = await pve(`${base}/config`) } catch { return [] }
    const nics = Object.keys(cfg).filter((k) => /^net\d+$/.test(k)).sort((a, b) => +a.slice(3) - +b.slice(3))
      .map((k) => ({ ...parseNic(g, k, String(cfg[k])), ips: [] as string[], ipSource: '' as GuestNic['ipSource'], ipNote: undefined as string | undefined }))
    if (!nics.length) return []

    // Live addresses by MAC: LXC from /interfaces, QEMU from the guest agent.
    const live: Record<string, string[]> = {}
    let liveNote = ''
    if (g.status === 'running') {
      try {
        if (g.type === 'lxc') {
          const list: { hwaddr?: string; inet?: string; inet6?: string }[] = await pve(`${base}/interfaces`)
          for (const i of list || []) if (i.hwaddr) live[i.hwaddr.toLowerCase()] = [i.inet, i.inet6].filter((x): x is string => !!x && usefulIP(x.split('/')[0]))
        } else if (cfg.agent && !String(cfg.agent).startsWith('0') && !String(cfg.agent).startsWith('enabled=0')) {
          const r: { result?: { 'hardware-address'?: string; 'ip-addresses'?: { 'ip-address': string; prefix: number }[] }[] } = await pve(`${base}/agent/network-get-interfaces`)
          for (const i of r?.result || []) {
            const mac = i['hardware-address']?.toLowerCase()
            if (mac) live[mac] = (i['ip-addresses'] || []).filter((a) => usefulIP(a['ip-address'])).map((a) => `${a['ip-address']}/${a.prefix}`)
          }
        } else liveNote = 'no guest agent'
      } catch (e: any) {
        liveNote = /agent/i.test(e?.message || '') ? 'guest agent not running' : 'addresses unavailable'
      }
    } else liveNote = g.status || 'stopped'

    for (const n of nics) {
      if (live[n.mac]?.length) { n.ips = live[n.mac]; n.ipSource = 'live'; continue }
      // Fall back to what's configured: LXC ip=/ip6=, QEMU cloud-init ipconfigN.
      const idx = n.key.slice(3)
      const c = g.type === 'lxc' ? kv(String(cfg[n.key])) : kv(String(cfg[`ipconfig${idx}`] || ''))
      const fixed = [c.ip, c.ip6].filter((x) => x && x !== 'dhcp' && x !== 'auto' && x !== 'manual')
      if (fixed.length) { n.ips = fixed; n.ipSource = 'config' }
      n.ipNote = n.ips.length ? undefined : (c.ip === 'dhcp' && !liveNote ? 'DHCP, no lease seen' : liveNote || (c.ip === 'dhcp' ? 'DHCP' : 'no address'))
      if (!n.ips.length && c.ip === 'dhcp' && liveNote) n.ipNote = `DHCP · ${liveNote}`
    }
    return nics
  }
  // A few at a time, so a big node doesn't flood Proxmox.
  const out: GuestNic[] = []
  for (let i = 0; i < guests.length; i += 6) (await Promise.all(guests.slice(i, i + 6).map(one))).forEach((x) => out.push(...x))
  return out
}

export default function Network() {
  const me = useMe()
  const toast = useToast()
  const { resources } = useResources()
  const nodes = resources.filter((r) => r.type === 'node').map((r) => r.node!).sort()
  const [node, setNode] = useState(me.node)
  const [ifaces, setIfaces] = useState<NetIface[] | null>(null)
  const [changes, setChanges] = useState('')
  const [nics, setNics] = useState<GuestNic[] | null>(null)
  const [err, setErr] = useState('')
  const [q, setQ] = useState('')
  const [tick, setTick] = useState(0)
  const [editing, setEditing] = useState<{ iface?: NetIface; type: 'bridge' | 'vlan' | 'edit' } | null>(null)
  const [deleting, setDeleting] = useState<NetIface | null>(null)
  const [applying, setApplying] = useState(false)
  const [showDiff, setShowDiff] = useState(false)

  useEffect(() => { if (nodes.length && !nodes.includes(node)) setNode(nodes[0]) }, [nodes.join()])

  const guests = resources.filter((r) => (r.type === 'qemu' || r.type === 'lxc') && r.node === node && !r.template)
  const guestKey = guests.map((g) => `${g.vmid}:${g.status}`).join()

  const loadIfaces = async () => {
    try {
      const r = await api<{ data: NetIface[]; changes?: string }>(`/api/pve/nodes/${node}/network`)
      setIfaces((r.data || []).sort((a, b) => a.iface.localeCompare(b.iface, undefined, { numeric: true })))
      setChanges(r.changes || ''); setErr('')
    } catch (e: any) { setErr(e.message); setIfaces([]) }
  }
  useEffect(() => { setIfaces(null); setNics(null); loadIfaces() }, [node, tick])
  useEffect(() => {
    let live = true
    loadNics(node, guests).then((n) => { if (live) setNics(n) })
    return () => { live = false }
  }, [node, tick, guestKey])

  const byBridge = useMemo(() => {
    const m: Record<string, GuestNic[]> = {}
    for (const n of nics || []) (m[n.bridge] ||= []).push(n)
    for (const k in m) m[k].sort((a, b) => (a.guest.vmid! - b.guest.vmid!) || a.key.localeCompare(b.key))
    return m
  }, [nics])

  const ql = q.trim().toLowerCase()
  const match = (n: GuestNic) => !ql || `${n.guest.vmid} ${n.guest.name} ${n.mac} ${n.ips.join(' ')} ${n.tag ? 'vlan ' + n.tag : ''}`.toLowerCase().includes(ql)

  const bridges = (ifaces || []).filter(isBridge)
  const others = (ifaces || []).filter((i) => !isBridge(i))
  const known = new Set(bridges.map((b) => b.iface))
  const orphanBridges = Object.keys(byBridge).filter((b) => !known.has(b)).sort()
  const usedBy = (i: NetIface) => {
    const uses: string[] = []
    for (const b of ifaces || []) {
      if ((b.bridge_ports || '').split(/\s+/).includes(i.iface)) uses.push(`port of ${b.iface}`)
      if ((b.slaves || '').split(/\s+/).includes(i.iface)) uses.push(`in ${b.iface}`)
    }
    if (i.type === 'vlan' && i['vlan-raw-device']) uses.push(`VLAN ${i['vlan-id'] || ''} on ${i['vlan-raw-device']}`)
    return uses.join(', ')
  }

  const apply = async () => {
    setApplying(true)
    try {
      const upid = await pve<string>(`/nodes/${node}/network`, { method: 'PUT' })
      toast('ok', 'Applying network configuration…')
      if (upid) { for (let i = 0; i < 30; i++) { const s = await pve<{ status: string }>(`/nodes/${node}/tasks/${encodeURIComponent(upid)}/status`); if (s?.status === 'stopped') break; await new Promise((r) => setTimeout(r, 1000)) } }
      toast('ok', `Network configuration applied on ${node}`)
      setTick((t) => t + 1)
    } catch (e: any) { toast('err', e.message) } finally { setApplying(false) }
  }
  const revert = async () => {
    try { await pve(`/nodes/${node}/network`, { method: 'DELETE' }); toast('ok', 'Pending changes reverted'); setTick((t) => t + 1) } catch (e: any) { toast('err', e.message) }
  }

  const canEdit = me.rights.configure
  const connected = nics ? nics.length : 0

  return (
    <div className="stack">
      <div className="page-head">
        <div><h1>Network</h1><p>Adapters, bridges and VLANs on {node}, and which guests are connected to each, with their addresses.</p></div>
        <div className="row wrap">
          {nodes.length > 1 && <Segmented value={node} options={nodes.map((n) => ({ value: n, label: n }))} onChange={setNode} />}
          <div className="search"><Search size={15} /><input className="input" placeholder="Find a guest, IP or MAC…" value={q} onChange={(e) => setQ(e.target.value)} /></div>
          <button className="btn" onClick={() => setTick((t) => t + 1)} title="Reload"><RefreshCw size={15} />Refresh</button>
          {canEdit && <button className="btn" onClick={() => setEditing({ type: 'vlan' })}><Plus size={15} />VLAN</button>}
          {canEdit && <button className="btn primary" onClick={() => setEditing({ type: 'bridge' })}><Plus size={15} />Bridge</button>}
        </div>
      </div>

      {err && <Callout tone="err">{err}</Callout>}
      {changes && (
        <div className="callout warn" style={{ alignItems: 'center' }}>
          <AlertTriangle size={17} color="var(--warn)" />
          <div style={{ flex: 1 }}>
            <b>Changes are saved but not active yet.</b> Apply them to reload networking on {node}, or revert to what's running.{' '}
            <button className="btn sm ghost" onClick={() => setShowDiff(!showDiff)}>{showDiff ? 'Hide changes' : 'Show changes'}</button>
            {showDiff && <pre className="mono small" style={{ whiteSpace: 'pre-wrap', margin: '8px 0 0', maxHeight: 260, overflow: 'auto' }}>{changes}</pre>}
          </div>
          {canEdit && <button className="btn sm" onClick={revert}><RotateCcw size={14} />Revert</button>}
          {canEdit && <button className="btn sm primary" disabled={applying} onClick={apply}>{applying ? <Spinner /> : <Zap size={14} />}Apply configuration</button>}
        </div>
      )}

      {!ifaces ? <Spinner /> : (
        <>
          <div className="row wrap small muted" style={{ gap: 14 }}>
            <span>{bridges.length} bridge{bridges.length === 1 ? '' : 's'}</span>
            <span>{others.length} other adapter{others.length === 1 ? '' : 's'}</span>
            <span>{nics ? `${connected} guest network device${connected === 1 ? '' : 's'}` : <span className="row" style={{ gap: 6 }}><Spinner />Reading guests' addresses…</span>}</span>
          </div>

          {bridges.length === 0 && !err && <Empty icon={<Cable size={22} />} title="No bridges on this node">Guests connect to the network through a bridge such as vmbr0.</Empty>}

          {bridges.map((b) => {
            const list = (byBridge[b.iface] || []).filter(match)
            const total = (byBridge[b.iface] || []).length
            if (ql && !list.length) return null
            return (
              <Card key={b.iface} flush
                title={<span className="row wrap" style={{ gap: 8 }}><span className="mono">{b.iface}</span>
                  <span className={`badge ${b.active ? 'ok' : ''}`}>{b.active ? 'active' : 'not active'}</span>
                  {b.bridge_vlan_aware ? <span className="badge info">VLAN aware</span> : null}
                  {b.type === 'OVSBridge' && <span className="badge">OVS</span>}
                  {b.comments && <span className="small muted" style={{ fontWeight: 400 }}>{b.comments}</span>}
                </span>}
                actions={canEdit && (
                  <span className="row">
                    <button className="btn sm ghost" onClick={() => setEditing({ type: 'edit', iface: b })}><Pencil size={13} />Edit</button>
                    <button className="btn sm ghost" disabled={total > 0} title={total ? 'Guests are connected to this bridge' : 'Remove bridge'} onClick={() => setDeleting(b)}><Trash2 size={13} /></button>
                  </span>
                )}>
                <dl className="net-facts">
                  <div><dt>Address</dt><dd className="mono">{b.cidr || '—'}{b.cidr6 ? `, ${b.cidr6}` : ''}</dd></div>
                  <div><dt>Gateway</dt><dd className="mono">{b.gateway || '—'}</dd></div>
                  <div><dt>Ports</dt><dd className="mono">{b.bridge_ports || 'none'}</dd></div>
                  <div><dt>Connected</dt><dd>{nics ? `${total} device${total === 1 ? '' : 's'}` : '…'}</dd></div>
                </dl>
                <GuestTable list={list} loading={!nics} />
              </Card>
            )
          })}

          {orphanBridges.map((br) => {
            const list = (byBridge[br] || []).filter(match)
            if (!list.length) return null
            return (
              <Card key={'x-' + br} flush title={<span className="row" style={{ gap: 8 }}><span className="mono">{br || '(no bridge)'}</span><span className="badge warn">not on this node</span></span>}>
                <div className="card-body small muted" style={{ paddingBottom: 0 }}>These guests use a network that isn't an adapter of {node}, e.g. an SDN VNet{br ? '' : ', or have no bridge set'}.</div>
                <GuestTable list={list} loading={false} />
              </Card>
            )
          })}

          {!ql && others.length > 0 && (
            <Card title="Other adapters" flush>
              <div className="table-wrap">
                <table className="table">
                  <thead><tr><th>Name</th><th>Type</th><th>State</th><th>Address</th><th>Used by</th><th>Comment</th>{canEdit && <th />}</tr></thead>
                  <tbody>
                    {others.map((i) => (
                      <tr key={i.iface}>
                        <td className="mono"><b>{i.iface}</b></td>
                        <td className="small">{TYPE_LABEL[i.type] || i.type}{i.bond_mode ? ` (${i.bond_mode})` : ''}</td>
                        <td>{i.active ? <span className="badge ok">active</span> : <span className="badge">not active</span>}</td>
                        <td className="mono small">{i.cidr || '—'}{i.gateway ? <div className="muted">gw {i.gateway}</div> : null}</td>
                        <td className="small">{usedBy(i) || <span className="muted">unused</span>}</td>
                        <td className="small muted">{i.comments || ''}</td>
                        {canEdit && <td className="actions">
                          <button className="btn sm ghost" onClick={() => setEditing({ type: 'edit', iface: i })}><Pencil size={13} /></button>
                          {i.type !== 'eth' && <button className="btn sm ghost" title="Remove" onClick={() => setDeleting(i)}><Trash2 size={13} /></button>}
                        </td>}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </Card>
          )}
        </>
      )}

      {editing && ifaces && (
        <IfaceEditor node={node} mode={editing.type} iface={editing.iface} ifaces={ifaces} onClose={() => setEditing(null)}
          onSaved={() => { setEditing(null); setTick((t) => t + 1) }} />
      )}
      {deleting && (
        <Confirm title={`Remove ${deleting.iface}?`} danger confirm="Remove" onClose={() => setDeleting(null)}
          onConfirm={async () => {
            try { await pve(`/nodes/${node}/network/${encodeURIComponent(deleting.iface)}`, { method: 'DELETE' }); toast('ok', `${deleting.iface} removed. Apply the configuration to make it take effect.`); setTick((t) => t + 1) } catch (e: any) { toast('err', e.message) }
          }}
          body={<>This removes <b className="mono">{deleting.iface}</b> from {node}'s network configuration. Nothing changes until you apply the configuration.</>} />
      )}
    </div>
  )
}

function GuestTable({ list, loading }: { list: GuestNic[]; loading: boolean }) {
  if (loading) return <div className="card-body row small muted" style={{ gap: 8 }}><Spinner />Reading connected guests…</div>
  if (!list.length) return <div className="card-body small muted">No guests are connected.</div>
  return (
    <div className="table-wrap">
      <table className="table">
        <thead><tr><th>Guest</th><th>Device</th><th>VLAN</th><th>IP addresses</th><th>MAC</th><th>State</th></tr></thead>
        <tbody>
          {list.map((n) => (
            <tr key={n.guest.id + n.key}>
              <td>
                <a className="row" style={{ gap: 10, color: 'inherit', textDecoration: 'none' }} href={`#/guests/${n.guest.id}`}>
                  <GuestIcon type={n.guest.type} />
                  <div><b>{n.guest.name || n.guest.vmid}</b><div className="small muted">{n.guest.vmid} · {n.guest.type === 'lxc' ? 'container' : 'VM'}</div></div>
                </a>
              </td>
              <td className="small"><span className="mono">{n.key}</span>{n.name ? <span className="muted"> · {n.name}</span> : null}{n.model ? <span className="muted"> · {n.model}</span> : null}{n.firewall && <div className="muted">firewall on</div>}</td>
              <td>{n.tag ? <span className="badge info">{n.tag}</span> : <span className="small muted">untagged</span>}</td>
              <td>
                {n.ips.length ? (
                  <div className="stack" style={{ gap: 2 }}>
                    {n.ips.map((ip) => <span key={ip} className="mono small">{ip}</span>)}
                    {n.ipSource === 'config' && <span className="small muted">configured (not live)</span>}
                  </div>
                ) : <span className="small muted">{n.ipNote}</span>}
              </td>
              <td className="mono small">{n.mac}</td>
              <td>{n.down ? <span className="badge warn">link down</span> : <StatusBadge status={n.guest.status || 'unknown'} />}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

function IfaceEditor({ node, mode, iface, ifaces, onClose, onSaved }: { node: string; mode: 'bridge' | 'vlan' | 'edit'; iface?: NetIface; ifaces: NetIface[]; onClose: () => void; onSaved: () => void }) {
  const toast = useToast()
  const type = mode === 'edit' ? iface!.type : mode
  const nextBridge = () => { let n = 0; while (ifaces.some((i) => i.iface === `vmbr${n}`)) n++; return `vmbr${n}` }
  const parents = ifaces.filter((i) => i.type === 'bridge' || i.type === 'eth' || i.type === 'bond')
  const [f, setF] = useState({
    name: mode === 'bridge' ? nextBridge() : iface?.iface || '',
    parent: iface?.['vlan-raw-device'] || parents.find((p) => p.bridge_vlan_aware)?.iface || parents[0]?.iface || '',
    vlanId: iface?.['vlan-id'] || '',
    cidr: iface?.cidr || '', gateway: iface?.gateway || '',
    ports: iface?.bridge_ports || '', vlanAware: !!iface?.bridge_vlan_aware,
    autostart: mode === 'edit' ? !!iface?.autostart : true, comments: iface?.comments || '',
  })
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const set = (p: Partial<typeof f>) => setF({ ...f, ...p })
  const freePorts = ifaces.filter((i) => (i.type === 'eth' || i.type === 'bond') && !ifaces.some((b) => b.iface !== iface?.iface && (b.bridge_ports || '').split(/\s+/).includes(i.iface)))
  const holdsNodeAddress = mode === 'edit' && !!iface?.gateway

  const save = async () => {
    setErr('')
    const name = type === 'vlan' && mode !== 'edit' ? `${f.parent}.${f.vlanId}` : f.name.trim()
    if (type === 'bridge' && mode !== 'edit' && !/^vmbr\d{1,4}$/.test(name)) return setErr('Bridge names are vmbr followed by a number, e.g. vmbr1.')
    if (type === 'vlan' && mode !== 'edit' && !(+f.vlanId >= 1 && +f.vlanId <= 4094)) return setErr('VLAN ID must be between 1 and 4094.')
    if (f.cidr && !/^[0-9a-fA-F:.]+\/\d{1,3}$/.test(f.cidr.trim())) return setErr('Address must be in CIDR form, e.g. 10.0.0.5/24.')
    if (f.gateway && !f.cidr) return setErr('A gateway needs an address on this interface.')
    const form: Record<string, any> = { type, autostart: f.autostart ? 1 : 0 }
    const del: string[] = []
    const field = (k: string, v: string) => { if (v.trim()) form[k] = v.trim(); else if (mode === 'edit') del.push(k) }
    field('cidr', f.cidr); field('gateway', f.gateway); field('comments', f.comments)
    if (type === 'bridge') { field('bridge_ports', f.ports); form.bridge_vlan_aware = f.vlanAware ? 1 : 0 }
    if (del.length) form.delete = del.join(',')
    setBusy(true)
    try {
      if (mode === 'edit') await pve(`/nodes/${node}/network/${encodeURIComponent(iface!.iface)}`, { method: 'PUT', form })
      else await pve(`/nodes/${node}/network`, { method: 'POST', form: { ...form, iface: name } })
      toast('ok', `${name} saved. Apply the configuration to make it take effect.`)
      onSaved()
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }

  const title = mode === 'edit' ? <>Edit <span className="mono">{iface!.iface}</span></> : mode === 'bridge' ? 'Add Linux bridge' : 'Add VLAN'
  return (
    <Modal title={title} onClose={onClose} footer={<>
      <button className="btn" onClick={onClose}>Cancel</button>
      <button className="btn primary" disabled={busy} onClick={save}>{busy && <Spinner />}Save</button>
    </>}>
      <div className="form-grid">
        {mode === 'bridge' && <Field label="Name" hint="vmbr followed by a number"><input className="input mono" value={f.name} onChange={(e) => set({ name: e.target.value })} autoFocus /></Field>}
        {mode === 'vlan' && <>
          <Field label="On adapter" hint="Usually a VLAN-aware bridge"><select className="select input" value={f.parent} onChange={(e) => set({ parent: e.target.value })}>{parents.map((p) => <option key={p.iface} value={p.iface}>{p.iface}{p.bridge_vlan_aware ? ' (VLAN aware)' : ''}</option>)}</select></Field>
          <Field label="VLAN ID" hint={f.parent && f.vlanId ? <>Creates <span className="mono">{f.parent}.{f.vlanId}</span></> : '1–4094'}><input className="input" type="number" min={1} max={4094} value={f.vlanId} onChange={(e) => set({ vlanId: e.target.value })} autoFocus /></Field>
        </>}
        <Field label="IPv4/CIDR" hint="Leave empty for no address on the node"><input className="input mono" value={f.cidr} placeholder="10.0.0.5/24" onChange={(e) => set({ cidr: e.target.value })} /></Field>
        <Field label="Gateway" hint="Only one interface per node should have one"><input className="input mono" value={f.gateway} placeholder="10.0.0.1" onChange={(e) => set({ gateway: e.target.value })} /></Field>
        {type === 'bridge' && <Field label="Bridge ports" hint={freePorts.length ? <>Free: {freePorts.map((p) => p.iface).join(', ')}. Space-separated; empty for an internal-only bridge.</> : 'Space-separated; empty for an internal-only bridge'} full>
          <input className="input mono" value={f.ports} placeholder={freePorts[0]?.iface || 'eno2'} onChange={(e) => set({ ports: e.target.value })} />
        </Field>}
        <Field label="Comment" full><input className="input" value={f.comments} onChange={(e) => set({ comments: e.target.value })} placeholder="e.g. IoT VLANs" /></Field>
        <div className="full stack" style={{ gap: 8 }}>
          {type === 'bridge' && <label className="check"><input type="checkbox" checked={f.vlanAware} onChange={(e) => set({ vlanAware: e.target.checked })} />VLAN aware (guests can use VLAN tags on this bridge)</label>}
          <label className="check"><input type="checkbox" checked={f.autostart} onChange={(e) => set({ autostart: e.target.checked })} />Start at boot</label>
        </div>
      </div>
      {holdsNodeAddress && <div style={{ marginTop: 12 }}><Callout tone="warn">This interface carries {node}'s address and gateway. A wrong change here can cut off access to the node, Pylon and Proxmox included, once applied.</Callout></div>}
      {err && <div style={{ marginTop: 12 }}><Callout tone="err">{err}</Callout></div>}
      <div className="small muted" style={{ marginTop: 12 }}>Saved changes wait until you click <b>Apply configuration</b>, like in Proxmox.</div>
    </Modal>
  )
}
