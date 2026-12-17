// Run with `npm test` (Node 22.6 or later, which reads TypeScript by itself).
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { updateBanner, whatsNewLine } from '../src/updateBanner.ts'
import type { UpdateStatus } from '../src/api.ts'

const status = (over: Partial<UpdateStatus> = {}): UpdateStatus => ({
  current: 'v0.8.1', release: true, updateAvailable: true, managed: true, running: false, nodes: [],
  latest: { tag: 'v0.8.2', name: 'v0.8.2', url: 'https://github.com/x/y/releases/tag/v0.8.2', published: '2026-12-17T00:00:00Z',
    notes: '### Added\n\n- **Update available bar** on every page for admins, with\n  Update now.\n' },
  ...over,
})

test('shows both versions, the first line of the notes and Update now on an install.sh install', () => {
  assert.deepEqual(updateBanner(status(), null), { key: 'v0.8.2', newVersion: 'v0.8.2', currentVersion: 'v0.8.1', whatsNew: 'Update available bar on every page for admins, with', canInstall: true })
  assert.equal(updateBanner(status({ managed: false }), null)?.canInstall, false)
})

test('shows nothing without a newer release, while one installs, or when hidden for it', () => {
  assert.equal(updateBanner(null, null), null)
  assert.equal(updateBanner(status({ updateAvailable: false }), null), null)
  assert.equal(updateBanner(status({ running: true }), null), null)
  assert.equal(updateBanner(status(), 'v0.8.2'), null)
  assert.equal(updateBanner(status({ latest: { ...status().latest!, tag: 'v0.8.3' } }), 'v0.8.2')?.newVersion, 'v0.8.3')
})

test('the line of what is new skips headings and shortens long lines', () => {
  assert.equal(whatsNewLine(''), '')
  assert.equal(whatsNewLine('## Before you upgrade\n---\nRead [this](https://x) first'), 'Read this first')
  assert.equal(whatsNewLine('- ' + 'x'.repeat(200)).length, 138)
})
