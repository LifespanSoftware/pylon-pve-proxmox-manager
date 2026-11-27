import { HardDrive } from 'lucide-react'
import { useResources } from '../App'
import { bytes, Card, Empty, Meter, pct, StatusBadge } from '../ui'

export default function Storage() {
  const { resources } = useResources()
  const list = resources.filter((r) => r.type === 'storage').sort((a, b) => a.node.localeCompare(b.node) || (a.storage || '').localeCompare(b.storage || ''))
  return (
    <div className="stack">
      <div className="page-head"><div><h1>Storage</h1><p>Every storage pool, per node</p></div></div>
      <Card flush>
        {!list.length ? <Empty icon={<HardDrive size={20} />} title="No storage found" /> : (
          <table className="table">
            <thead><tr><th>Storage</th><th>Node</th><th>Type</th><th>Content</th><th>Status</th><th style={{ width: 260 }}>Usage</th></tr></thead>
            <tbody>
              {list.map((s) => (
                <tr key={s.id}>
                  <td><div className="guest-name"><div className="guest-icon"><HardDrive size={15} /></div>{s.storage}{s.shared ? <span className="tag">shared</span> : null}</div></td>
                  <td className="muted">{s.node}</td>
                  <td className="mono muted">{s.plugintype}</td>
                  <td className="small muted">{(s.content || '').split(',').join(', ')}</td>
                  <td><StatusBadge status={s.status} /></td>
                  <td><Meter value={pct(s.disk, s.maxdisk)} label={`${pct(s.disk, s.maxdisk).toFixed(0)}%`} detail={`${bytes(s.disk)} / ${bytes(s.maxdisk)}`} /></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </Card>
    </div>
  )
}
