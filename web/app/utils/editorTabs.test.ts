import { describe, expect, it } from 'vitest'
import { activateTab, closeAllTabs, closeTab, closingSaveTarget, cycleTab, editorHeight, emptyTabs, fileTabs, openPreview, openShell, openTab, pressShell, readSplit, restoreTabs, SHELL_TAB_ID, shellShows, SPLIT_DEFAULT, SPLIT_KEY, tabsToClose, tabTitle, takeFocus, takeLine, toggleCollapse, toggleFold, togglePreview, withShell, writeSplit } from './editorTabs'

describe('the editor tabs', () => {
  it('opens one tab per file, brings an open one to the front at the line asked for, and unfolds', () => {
    let s = openTab(emptyTabs(), 'file', '/r/internal/api/users.go', 14)
    expect(s.tabs.map((t) => t.title)).toEqual(['users.go'])
    expect(s.active).toBe('file:/r/internal/api/users.go')
    s = openTab(s, 'file', '/r/README.md')
    s = toggleFold(s)
    expect(s.folded).toBe(true)
    s = openTab(s, 'file', '/r/internal/api/users.go', 20)
    expect(s.tabs).toHaveLength(2)
    expect(s.active).toBe('file:/r/internal/api/users.go')
    expect(s.tabs[0]!.line).toBe(20)
    expect(s.folded).toBe(false)
    expect(takeLine(s, s.active!).tabs[0]!.line).toBeUndefined()
    const d = openTab(emptyTabs(), 'diff', '/r/a.go', undefined, { status: 'M', added: 3, removed: 1, against: 'working directory vs HEAD' })
    expect(d.tabs[0]).toMatchObject({ id: 'diff:/r/a.go', kind: 'diff', title: 'a.go', meta: { status: 'M', added: 3, removed: 1 } })
    expect(openTab(d, 'diff', '/r/a.go').tabs[0]!.meta?.added).toBe(3)
    expect(tabTitle('url', 'http://localhost:3000/v1/users?limit=5')).toBe('localhost:3000')
    expect(tabTitle('url', 'not a url')).toBe('not a url')
  })

  it('closes a tab and gives its place to the next one, else the one before; the last close empties the area', () => {
    let s = openTab(openTab(openTab(emptyTabs(), 'file', '/a'), 'file', '/b'), 'file', '/c')
    s = activateTab(s, 'file:/b')
    s = closeTab(s, 'file:/b')
    expect(s.tabs.map((t) => t.path)).toEqual(['/a', '/c'])
    expect(s.active).toBe('file:/c')
    s = closeTab(s, 'file:/c')
    expect(s.active).toBe('file:/a')
    s = closeTab(s, 'file:/zzz')
    expect(s.tabs).toHaveLength(1)
    s = closeTab(s, 'file:/a')
    expect(s).toEqual(emptyTabs())
    expect(closeAllTabs()).toEqual(emptyTabs())
    expect(activateTab(s, 'file:/nope')).toBe(s)
  })

  it('cycles with Ctrl+Tab round the end, both ways', () => {
    let s = openTab(openTab(openTab(emptyTabs(), 'file', '/a'), 'file', '/b'), 'file', '/c')
    s = cycleTab(s)
    expect(s.active).toBe('file:/a')
    s = cycleTab(s, -1)
    expect(s.active).toBe('file:/c')
    expect(cycleTab(openTab(emptyTabs(), 'file', '/a')).active).toBe('file:/a')
    expect(toggleFold(emptyTabs()).folded).toBe(false)
  })

  it('keeps the split per browser within its ends, and leaves the terminal its six lines', () => {
    const store = new Map<string, string>()
    const storage = { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => void store.set(k, v) }
    expect(readSplit(storage)).toBe(SPLIT_DEFAULT)
    writeSplit(storage, 0.95)
    expect(store.get(SPLIT_KEY)).toBe('0.85')
    writeSplit(storage, 0.05)
    expect(readSplit(storage)).toBe(0.2)
    expect(readSplit(null)).toBe(SPLIT_DEFAULT)
    // 900 px tall, 20 px lines, 60 px reserved: 60 % is 540 and fits; 85 % does not, the terminal keeps 120.
    expect(editorHeight(900, 0.6, 20, 60)).toBe(540)
    expect(editorHeight(900, 0.85, 20, 60)).toBe(720)
    expect(editorHeight(200, 0.6, 20, 60)).toBe(20)
  })
})

