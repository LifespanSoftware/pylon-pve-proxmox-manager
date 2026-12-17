import type { UpdateStatus } from './api'

/**
 * The update-available bar (knowledge-bank ADMIN_STANDARD.md "Update available banner"): when a newer release is
 * waiting, every page shows admins a bright bar with both versions and one line of what's new. It can be hidden for
 * that version only; the next release brings it back. Pure.
 */
export interface BannerState { key: string; newVersion: string; currentVersion: string; whatsNew: string; canInstall: boolean }

export const BANNER_HIDDEN_KEY = 'pylon.updateBannerHidden'
/** Set by the bar's Update now; the Updates page asks once to install when it sees it. */
export const ASK_UPDATE_KEY = 'pylon.askUpdate'

/** The first real line of a release's notes: a bullet or sentence, without Markdown, headings or "Before you upgrade". */
export function whatsNewLine(notes: string | undefined): string {
  for (const raw of (notes || '').split('\n')) {
    const line = raw.trim()
    if (!line || line.startsWith('#') || /^[-*_]{3,}$/.test(line)) continue
    const text = line.replace(/^[-*]\s+/, '').replace(/\*\*|__|`/g, '').replace(/\[([^\]]+)\]\([^)]*\)/g, '$1').trim()
    if (text) return text.length > 140 ? `${text.slice(0, 137)}…` : text
  }
  return ''
}

/** The bar to show, or null: nothing newer, an update running, or hidden for this release. */
export function updateBanner(s: UpdateStatus | null | undefined, hiddenFor: string | null): BannerState | null {
  if (!s?.updateAvailable || !s.latest?.tag || s.running) return null
  if (hiddenFor === s.latest.tag) return null
  return { key: s.latest.tag, newVersion: s.latest.tag, currentVersion: s.current, whatsNew: whatsNewLine(s.latest.notes), canInstall: s.managed }
}
