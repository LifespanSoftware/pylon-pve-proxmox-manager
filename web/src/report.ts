/** Sends errors the web app hits to Pylon's error log (System → Errors). */

const sent = new Set<string>()
let count = 0

export function reportError(err: unknown, extra = '') {
  try {
    const e = err instanceof Error ? err : new Error(typeof err === 'string' ? err : JSON.stringify(err))
    const message = (e.name && e.name !== 'Error' ? e.name + ': ' : '') + (e.message || 'unknown error') + (extra ? ' ' + extra : '')
    const key = message + '\n' + (e.stack || '').split('\n').slice(0, 3).join('\n')
    // Once per page load for each error, and at most 10 in all.
    if (sent.has(key) || count >= 10) return
    sent.add(key)
    count++
    void fetch('/api/errors/client', {
      method: 'POST', credentials: 'same-origin', keepalive: true,
      headers: { 'Content-Type': 'application/json', 'X-Pylon': '1' },
      body: JSON.stringify({ message, stack: e.stack || '', page: (location.hash.split('?')[0] || '#/').replace(/\/[0-9a-f]{6,}|\/\d+/g, '/{id}'), userAgent: navigator.userAgent }),
    }).catch(() => { /* signed out, or Pylon is restarting */ })
  } catch { /* never let reporting break the page */ }
}

export function installErrorReporting() {
  window.addEventListener('error', (ev) => {
    // Resource load failures (a blocked image) have no error object; skip them.
    if (ev.error) reportError(ev.error)
    else if (ev.message && ev.filename) reportError(new Error(`${ev.message} (${ev.filename}:${ev.lineno}:${ev.colno})`))
  })
  window.addEventListener('unhandledrejection', (ev) => {
    const r = ev.reason
    // Failed API calls are shown to the person already; only report real faults.
    if (r && typeof r === 'object' && 'status' in r) return
    reportError(r)
  })
}