describe('the keymap setting', () => {
  it('reads nvim or default and writes what was chosen', async () => {
    const { readKeymap, writeKeymap, KEYMAP_KEY, nvimUnavailableWords } = await import('./editorTabs')
    const store = new Map<string, string>()
    const storage = { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => void store.set(k, v) }
    expect(readKeymap(storage)).toBe('default')
    writeKeymap(storage, 'nvim')
    expect(store.get(KEYMAP_KEY)).toBe('nvim')
    expect(readKeymap(storage)).toBe('nvim')
    store.set(KEYMAP_KEY, 'vim')
    expect(readKeymap(storage)).toBe('default')
    expect(readKeymap(null)).toBe('default')
    expect(readKeymap({ getItem: () => { throw new Error('no') } })).toBe('default')
    expect(nvimUnavailableWords({ welcome: true, nvim: true, fileEdit: true })).toBe('')
    expect(nvimUnavailableWords({ welcome: true, nvim: false, fileEdit: true, machine: 'lan-box' })).toBe('Neovim is not installed on lan-box')
    expect(nvimUnavailableWords({ welcome: true, nvim: true, fileEdit: false })).toMatch(/View only/)
    expect(nvimUnavailableWords({ welcome: false, nvim: true, fileEdit: true })).toBe('Not connected')
    // A link's controller may edit but gets no Neovim; the words say so, not "not installed".
    expect(nvimUnavailableWords({ welcome: true, nvim: false, fileEdit: true, ownerOnly: true, machine: 'lan-box' })).toMatch(/kept for the session's own window/)
  })

  it('says why a file the owner marked read only is not edited, and nothing for any other', async () => {
    const { fileReadOnlyWords } = await import('./editorTabs')
    expect(fileReadOnlyWords({ readOnly: true })).toMatch(/^Read only here: a repository's \.git/)
    expect(fileReadOnlyWords({ readOnly: false })).toBe('')
    expect(fileReadOnlyWords({})).toBe('')
    expect(fileReadOnlyWords(undefined)).toBe('')
    expect(fileReadOnlyWords(null)).toBe('')
  })

  it('says why a file was refused: viewing off, git\'s files for controllers, or files for controllers', async () => {
    const { refusedWords } = await import('./editorTabs')
    expect(refusedWords('file viewing is disabled').title).toBe('File viewing is off for this session')
    const git = refusedWords("a repository's .git and git's settings and credentials are for controllers")
    expect(git.title).toBe("Git's files are for controllers")
    expect(git.words).toMatch(/view-only link does not open them/)
    expect(git.icon).toBe('i-lucide-key-round')
    expect(refusedWords('file viewing requires the control role').title).toBe('Files are for controllers on this session')
    expect(refusedWords('').title).toBe('Files are for controllers on this session')
  })
})

describe('a commit\'s diff tab', () => {
  it('is its own tab per commit, named by the short id', () => {
    let st = openTab(emptyTabs(), 'diff', '/r/users.go', undefined, { status: 'M' })
    st = openTab(st, 'diff', '/r/users.go', undefined, { status: 'M', rev: 'a'.repeat(40), short: 'aaaaaaa', base: 'b'.repeat(40) })
    st = openTab(st, 'diff', '/r/users.go', undefined, { status: 'M', rev: 'c'.repeat(40) })
    expect(st.tabs.map((t) => t.id)).toEqual(['diff:/r/users.go', `diff@${'a'.repeat(40)}:/r/users.go`, `diff@${'c'.repeat(40)}:/r/users.go`])
    expect(st.tabs.map((t) => t.title)).toEqual(['users.go', 'aaaaaaa users.go', 'ccccccc users.go'])
    st = openTab(st, 'diff', '/r/users.go', undefined, { status: 'M', rev: 'a'.repeat(40), short: 'aaaaaaa' })
    expect(st.tabs).toHaveLength(3)
    expect(st.active).toBe(`diff@${'a'.repeat(40)}:/r/users.go`)
  })
})

describe('the Markdown preview toggle', () => {
  it('shows one tab rendered, or its source again, and leaves the other tabs as they were', () => {
    let s = openTab(openTab(emptyTabs(), 'file', '/r/README.md'), 'file', '/r/docs/users.md')
    s = togglePreview(s, 'file:/r/README.md')
    expect(s.tabs.map((t) => !!t.preview)).toEqual([true, false])
    expect(s.active).toBe('file:/r/docs/users.md')
    s = togglePreview(s, 'file:/r/README.md')
    expect(s.tabs.map((t) => !!t.preview)).toEqual([false, false])
    expect(togglePreview(s, 'file:/nope').tabs.map((t) => !!t.preview)).toEqual([false, false])
  })
})

describe('Preview plan (#432)', () => {
  it('opens a new tab rendered and gives it the focus, the other tabs as they were, the editor unfolded, the terminal as it was', () => {
    let s = openTab(emptyTabs(), 'file', '/r/README.md')
    s = togglePreview(s, 'file:/r/README.md')
    s = openTab(s, 'file', '/r/main.go')
    s = toggleFold(s)
    s = openPreview(s, '/h/.claude/plans/plan.md')
    expect(s.tabs.map((t) => [t.path, !!t.preview, !!t.takeFocus])).toEqual([
      ['/r/README.md', true, false],
      ['/r/main.go', false, false],
      ['/h/.claude/plans/plan.md', true, true],
    ])
    expect(s.active).toBe('file:/h/.claude/plans/plan.md')
    expect(s.folded).toBe(false)
    expect(!!s.collapsed).toBe(false)
    // The focus is taken once.
    s = takeFocus(s, 'file:/h/.claude/plans/plan.md')
    expect(s.tabs.map((t) => !!t.takeFocus)).toEqual([false, false, false])
  })

  it('brings an open source tab to the front rendered, whatever it showed; a collapsed terminal stays collapsed', () => {
    let s = openTab(openTab(emptyTabs(), 'file', '/h/plan.md'), 'file', '/r/a.go')
    s = toggleCollapse(s)
    s = openPreview(s, '/h/plan.md')
    expect(s.tabs).toHaveLength(2)
    expect(s.active).toBe('file:/h/plan.md')
    expect(s.tabs.map((t) => !!t.preview)).toEqual([true, false])
    expect(s.collapsed).toBe(true)
    // Already rendered, it stays rendered: Preview plan never turns the preview off.
    expect(openPreview(s, '/h/plan.md').tabs[0]!.preview).toBe(true)
    // Open plan is as it was: the tab to the front, its preview untouched.
    expect(openTab(togglePreview(s, 'file:/h/plan.md'), 'file', '/h/plan.md').tabs[0]!.preview).toBe(false)
  })
})

describe("the terminal's collapse (#432)", () => {
  const two = (): TabsState => openTab(openTab(emptyTabs(), 'file', '/r/a.go'), 'file', '/r/b.go')

  it('is set by its button and cleared by the button again', () => {
    let s = two()
    expect(!!s.collapsed).toBe(false)
    s = toggleCollapse(s)
    expect(s.collapsed).toBe(true)
    expect(s.folded).toBe(false)
    s = toggleCollapse(s)
    expect(s.collapsed).toBe(false)
    // Nothing to collapse under with no tab open.
    expect(toggleCollapse(emptyTabs())).toEqual(emptyTabs())
  })

  it("lasts through opening, switching and closing tabs other than the last", () => {
    let s = toggleCollapse(two())
    s = openTab(s, 'file', '/r/c.go')
    s = activateTab(s, 'file:/r/a.go')
    s = cycleTab(s)
    s = closeTab(s, 'file:/r/c.go')
    expect(s.collapsed).toBe(true)
  })

  it("is cleared by T's fold, and a folded editor comes back to take the column as the terminal collapses", () => {
    let s = toggleFold(toggleCollapse(two()))
    expect(s.folded).toBe(true)
    expect(s.collapsed).toBe(false)
    s = toggleFold(s)
    expect(s.folded).toBe(false)
    expect(s.collapsed).toBe(false)
    s = toggleCollapse(toggleFold(s))
    expect(s.folded).toBe(false)
    expect(s.collapsed).toBe(true)
  })

  it("is cleared by the last tab's close and by closing all", () => {
    let s = toggleCollapse(two())
    s = closeTab(closeTab(s, 'file:/r/a.go'), 'file:/r/b.go')
    expect(s).toEqual(emptyTabs())
    expect(openTab(s, 'file', '/r/a.go').collapsed).toBeFalsy()
    expect(closeAllTabs().collapsed).toBeFalsy()
  })
})

describe("a tab's close menu (#330)", () => {
  const three = (): TabsState => openTab(openTab(openTab(emptyTabs(), 'file', '/r/a.go'), 'file', '/r/b.go'), 'file', '/r/c.go')
  const ids = (s: TabsState) => s.tabs.map((t) => t.id)

  it('names what each choice closes, in strip order', () => {
    const s = three()
    const [a, b, c] = ids(s) as [string, string, string]
    expect(tabsToClose(s, b, 'right')).toEqual([c])
    expect(tabsToClose(s, b, 'left')).toEqual([a])
    expect(tabsToClose(s, b, 'others')).toEqual([a, c])
    expect(tabsToClose(s, b, 'all')).toEqual([a, b, c])
    expect(tabsToClose(s, a, 'left')).toEqual([])
    expect(tabsToClose(s, c, 'right')).toEqual([])
    expect(tabsToClose(s, 'gone', 'others')).toEqual([])
    expect(tabsToClose(s, 'gone', 'all')).toEqual([a, b, c])
  })
})

describe('the Shell tab (#1188)', () => {
  const ids = (s: TabsState) => s.tabs.map((t) => t.id)

  it('is not made by an empty strip: the editor does not open until asked', () => {
    expect(withShell(emptyTabs(), true)).toEqual(emptyTabs())
  })

  it('opens the editor on it, first, from nothing or beside the files open; again, it is the same one', () => {
    let s = openShell(emptyTabs())
    expect(ids(s)).toEqual([SHELL_TAB_ID])
    expect(s.active).toBe(SHELL_TAB_ID)
    expect(s.tabs[0]).toMatchObject({ kind: 'shell', title: 'Shell', shown: true })
    s = openTab(emptyTabs(), 'file', '/r/a.go')
    s = toggleFold(s)
    s = openShell(s)
    expect(ids(s)).toEqual([SHELL_TAB_ID, 'file:/r/a.go'])
    expect(s.active).toBe(SHELL_TAB_ID)
    expect(s.folded).toBe(false)
    expect(ids(openShell(s))).toEqual(ids(s))
  })

  it('stands first in an editor opened for a file, and files open after it', () => {
    let s = withShell(openTab(emptyTabs(), 'file', '/r/a.go'), true)
    expect(ids(s)).toEqual([SHELL_TAB_ID, 'file:/r/a.go'])
    expect(s.active).toBe('file:/r/a.go')
    s = openTab(s, 'file', '/r/b.go')
    expect(ids(withShell(s, true))).toEqual([SHELL_TAB_ID, 'file:/r/a.go', 'file:/r/b.go'])
    expect(fileTabs(s).map((t) => t.id)).toEqual(['file:/r/a.go', 'file:/r/b.go'])
    // A merge of the tabs kept for the session that put it after the files: it is first again, as it was.
    const late = { ...s, tabs: [...fileTabs(s), { ...s.tabs[0]!, shown: true }] }
    expect(ids(withShell(late, true))).toEqual([SHELL_TAB_ID, 'file:/r/a.go', 'file:/r/b.go'])
    expect(withShell(late, true).tabs[0]!.shown).toBe(true)
  })

  it('is never closed by a tab\'s close, nor among what a tab\'s menu closes', () => {
    const s = withShell(openTab(openTab(emptyTabs(), 'file', '/r/a.go'), 'file', '/r/b.go'), true)
    expect(closeTab(s, SHELL_TAB_ID)).toBe(s)
    expect(tabsToClose(s, 'file:/r/a.go', 'all')).toEqual(['file:/r/a.go', 'file:/r/b.go'])
    expect(tabsToClose(s, 'file:/r/a.go', 'others')).toEqual(['file:/r/b.go'])
    expect(tabsToClose(s, 'file:/r/a.go', 'left')).toEqual([])
    expect(tabsToClose(s, 'file:/r/b.go', 'left')).toEqual(['file:/r/a.go'])
    expect(tabsToClose(s, SHELL_TAB_ID, 'right')).toEqual(['file:/r/a.go', 'file:/r/b.go'])
  })

  it('goes with the last file when it was never in front, as an editor opened for a file always closed; once shown it stays alone', () => {
    const one = withShell(openTab(emptyTabs(), 'file', '/r/a.go'), true)
    expect(closeTab(one, 'file:/r/a.go')).toEqual(emptyTabs())
    const shown = activateTab(activateTab(one, SHELL_TAB_ID), 'file:/r/a.go')
    const left = closeTab(shown, 'file:/r/a.go')
    expect(ids(left)).toEqual([SHELL_TAB_ID])
    expect(left.active).toBe(SHELL_TAB_ID)
    // Ctrl+Tab onto it shows it too.
    expect(cycleTab(one, -1).tabs[0]!.shown).toBe(true)
  })

  it('goes once the page offers no shell, and the editor with it when it held the Shell tab alone', () => {
    const s = activateTab(withShell(openTab(emptyTabs(), 'file', '/r/a.go'), true), SHELL_TAB_ID)
    const gone = withShell(s, false)
    expect(ids(gone)).toEqual(['file:/r/a.go'])
    expect(gone.active).toBe('file:/r/a.go')
    expect(withShell(openShell(emptyTabs()), false)).toEqual(emptyTabs())
    const none = openTab(emptyTabs(), 'file', '/r/a.go')
    expect(withShell(none, false)).toBe(none)
  })

  it('folds and comes back with the editor as files do', () => {
    let s = toggleFold(openShell(emptyTabs()))
    expect(s.folded).toBe(true)
    s = activateTab(s, SHELL_TAB_ID)
    expect(s.folded).toBe(false)
  })
})

describe('a press of Shell, a toggle (#1285)', () => {
  const A = 'file:/r/a.go'
  const B = 'file:/r/b.go'
  const LINK = 'url:http://127.0.0.1:5173/'
  const ids = (s: TabsState) => s.tabs.map((t) => t.id)
  /** The Shell first, a.go, then b.go in front. */
  const files = () => withShell(openTab(openTab(emptyTabs(), 'file', '/r/a.go'), 'file', '/r/b.go'), true)
  /** Every way a person brings the Shell to the front of an editor that holds its tab. */
  const ways: Array<[string, (s: TabsState) => TabsState]> = [
    ["the header's button, or More's item", pressShell],
    ["Ctrl+`, or the palette's row", openShell],
    ["a press of the Shell tab, or of the folded bar's Shell", (s) => openShell(activateTab(s, SHELL_TAB_ID))],
    ['Ctrl+Tab or Ctrl+Shift+Tab, the one that comes to it next', (s) => [cycleTab(s), cycleTab(s, -1)].find(shellShows)!],
  ]

  it('opens the editor on the Shell when there is no Shell tab yet, beside files open too', () => {
    expect(shellShows(emptyTabs())).toBe(false)
    for (const s of [emptyTabs(), openTab(emptyTabs(), 'file', '/r/a.go')]) {
      expect(pressShell(s)).toEqual(openShell(s))
      expect(shellShows(pressShell(s))).toBe(true)
    }
  })

  it('shows the Shell from behind a file and from a folded editor, whichever tab was in front', () => {
    for (const s of [files(), toggleFold(files()), toggleFold(openShell(files()))]) {
      expect(shellShows(s)).toBe(false)
      expect(pressShell(s)).toMatchObject({ active: SHELL_TAB_ID, folded: false })
    }
  })

  it('folds the editor that holds the Shell alone, and shows it again', () => {
    const alone = openShell(emptyTabs())
    // Alone too once the last file is closed, in front of the Shell or behind it.
    const closedInFront = closeTab(openTab(alone, 'file', '/r/a.go'), A)
    const closedBehind = closeTab(openShell(openTab(alone, 'file', '/r/a.go')), A)
    for (const s of [alone, toggleCollapse(alone), closedInFront, closedBehind]) {
      expect(ids(s)).toEqual([SHELL_TAB_ID])
      expect(shellShows(s)).toBe(true)
      const hidden = pressShell(s)
      expect(hidden).toMatchObject({ active: SHELL_TAB_ID, folded: true, collapsed: false })
      expect(shellShows(pressShell(hidden))).toBe(true)
    }
  })

  // [what is in front as the Shell comes over it, its id]
  const covered: Array<[string, TabsState, string]> = [
    ['a file', files(), B],
    ['a file not the last of the strip', activateTab(files(), A), A],
    ['a link', openTab(files(), 'url', 'http://127.0.0.1:5173/'), LINK],
    ['a diff', openTab(files(), 'diff', '/r/a.go', undefined, { status: 'M' }), 'diff:/r/a.go'],
  ]
  describe.each(ways)('the Shell in front by %s', (_, show) => {
    it.each(covered)('hidden, brings back %s it covered, the editor open and every tab kept', (_, before, id) => {
      const s = show(before)
      expect(shellShows(s)).toBe(true)
      const hidden = pressShell(s)
      expect(hidden).toMatchObject({ active: id, folded: false })
      expect(hidden.tabs).toEqual(s.tabs)
      expect(shellShows(pressShell(hidden))).toBe(true)
      // The terminal's collapse is as it was, as by a press of that tab.
      expect(pressShell(show(toggleCollapse(before)))).toMatchObject({ active: id, folded: false, collapsed: true })
    })

    it('hidden, folds again the editor that was folded, the tab parked in front still the one a T brings back', () => {
      const s = show(toggleFold(activateTab(files(), A)))
      expect(shellShows(s)).toBe(true)
      const hidden = pressShell(s)
      expect(hidden.folded).toBe(true)
      expect(ids(hidden)).toEqual([SHELL_TAB_ID, A, B])
      expect(toggleFold(hidden)).toMatchObject({ active: A, folded: false })
    })
  })

  it('T, or the terminal collapsed, brings a folded editor back on the Shell its strip had in front: hidden, it folds again', () => {
    const parked = toggleFold(openShell(files()))
    expect(parked).toMatchObject({ active: SHELL_TAB_ID, folded: true })
    for (const s of [toggleFold(parked), toggleCollapse(parked), pressShell(parked)]) {
      expect(shellShows(s)).toBe(true)
      expect(pressShell(s)).toMatchObject({ active: SHELL_TAB_ID, folded: true, collapsed: false })
    }
  })

  it('lets go the focus a plan it covered was still to take: the hide says where the cursor goes; folded again, the person unfolds it and the plan takes it', () => {
    const plan = 'file:/h/plan.md'
    const pending = (s: TabsState) => s.tabs.filter((t) => t.takeFocus).map((t) => t.id)
    const opened = openPreview(files(), '/h/plan.md')
    expect(pending(opened)).toEqual([plan])
    const hidden = pressShell(openShell(opened))
    expect(hidden).toMatchObject({ active: plan, folded: false })
    expect(hidden.tabs.find((t) => t.id === plan)?.preview).toBe(true)
    expect(pending(hidden)).toEqual([])
    // In front in place of the tab it covered, closed meanwhile: the same.
    expect(pressShell(closeTab(openShell(activateTab(opened, A)), A))).toMatchObject({ active: plan, folded: false })
    expect(pending(pressShell(closeTab(openShell(activateTab(opened, A)), A)))).toEqual([])
    const folded = pressShell(openShell(toggleFold(opened)))
    expect(folded).toMatchObject({ active: plan, folded: true })
    expect(pending(folded)).toEqual([plan])
    // Its tab pressed by the person over the Shell is no hide: the press is theirs, and the plan takes the cursor once read.
    const pressed = activateTab(openShell(opened), plan)
    expect(pressed).toMatchObject({ active: plan, folded: false })
    expect(pending(pressed)).toEqual([plan])
  })

  it('brings another tab to the front when the one it covered was closed meanwhile, and folds only an editor that was folded', () => {
    const s = closeTab(openShell(files()), B)
    expect(pressShell(s)).toMatchObject({ active: A, folded: false })
    const three = openTab(files(), 'file', '/r/c.go')
    expect(pressShell(closeTab(openShell(activateTab(three, A)), A))).toMatchObject({ active: 'file:/r/c.go', folded: false })
    expect(pressShell(closeTab(openShell(toggleFold(files())), B))).toMatchObject({ folded: true })
    // Nothing is known of what it covered: an editor with another tab open is not folded.
    expect(pressShell({ ...files(), active: SHELL_TAB_ID })).toMatchObject({ active: B, folded: false })
  })

  it('acts on what it covered last: a tab pressed, one opened, T, Close all and a session that ended leave nothing of before', () => {
    // Over a folded editor, then a file pressed or opened: the next hide brings that file back, and folds nothing.
    const overFolded = openShell(toggleFold(files()))
    expect(pressShell(openShell(activateTab(overFolded, A)))).toMatchObject({ active: A, folded: false })
    expect(pressShell(openShell(openTab(overFolded, 'file', '/r/c.go')))).toMatchObject({ active: 'file:/r/c.go', folded: false })
    expect(pressShell(openShell(openPreview(overFolded, '/r/README.md')))).toMatchObject({ active: 'file:/r/README.md', folded: false })
    // Over a file, then T: the editor was folded as the Shell came back, so it folds.
    expect(pressShell(openShell(toggleFold(openShell(files()))))).toMatchObject({ folded: true })
    const away = [activateTab(overFolded, A), openTab(overFolded, 'file', '/r/c.go'), cycleTab(overFolded), toggleFold(overFolded), pressShell(overFolded), withShell(overFolded, false), closeAllTabs()]
    for (const s of away) expect(s.covered, 'nothing noted while the Shell does not show').toBeUndefined()
  })
})

describe('the tabs of before, once the page has them back (#1285)', () => {
  const A = 'file:/r/a.go'
  const ids = (s: TabsState) => s.tabs.map((t) => t.id)
  /** What the person left: the Shell's tab, never shown, and a.go in front. */
  const kept = () => withShell(openTab(emptyTabs(), 'file', '/r/a.go'), true)

  it('are as they were when nothing was opened meanwhile', () => {
    const k = kept()
    expect(restoreTabs(k, emptyTabs())).toBe(k)
    // Left with the Shell over a.go: hidden once back, a.go is in front.
    expect(pressShell(restoreTabs(openShell(k), emptyTabs()))).toMatchObject({ active: A, folded: false })
  })

  it('come beside what was opened meanwhile, which stays in front', () => {
    const s = restoreTabs(toggleCollapse(kept()), openTab(emptyTabs(), 'file', '/r/b.go'))
    expect(ids(s)).toEqual([SHELL_TAB_ID, A, 'file:/r/b.go'])
    expect(s).toMatchObject({ active: 'file:/r/b.go', folded: false, collapsed: true })
    expect(restoreTabs(toggleFold(kept()), openTab(emptyTabs(), 'file', '/r/b.go')).folded).toBe(false)
  })

  it('keep a fold made meanwhile: a Shell shown and hidden before they came stays hidden', () => {
    const hidden = pressShell(pressShell(emptyTabs()))
    expect(hidden.folded).toBe(true)
    for (const k of [kept(), toggleCollapse(kept()), openShell(kept()), toggleFold(kept())]) {
      const s = restoreTabs(k, hidden)
      expect(ids(s)).toEqual([SHELL_TAB_ID, A])
      expect(s).toMatchObject({ folded: true, collapsed: false })
      expect(s.covered).toBeUndefined()
    }
  })

  it('keep the terminal as it was left meanwhile, collapsed or brought back; untouched, it is as before', () => {
    const shown = openShell(emptyTabs())
    const down = toggleCollapse(shown)
    const up = toggleCollapse(down)
    expect([shown.collapsed, down.collapsed, up.collapsed]).toEqual([undefined, true, false])
    for (const k of [kept(), toggleCollapse(kept()), toggleCollapse(toggleCollapse(kept()))]) {
      expect(restoreTabs(k, down)).toMatchObject({ active: SHELL_TAB_ID, folded: false, collapsed: true })
      expect(restoreTabs(k, up)).toMatchObject({ active: SHELL_TAB_ID, folded: false, collapsed: false })
      expect(restoreTabs(k, shown).collapsed).toBe(k.collapsed)
      // Hidden then, the Shell gives a.go back over the terminal as it was left.
      expect(pressShell(restoreTabs(k, down))).toMatchObject({ active: A, folded: false, collapsed: true })
    }
  })

  it('keep that the Shell was shown, before or meanwhile: the close of the last file leaves it in front', () => {
    // Before: never shown (kept), or shown and hidden over a.go. Meanwhile the same, a.go opened by its path and in front.
    const before = { never: kept(), shown: pressShell(openShell(kept())) }
    const meanwhile = { never: kept(), shown: pressShell(pressShell(kept())) }
    for (const b of ['never', 'shown'] as const) {
      for (const m of ['never', 'shown'] as const) {
        const s = restoreTabs(before[b], meanwhile[m])
        expect(ids(s)).toEqual([SHELL_TAB_ID, A])
        expect(s).toMatchObject({ active: A, folded: false })
        const closed = closeTab(s, A)
        if (b === 'never' && m === 'never') expect(closed).toEqual(emptyTabs())
        else expect(closed).toMatchObject({ tabs: [{ id: SHELL_TAB_ID, shown: true }], active: SHELL_TAB_ID, folded: false })
      }
    }
  })

  it('are what a Shell shown meanwhile covers, as they were left; a tab opened before it stays the one it covered', () => {
    const shown = openShell(emptyTabs())
    const s = restoreTabs(kept(), shown)
    expect(shellShows(s)).toBe(true)
    expect(s.tabs.find((t) => t.id === SHELL_TAB_ID)?.shown).toBe(true)
    expect(pressShell(s)).toMatchObject({ active: A, folded: false })
    expect(pressShell(restoreTabs(openShell(kept()), shown))).toMatchObject({ active: A, folded: false })
    expect(pressShell(restoreTabs(toggleFold(kept()), shown))).toMatchObject({ active: A, folded: true })
    const overB = openShell(openTab(emptyTabs(), 'file', '/r/b.go'))
    expect(pressShell(restoreTabs(kept(), overB))).toMatchObject({ active: 'file:/r/b.go', folded: false })
  })
})

describe("the close dialog's Save (#1188)", () => {
  it('saves the unsaved file it asked about while it is in front, and nothing when another tab came forward under the dialog', () => {
    expect(closingSaveTarget({ target: 'file:/r/a.go' }, 'file:/r/a.go')).toBe('file:/r/a.go')
    // Ctrl+` brought the Shell forward: Save saves nothing, and closes nothing.
    expect(closingSaveTarget({ target: 'file:/r/a.go' }, SHELL_TAB_ID)).toBeNull()
    expect(closingSaveTarget({ target: 'file:/r/a.go' }, 'file:/r/b.go')).toBeNull()
    // Several unsaved (no one target): the dialog offers no Save.
    expect(closingSaveTarget({}, 'file:/r/a.go')).toBeNull()
    expect(closingSaveTarget(null, 'file:/r/a.go')).toBeNull()
  })
})
