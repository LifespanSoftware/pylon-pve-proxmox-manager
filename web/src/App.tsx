import { createContext, useContext, useEffect, useState } from 'react'
import { Activity, ArchiveRestore, Bot, Bug, CalendarClock, ChevronRight, ClipboardCheck, CloudUpload, Construction, Database, Disc3, History, Eraser, EthernetPort, ServerCog, HardDrive, LayoutDashboard, ListChecks, CircleArrowUp, LogOut, Moon, Network, PartyPopper, RefreshCw, Rocket, ScrollText, Server, Users as UsersIcon, X, Settings as Cog, Sun, Zap } from 'lucide-react'
import { api, featureOn, Me, Resource, setMaintenanceHandler, setUnauthorizedHandler, pve, UpdateStatus } from './api'
import { Spinner, usePoll } from './ui'
import { ASK_UPDATE_KEY, BANNER_HIDDEN_KEY, updateBanner } from './updateBanner'
import Login from './pages/Login'
import Dashboard from './pages/Dashboard'
import Guests from './pages/Guests'
import Storage from './pages/Storage'
import Tasks from './pages/Tasks'
import Backups from './pages/Backups'
import Settings from './pages/Settings'
import Audit from './pages/Audit'
import Users from './pages/Users'
import Nodes from './pages/Nodes'
import Updates from './pages/Updates'
import Cleanup from './pages/Cleanup'
import NetworkPage from './pages/Network'
import Library from './pages/Library'
import HostConfig from './pages/HostConfig'
import Changelog from './pages/Changelog'
import Connector from './pages/Connector'
import Connect from './pages/Connect'
import Errors from './pages/Errors'
import Scheduled from './pages/Scheduled'
import Checklist from './pages/Checklist'
import Invite from './pages/Invite'
import Bell from './Bell'

export const MeCtx = createContext<Me>({ user: '', admin: false, rights: { backup: false, restore: false, configure: false, audit: false, users: false }, role: '', privileges: [], node: '', version: '', demo: false })
export const useMe = () => useContext(MeCtx)
/** Re-reads /api/me, after a change to features or maintenance mode. */
export const RefreshMeCtx = createContext<() => void>(() => {})
export const useRefreshMe = () => useContext(RefreshMeCtx)

/** Cluster resources are shared by most pages; poll once at the top. */
export const ResCtx = createContext<{ resources: Resource[]; reload: () => void }>({ resources: [], reload: () => {} })
export const useResources = () => useContext(ResCtx)

