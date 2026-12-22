import { mkdirSync, readFileSync, statSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { expect, showView, test, type Session } from './fixtures'

/** The first byte of a frame that carries a save (FrameType.FileWrite, app/utils/protocol.ts). */
const FILE_WRITE = 0x08

// Ctrl+S with the editor folded to its strip (#1311): the editor is not mounted then, and a save would write the file's old text and
// drop the unsaved edits. Nothing is written, the page says why, and the edits are there when the editor comes back.
test('Ctrl+S on a folded editor writes nothing, says why, and keeps the unsaved edits', async ({ page, api, state }) => {
  const cwd = join(state.root, 'folded-save')
  mkdirSync(cwd, { recursive: true })
  const file = join(cwd, 'notes.txt')
  writeFileSync(file, 'alpha\nbeta\n')
  // A wrong save here writes the text the file already has, so the file alone would not show it: the saves the page sends are counted.
  let writes = 0
  page.on('websocket', (ws) => ws.on('framesent', (f) => { if (typeof f.payload !== 'string' && f.payload[0] === FILE_WRITE) writes++ }))
  const s = await api.ok<Session>('POST', '/api/sessions', { agentId: 'claude', name: 'e2e folded save', cwd })
  try {
    await page.goto(`/sessions/${s.id}`)
    await showView(page, 'explorer')
    await page.locator(`[data-file-node="${file}"]`).click({ timeout: 30_000 })
    const area = page.locator('[data-editor-area]')
    const lines = area.locator('.monaco-editor .view-lines')
    const dot = area.locator('[data-editor-dirty]')
    const said = page.locator('[data-line="page"] [data-line-left="failure"]')
    await expect(lines).toContainText('beta', { timeout: 30_000 })
    await lines.click()
    await page.keyboard.press('Control+End')
    await page.keyboard.type('gamma')
    await expect(lines).toContainText('gamma')
    await expect(dot).toHaveCount(1)
    const before = statSync(file)

    // Folded, the focus on the strip: Ctrl+S sends no save, and the page says why in the palette's words.
    await area.locator('[data-editor-fold]').click()
    await expect(area).toHaveAttribute('data-editor-area', 'folded')
    const unfold = area.locator('[data-editor-unfold]')
    await unfold.focus()
    await expect(unfold).toBeFocused()
    await page.keyboard.press('Control+s')
    await expect.poll(async () => writes + (await said.count()), { message: 'the key was answered: a save sent, or words said' }).toBeGreaterThan(0)
    expect(writes, 'no save is sent while the editor is folded').toBe(0)
    await expect(said).toContainText('Bring the editor back first (T)')
    await expect(dot).toHaveCount(1)

    // Back: the edits are there, still unsaved, and the file was not touched.
    await unfold.click()
    await expect(area).toHaveAttribute('data-editor-area', 'open')
    await expect(lines).toContainText('gamma', { timeout: 30_000 })
    await expect(dot).toHaveCount(1)
    const after = statSync(file)
    expect([after.ino, after.mtimeMs], 'the file was not written').toEqual([before.ino, before.mtimeMs])

    // Open, Ctrl+S saves as ever.
    await lines.click()
    await page.keyboard.press('Control+s')
    await expect(area.locator('[data-editor-saved]')).toBeVisible()
    await expect(dot).toHaveCount(0)
    expect(readFileSync(file, 'utf8')).toBe('alpha\nbeta\ngamma')
    expect(writes, 'the count above sees a save').toBeGreaterThan(0)
  } finally {
    await api.stopSession(s.id)
  }
})