export function useRoute(): [string[], (to: string) => void] {
  const parse = () => (location.hash.replace(/^#\/?/, '') || 'dashboard').split('/')
  const [r, setR] = useState(parse)
  useEffect(() => {
    const f = () => setR(parse())
    window.addEventListener('hashchange', f)
    return () => window.removeEventListener('hashchange', f)
  }, [])
  return [r, (to: string) => (location.hash = '/' + to)]
}

function useTheme(): [string, () => void] {
  const [t, setT] = useState(() => {
    try { return localStorage.getItem('pylon-theme') || '' } catch { return '' }
  })
  useEffect(() => {
    if (t) document.documentElement.dataset.theme = t
    else delete document.documentElement.dataset.theme
  }, [t])
  const isDark = t ? t === 'dark' : matchMedia('(prefers-color-scheme: dark)').matches
  return [isDark ? 'dark' : 'light', () => {
    const next = isDark ? 'light' : 'dark'
    setT(next)
    try { localStorage.setItem('pylon-theme', next) } catch { /* private mode */ }
  }]
}

/** Tells this browser once that Pylon's version changed since its last visit. */
/** The update-available bar's state for admins, hidden per release in this browser. */
function useUpdateBar(upd: UpdateStatus | null | undefined, admin: boolean) {
  const [hidden, setHidden] = useState<string | null>(() => { try { return localStorage.getItem(BANNER_HIDDEN_KEY) } catch { return null } })
  const banner = admin ? updateBanner(upd, hidden) : null
  const hide = () => {
    if (!banner) return
    try { localStorage.setItem(BANNER_HIDDEN_KEY, banner.key) } catch { /* private mode: hidden until the page closes */ }
    setHidden(banner.key)
  }
  return { banner, hide }
}

function useJustUpdated(version: string) {
  const key = 'pylon-seen-version'
  const [from] = useState(() => { try { return localStorage.getItem(key) || '' } catch { return '' } })
  const [hidden, setHidden] = useState(false)
  useEffect(() => {
    // First visit: remember the version without announcing anything.
    if (!from) { try { localStorage.setItem(key, version) } catch { /* private mode */ } }
  }, [from, version])
  const dismiss = () => { setHidden(true); try { localStorage.setItem(key, version) } catch { /* private mode */ } }
  return { show: !hidden && !!from && from !== version && version !== 'dev', from, dismiss }
}

const NAV = [
  { section: 'Datacenter' },
  { id: 'dashboard', label: 'Overview', icon: LayoutDashboard },
  { id: 'guests', label: 'Virtual machines', icon: Server, count: 'guests' },
  { id: 'storage', label: 'Storage', icon: HardDrive },
  { id: 'network', label: 'Network', icon: EthernetPort },
  { id: 'tasks', label: 'Tasks', icon: Activity },
  { id: 'nodes', label: 'Nodes', icon: Network },
  { section: 'Protection' },
  { id: 'backups', label: 'Backups', icon: CloudUpload },
  { id: 'backups/snapshots', label: 'Restore', icon: ArchiveRestore },
  { id: 'backups/history', label: 'Backup history', icon: ListChecks },
  { id: 'library', label: 'ISO library', icon: Disc3, feature: 'library' },
  { id: 'hostconfig', label: 'Host config', icon: ServerCog },
  { section: 'System' },
  { id: 'users', label: 'Users', icon: UsersIcon, right: 'users' },
  { id: 'audit', label: 'Audit log', icon: ScrollText, right: 'audit' },
  { id: 'errors', label: 'Errors', icon: Bug, right: 'audit', count: 'errors' },
  { id: 'scheduled', label: 'Scheduled jobs', icon: CalendarClock },
  { id: 'cleanup', label: 'Host cleanup', icon: Eraser, right: 'configure', feature: 'cleanup' },
  { id: 'connector', label: 'Claude connector', icon: Bot, right: 'configure' },
  { id: 'updates', label: 'Updates', icon: CircleArrowUp },
  { id: 'changelog', label: 'Changelog', icon: History },
  { id: 'checklist', label: 'Checklist', icon: ClipboardCheck },
  { id: 'settings', label: 'Settings', icon: Cog },
] as const

const TITLES: Record<string, string> = { dashboard: 'Overview', guests: 'Virtual machines', storage: 'Storage', tasks: 'Tasks', backups: 'Backups', settings: 'Settings', audit: 'Audit log', users: 'Users', nodes: 'Nodes', updates: 'Updates', cleanup: 'Host cleanup', network: 'Network', library: 'ISO & template library', hostconfig: 'Host config backup', changelog: 'Changelog', connector: 'Claude connector', connect: 'Connect Claude', errors: 'Errors', scheduled: 'Scheduled jobs', checklist: 'Daily checklist' }

export default function App() {
  const [me, setMe] = useState<Me | null | undefined>(undefined)
  const [maintenance, setMaintenance] = useState('')
  const [route, go] = useRoute()
  const [theme, toggleTheme] = useTheme()

  useEffect(() => {
    setUnauthorizedHandler(() => setMe(null))
    setMaintenanceHandler((msg) => setMaintenance(msg))
    api<Me>('/api/me').then(setMe).catch(() => setMe(null))
  }, [])
  const logout = async () => { await api('/api/logout', { method: 'POST' }).catch(() => {}); setMaintenance(''); setMe(null) }

  // An invite link works signed in or not.
  if (route[0] === 'invite' && route[1]) return <Invite token={route[1]} />
  if (maintenance) return <MaintenanceScreen message={maintenance} onLogout={logout} onRetry={() => { setMaintenance(''); api<Me>('/api/me').then(setMe).catch(() => {}) }} />
  if (me === undefined) return <div style={{ display: 'grid', placeItems: 'center', height: '100%' }}><Spinner /></div>
  if (me === null) return <Login onLogin={() => api<Me>('/api/me').then(setMe)} />

  return (
    <MeCtx.Provider value={me}>
      <RefreshMeCtx.Provider value={() => { api<Me>('/api/me').then(setMe).catch(() => {}) }}>
        <Shell route={route} go={go} theme={theme} toggleTheme={toggleTheme} onLogout={logout} />
      </RefreshMeCtx.Provider>
    </MeCtx.Provider>
  )
}

/** What non-admins see while an admin has Pylon in maintenance mode. */
function MaintenanceScreen({ message, onLogout, onRetry }: { message: string; onLogout: () => void; onRetry: () => void }) {
  return (
    <div style={{ display: 'grid', placeItems: 'center', minHeight: '100%', padding: 16, background: 'var(--bg)' }}>
      <div className="card" style={{ maxWidth: 480, width: '100%', padding: 28 }}>
        <div className="stack" style={{ gap: 14 }}>
          <Construction size={28} color="var(--warn)" />
          <h1 style={{ fontSize: 20, margin: 0 }}>Pylon is in maintenance</h1>
          <p style={{ margin: 0 }}>{message}</p>
          <p className="small muted" style={{ margin: 0 }}>Backups keep running on their schedules. Only administrators can use Pylon until the maintenance is over.</p>
          <div className="row">
            <button className="btn primary" onClick={onRetry}><RefreshCw size={15} />Try again</button>
            <button className="btn" onClick={onLogout}><LogOut size={15} />Sign out</button>
          </div>
        </div>
      </div>
    </div>
  )
}

function Shell({ route, go, theme, toggleTheme, onLogout }: { route: string[]; go: (to: string) => void; theme: string; toggleTheme: () => void; onLogout: () => void }) {
  const me = useMe()
  const res = usePoll(() => pve<Resource[]>('/cluster/resources'), 5000)
  const upd = usePoll(() => api<UpdateStatus>('/api/updates'), 15 * 60 * 1000)
  const errs = usePoll(() => (me.rights.audit ? api<{ open: number }>('/api/errors?count=1') : Promise.resolve({ open: 0 })), 60 * 1000)
  const justUpdated = useJustUpdated(me.version)
  const updateBar = useUpdateBar(upd.data, me.admin)
  const resources = res.data || []
  const guestCount = resources.filter((r) => (r.type === 'qemu' || r.type === 'lxc') && !r.template).length
  const page = route[0]
  const current = route.join('/')
  useEffect(() => { if ((page === 'updates' || page === 'changelog') && justUpdated.show) justUpdated.dismiss() }, [page, justUpdated.show])

  const isActive = (id: string) => {
    if (id === 'backups') return page === 'backups' && (!route[1] || route[1] === 'jobs' || route[1] === 'targets')
    return current === id || (id === page && !id.includes('/'))
  }

  let body
  switch (page) {
    case 'guests': body = <Guests selected={route[1]} go={go} />; break
    case 'storage': body = <Storage />; break
    case 'network': body = <NetworkPage />; break
    case 'library': body = featureOn(me, 'library') ? <Library go={go} /> : <Dashboard go={go} />; break
    case 'hostconfig': body = <HostConfig go={go} />; break
    case 'tasks': body = <Tasks />; break
    case 'backups': body = <Backups tab={route[1] || 'jobs'} go={go} />; break
    case 'settings': body = <Settings tab={route[1] || 'general'} go={go} />; break
    case 'nodes': body = <Nodes />; break
    case 'updates': body = <Updates />; break
    case 'changelog': body = <Changelog />; break
    case 'connector': body = me.rights.configure ? <Connector /> : <Dashboard go={go} />; break
    case 'connect': body = <Connect id={route[1] || ''} />; break
    case 'cleanup': body = me.rights.configure && featureOn(me, 'cleanup') ? <Cleanup /> : <Dashboard go={go} />; break
    case 'users': body = me.rights.users ? <Users /> : <Dashboard go={go} />; break
    case 'audit': body = me.rights.audit ? <Audit /> : <Dashboard go={go} />; break
    case 'errors': body = me.rights.audit ? <Errors /> : <Dashboard go={go} />; break
    case 'scheduled': body = <Scheduled go={go} />; break
    case 'checklist': body = <Checklist />; break
    default: body = <Dashboard go={go} />
  }

  return (
    <ResCtx.Provider value={{ resources, reload: res.reload }}>
      <div className="app">
        <nav className="sidebar" aria-label="Main">
          <div className="brand">
            <div className="brand-mark"><Zap size={17} color="#fff" /></div>
            <div>Pylon<small>for Proxmox VE</small></div>
          </div>
          <div className="nav-scroll">
          {NAV.filter((n) => (!('right' in n) || me.rights[n.right]) && (!('feature' in n) || featureOn(me, n.feature))).map((n, i) =>
            'section' in n ? (
              <div className="nav-section" key={i}>{n.section}</div>
            ) : (
              <button key={n.id} className={`nav-item ${isActive(n.id) ? 'active' : ''}`} onClick={() => go(n.id)}>
                <n.icon size={17} />
                {n.label}
                {'count' in n && n.count === 'guests' && guestCount > 0 && <span className="count">{guestCount}</span>}
                {'count' in n && n.count === 'errors' && (errs.data?.open || 0) > 0 && <span className="count" title="Open errors" style={{ background: 'var(--err-soft)', color: 'var(--err)' }}>{errs.data!.open}</span>}
              </button>
            ),
          )}
          </div>
          <div className="sidebar-foot">
            <button className="nav-item" onClick={toggleTheme}>{theme === 'dark' ? <Sun size={17} /> : <Moon size={17} />}{theme === 'dark' ? 'Light mode' : 'Dark mode'}</button>
            <div className="user-chip">
              <div className="avatar">{me.user.slice(0, 1).toUpperCase()}</div>
              <div style={{ minWidth: 0, flex: 1 }}>
                <div className="ellipsis" style={{ fontSize: 13, fontWeight: 600 }}>{me.user}</div>
                <div style={{ fontSize: 11.5, color: '#717892' }}>{me.role || 'User'} · {me.node}</div>
              </div>
              <button className="btn ghost icon sm" style={{ color: 'inherit' }} onClick={onLogout} title="Log out" aria-label="Log out"><LogOut size={15} /></button>
            </div>
          </div>
        </nav>
        <div className="main">
          <header className="topbar">
            <div className="crumbs">
              <Database size={15} />
              <span>Datacenter</span>
              <ChevronRight size={14} />
              <b>{TITLES[page] || 'Overview'}</b>
            </div>
            <div className="spacer" />
            {me.demo && <span className="badge accent">Demo mode · simulated cluster</span>}
            {upd.data?.updateAvailable && (
              <button className="badge accent" style={{ cursor: 'pointer', border: 0 }} onClick={() => go('updates')} title="See what's new and update">
                <CircleArrowUp size={12} />Update available: {upd.data.latest?.tag}
              </button>
            )}
            {upd.data?.running && <span className="badge info"><Spinner />Updating Pylon…</span>}
            {res.error && <span className="badge err">Proxmox unreachable</span>}
            <Bell go={go} />
            {(() => { const n = resources.filter((r) => r.type === 'node' && r.status === 'online').length; return <span className="badge"><span className="dot ok" />{n} node{n === 1 ? '' : 's'} online</span> })()}
          </header>
          {updateBar.banner && (
            <div className="upbar" role="status" aria-live="polite">
              <Rocket size={17} aria-hidden="true" />
              <div className="upbar-text">
                <b>Update available: {updateBar.banner.newVersion}</b> (you have {updateBar.banner.currentVersion})
                {updateBar.banner.whatsNew && <span className="upbar-news">{updateBar.banner.whatsNew}</span>}
              </div>
              <div className="upbar-actions">
                {updateBar.banner.canInstall && me.rights.configure && (
                  <button className="btn sm upbar-go" onClick={() => { try { sessionStorage.setItem(ASK_UPDATE_KEY, updateBar.banner!.key) } catch { /* the Updates page still opens */ } go('updates') }}>Update now</button>
                )}
                <button className="btn sm upbar-more" onClick={() => go('updates')}>See what's new</button>
                <button className="btn ghost icon sm upbar-hide" onClick={updateBar.hide} aria-label={`Hide until the release after ${updateBar.banner.newVersion}`} title="Hide until the next release"><X size={15} /></button>
              </div>
            </div>
          )}
          {me.maintenance && (
            <div className="callout warn" style={{ margin: '12px 24px 0', alignItems: 'center' }}>
              <Construction size={17} color="var(--warn)" />
              <div style={{ flex: 1 }}><b>Maintenance mode is on.</b> Only administrators can use Pylon. <a href="#/settings/features">Turn it off</a></div>
            </div>
          )}
          {justUpdated.show && page !== 'updates' && page !== 'changelog' && (
            <div className="callout info" style={{ margin: '12px 24px 0', alignItems: 'center' }}>
              <PartyPopper size={17} color="var(--info)" />
              <div style={{ flex: 1 }}>Pylon was updated to <b>{me.version}</b>{justUpdated.from ? <> (from {justUpdated.from})</> : null}. <a href="#/changelog" onClick={justUpdated.dismiss}>See what's new</a></div>
              <button className="btn ghost icon sm" aria-label="Dismiss" onClick={justUpdated.dismiss}><X size={15} /></button>
            </div>
          )}
          <main className="content">{body}</main>
        </div>
      </div>
    </ResCtx.Provider>
  )
}
