<script setup lang="ts">
import type { DispatchProject, DispatchTicket, DispatchView, Horizon, ProjectRead, ProjectReply, SyncBody, TicketEdit, TicketStatus, TicketSummary, ViewKind } from '~/composables/useDispatch'
import type { AgentInfo } from '~/composables/useSessions'
import type { PageEmptyAction } from '~/components/PageEmpty.vue'
import type { PageGroup } from '~/composables/usePalette'
import { ApiError } from '~/composables/useApi'
import { listWatch } from '~/composables/useDispatchLive'
import { DISPATCH_SHORTCUTS } from '~/composables/useShortcuts'
import { PICK_KEYS, PICK_WORDS, TRACKERS, keepAnswer, listKeepSelected, listToggle, moveEdit, newestRows, patchRows, pickEdit, ticketSummaryOf, ticketPath, validProjectKey, withMoves, type CardMove, type PickField } from '~/utils/dispatch'
import { apiQuery, filterFromURL, filterNarrows, filterToURL, type DispatchFilter } from '~/utils/dispatchQuery'
import { descriptionLine } from '~/utils/markdown'
import { serially } from '~/utils/dispatchOrder'
import { makeProjectPageAgain, projectPageKey } from '~/utils/dispatchPageKey'
import { parseRepository, sendPress, syncFailureWords, syncWords } from '~/utils/tracker'
import { mintCommandId } from '~/utils/tasks'

// A project's page (docs/plans/dispatch.md, PR-8 and PR-9): its tickets as a list, a board or a roadmap, filtered and sorted on the server,
// the filter in the link (utils/dispatchQuery.ts), pages of 200; one toolbar (DispatchFilters.vue) of the views, the search, Filter and
// its chips, the count, the saved views behind Views (DispatchViewsBar.vue) and the sort; New ticket. The project
// and the list are read through the page's ordering gate, the list by its filter (a filter changed is a new list, the old one's late pages
// dropped), as the page opens and again after the window on any dispatch event of the project, and on a snapshot, which forgets what the
// gate knew (a store restored from a backup). A read that fails is asked again as a re-read is, the first and a filter's among them.
// Nothing polls. The keys (Owner decisions, 10): J K move through the list, Enter opens, X selects, C makes a ticket, S P A L M O pick the
// status, priority, assignees, labels, milestone and owner of the tickets selected or the one focused, each one operation per ticket;
// a card of the board or the roadmap moves by drag and drop or by ← →. The page's group in the palette offers the views, New ticket and
// what the selection can be set to, and Filter the tickets. The project's description is one line above its tickets (its first paragraph,
// descriptionLine), opened in place, rendered, and edited there (one operation on the project's revision); its labels and milestones are
// managed from the page (DispatchProjectSettings.vue). A press of Sync answered project_changed reads the project afresh: the same project
// (its tracker address alone changed) is shown as read, its edits queued still sent; another one under the key (a rekey gave it the key)
// makes the page again for the key (projectPageKey), nothing of the one shown kept, said once on the line with the edits not sent.

// The page's key is its address, as Nuxt's own, and changes when the page is made again for its project's key (dispatchPageKey.ts).
definePageMeta({ key: projectPageKey })

const route = useRoute()
const router = useRouter()
const msg = useLine()
const admin = useWorkbenchToken()
const sessions = useSessions()
const { api, gate, read, readOrAbsent } = useDispatch()

/** The project's key, from the link: a key is upper case. */
const project = computed(() => String(route.params.project ?? '').toUpperCase())

const projectRead = ref<ProjectRead | null>(null)
const projectMissing = ref(false)
/**
 * The id of the project a press of Sync was answered project_changed for, while the page has not yet read which change it was
 * (checkProject); '' when none is to be checked.
 */
let checking = ''
/** Why the page's project is no longer the one its key names, '' while it is: the page is made again (or will be, once text is closed). */
const retired = ref('')

const tickets = ref<TicketSummary[]>([])
const total = ref(0)
/** The cursor of the page after those shown, '' when they are all. */
const next = ref('')
/** How many pages of the list are shown: a re-read reads them all again. Back from a ticket by Escape, as many as were (backPages). */
const pages = ref(1)
/** The list (a thing of the gate: its project and its filter) whose tickets are shown. */
const shownThing = ref('')
const loading = ref(false)
const error = ref('')
const agents = ref<AgentInfo[]>([])
const now = ref(Date.now())
const newOpen = ref(false)
/** Import from GitHub (IN1a): its dialog, from the toolbar, the empty state and the palette's rows. */
const importOpen = ref(false)
const tracker = useTracker()
const identity = useIdentity()

useHead({ title: computed(() => (projectRead.value ? `${projectRead.value.project.name} · Dispatch` : project.value)) })

// The view, in the link (?view=) and kept per browser as the run page keeps its own: the list, the board or the roadmap.
const VIEW_KEY = 'conductor.dispatchView'
type DispatchViewKind = ViewKind
function isView(v: unknown): v is DispatchViewKind {
  return v === 'list' || v === 'board' || v === 'roadmap'
}
function readView(): DispatchViewKind {
  if (isView(route.query.view)) return route.query.view
  try {
    const v = localStorage.getItem(VIEW_KEY)
    return isView(v) ? v : 'list'
  } catch {
    return 'list'
  }
}
const view = ref<DispatchViewKind>(readView())
watch(
  () => route.query.view,
  (q) => {
    if (isView(q)) view.value = q
  },
)
// The view is the app's screens' state (useUiState): kept by the server too, and taken up when its copy arrives, unless a link
// named one.
const ui = useUiState()
watch(
  () => ui.layout.value.projectView,
  (v) => {
    if (v && !isView(route.query.view) && v !== view.value) view.value = v
  },
)
watch(view, (v) => {
  try {
    localStorage.setItem(VIEW_KEY, v)
  } catch {
    /* storage refused: the choice lasts the page */
  }
  ui.setLayout({ projectView: v })
  if (route.query.view !== v) void router.replace({ query: { ...route.query, view: v === 'list' ? undefined : v } })
})
const viewItems = [
  { label: 'List', value: 'list', icon: 'i-lucide-list' },
  { label: 'Board', value: 'board', icon: 'i-lucide-square-kanban' },
  { label: 'Roadmap', value: 'roadmap', icon: 'i-lucide-map' },
]

/** The filter, as the link says it; a change is written to the link, which the list is read by. */
const filter = computed<DispatchFilter>({
  get: () => filterFromURL(route.query),
  set: (f) => void router.replace({ query: { ...(isView(route.query.view) ? { view: route.query.view } : {}), ...filterToURL(f) } }),
})
const names = computed(() => ({ labels: projectRead.value?.labels ?? [], milestones: projectRead.value?.milestones ?? [] }))
/** The list's request for the filter shown, without its page: null when the filter can match nothing (a label the project lacks). */
const query = computed(() => apiQuery(project.value, filter.value, names.value))
/** The list as a thing of the gate: by its project and its filter. */
const listThing = computed(() => `list:${project.value}?${query.value ?? 'nothing'}`)
/** The tickets shown are the filter's. */
const listed = computed(() => shownThing.value === listThing.value)

// Back from a ticket by Escape (its page sets backFocus): the list is read as deep as it was shown when the ticket was opened, so a ticket
// opened after More is listed again and its row focused (the watch of backFocus below). Kept as the page goes, for the project and the
// filter of the link; taken only by a way back to that list, and forgotten once its focus is given.
const backFocus = useState<string>('dispatchBackFocus', () => '')
const backPages = useState<{ project: string; filter: string; pages: number } | null>('dispatchBackPages', () => null)
const filterWords = computed(() => JSON.stringify(filterToURL(filter.value)))
/** How many pages a list read afresh starts with: those shown before the ticket, on the way back to the same list; else one. */
function startPages(): number {
  const b = backPages.value
  const back = backFocus.value.startsWith(`${project.value}-`) && b?.project === project.value && b.filter === filterWords.value
  return back ? b.pages : 1
}
pages.value = startPages()
onBeforeUnmount(() => (backPages.value = { project: project.value, filter: filterWords.value, pages: pages.value }))

/** A page's size: the most the store lists at once. */
const PAGE = 200

/** A 404, or a 400 for what is no project's key: no such project, which reading again does not change. */
function noSuch(e: unknown): boolean {
  return e instanceof ApiError && ((e.status === 404 && e.code === 'not_found') || (e.status === 400 && e.code === 'invalid_request'))
}

/**
 * Reads the project; a key no project has says so, through the gate as any reply, so a slow 404 never hides a project read since. While a
 * press's project_changed is to be checked (`checking`), the read is the check (checkProject).
 */
async function readProject(): Promise<void> {
  const key = project.value
  if (!validProjectKey(key)) {
    projectMissing.value = true
    return
  }
  if (checking) {
    await checkProject(key, checking)
    return
  }
  await readOrAbsent(`project:${key}`, () => api.project(key), {
    apply: (p) => {
      if (key !== project.value) return
      projectRead.value = p
      projectMissing.value = false
    },
    rev: (p) => p.project.rev,
    absent: noSuch,
    gone: () => {
      if (key === project.value) projectMissing.value = true
    },
  })
}

/** Reads the pages of the list shown, as one reply, for the filter shown. Nothing until the project is read: its names resolve the filter. */
async function readList(): Promise<void> {
  if (!projectRead.value || projectMissing.value || retired.value) return
  const thing = listThing.value
  const q = query.value
  if (q === null) {
    // The filter names labels or a milestone the project lacks: nothing matches, and nothing is asked.
    tickets.value = []
    total.value = 0
    next.value = ''
    shownThing.value = thing
    return
  }
  const want = pages.value
  loading.value = true
  try {
    await read(
      thing,
      async () => {
        const all: TicketSummary[] = []
        let cursor = ''
        let count = 0
        for (let i = 0; i < want; i++) {
          const paging = new URLSearchParams({ limit: String(PAGE), ...(cursor ? { cursor } : {}) }).toString()
          const page = await api.tickets(q ? `${q}&${paging}` : paging)
          all.push(...(page.tickets ?? []))
          count = page.total
          cursor = page.next ?? ''
          if (!cursor) break
        }
        return { all, count, cursor }
      },
      (r) => {
        // A row read before an edit's answer this page applied shows that answer, the newer revision, until a later read has it.
        tickets.value = newestRows(r.all, latest)
        total.value = r.count
        next.value = r.cursor
        shownThing.value = thing
      },
    )
  } finally {
    loading.value = false
  }
}

/** The project and its list read again; rejects when a read failed (the live store asks again). Nothing once the project was replaced. */
async function reload(): Promise<void> {
  try {
    await readProject()
    if (retired.value) return
    await readList()
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
    throw e
  }
}

/**
 * The project and its list read through the live store (DispatchLive.ask), so that a read that fails is asked again after the window,
 * doubled, as a re-read is, until one answers, with no event: as the page opens too, when the stream is connected already and no
 * snapshot comes. None without the workbench token, which is asked for; the page is read once it is given.
 */
function load(): void {
  if (!admin.hasToken.value) {
    admin.needsToken.value = true
    return
  }
  live.ask(reload)
}

let tick: number | undefined
onMounted(() => {
  void tracker.load()
  sessions
    .catalog()
    .then((a) => (agents.value = a))
    .catch(() => {})
  tick = window.setInterval(() => (now.value = Date.now()), 30_000)
})
onBeforeUnmount(() => window.clearInterval(tick))
watch(() => admin.token.value, load)

// The live events read the page again; its first read is made once it is subscribed to them (useDispatchLive's `first`). A snapshot
// forgets the revisions this page's edits were answered with too: the store may have been restored from a backup.
const live = useDispatchLive(
  {
    ...listWatch(() => project.value, reload),
    reset: () => {
      gate.reset()
      latest.clear()
    },
  },
  load,
)

// Another filter is another list: the old one's late pages are dropped, and the new one is read from its first page, through the live
// store (DispatchLive.ask), so that a read that fails is asked again after the window, doubled, as a re-read is, with no further event.
watch(listThing, (_, before) => {
  gate.drop(before)
  pages.value = startPages()
  live.ask(async () => {
    try {
      await readList()
    } catch (e) {
      error.value = (e as Error).message
      throw e
    }
  })
})
// Another project on the same page: what was shown goes.
watch(project, (_, before) => {
  gate.drop(`project:${before}`)
  projectRead.value = null
  projectMissing.value = false
  tickets.value = []
  shownThing.value = ''
  load()
})

function more() {
  pages.value++
  void readList().catch((e: Error) => (error.value = e.message))
}

/**
 * A ticket made, by its key and title (its reply's ticket's, else its receipt's key and the title sent): said with its key and Open, so a
 * ticket the filter leaves out of the list is said too, and the list read at once (its event reads it again too).
 */
/** A ticket imported from GitHub: its page, which says what it was imported from. */
function imported(t: { key: string; title: string }) {
  void readList().catch(() => {})
  void router.push(ticketPath(t.key))
}

function created(t: { key: string; title: string }) {
  msg.add({ title: `${t.key} made`, description: t.title, icon: 'i-lucide-ticket', color: 'success', actions: [{ label: 'Open', icon: 'i-lucide-arrow-right', onClick: () => void router.push(ticketPath(t.key)) }] })
  void readList().catch(() => {})
}

const archived = computed(() => !!projectRead.value?.project.archivedAt)

// Sync with GitHub (issue 1323): the project's open issues imported and its tickets refreshed, in one press, where its tracker address
// is a GitHub repository; the page asks for a quiet one as it opens, which the server skips within ten minutes of a sync's start.
/** The repository the project's tracker address names, on a host the page may name (the tokens' list), or null. */
const repository = computed(() => {
  const p = projectRead.value?.project
  if (!p || p.tracker !== 'external' || !p.trackerUrl) return null
  return parseRepository(p.trackerUrl, tracker.refOptions.value)
})
/** Sync shows where Import may run and the project names a repository: the same condition as Import's, the quiet sync's too. */
const canSync = computed(() => !!repository.value && !!projectRead.value && !archived.value && !retired.value)
/**
 * The presses in flight, by project id, kept for the app (useSyncPresses): the page shows its own project's alone, so a press of
 * another project, on this page before it showed this one, never spins or disables this one's Sync.
 */
const presses = useSyncPresses()
/** A press of the project shown is in flight: Sync spins, in the header and the empty list, and its palette row is disabled. */
const syncing = computed(() => presses.has(projectRead.value?.project.id))
/**
 * What the empty list offers (PageEmpty: one or two). A project whose tracker address is a GitHub repository, where the header shows
 * Sync and it may run, offers Sync first (the header's action: a project never synced here imports nothing as it opens), then Import
 * from GitHub; New ticket stays in the header, with its key. Any other project offers New ticket, then Import. An archived one, none.
 */
const emptyActions = computed((): PageEmptyAction[] => {
  if (archived.value) return []
  const importAction = { label: 'Import from GitHub', icon: 'i-lucide-github', onClick: (): void => void (importOpen.value = true) }
  if (canSync.value) {
    return [{ label: 'Sync with GitHub', icon: 'i-lucide-refresh-cw', loading: syncing.value, tip: 'Import the open issues of the project’s repository', onClick: (): void => void syncNow() }, importAction]
  }
  return [{ label: 'New ticket', icon: 'i-lucide-plus', kbd: 'C', onClick: (): void => void (newOpen.value = true) }, importAction]
})

/**
 * One sync of the project as the page showed it when it was asked (`p`: its id and tracker address, which the server compares with the
 * project before it does anything: project_changed when they differ), its body's operation minted here. A press's reply lost to the
 * network is asked once more with the same body, only under the workbench credential the press was sent with (its generation,
 * `admin.changes`, unchanged): a token changed meanwhile sends no retry, and the line says the reply did not come.
 */
async function sendSync(key: string, p: DispatchProject | undefined, quiet: boolean) {
  if (!p?.trackerUrl) throw new ApiError(0, 'network', 'The project is not read yet')
  const body: SyncBody = { opId: mintCommandId(), projectId: p.id, trackerUrl: p.trackerUrl }
  const name = identity.name.value.trim()
  if (name) body.byName = name
  if (quiet) body.quiet = true
  return await sendPress(() => api.syncProject(key, body), { retry: !quiet, generation: () => admin.changes.value, lost: (e) => e instanceof ApiError && e.status === 0 })
}

/**
 * The id of the project the page shows now: '' while none is read, and once the page is gone (`gone`: Nuxt makes the page again for
 * another project, and the one left keeps the project it showed).
 */
const shownId = (): string => (gone ? '' : (projectRead.value?.project.id ?? ''))

/**
 * A press of Sync of the project shown: what it did, or why not, on the line at the page's foot, naming the project the press was made
 * for (its key and repository, read before anything is awaited), whichever project the page shows when the answer comes; the new
 * tickets reach the list as every change does. The press is kept by that project's id until its answer (useSyncPresses): a press of
 * another project in flight holds nothing back here. The list is read again only while the page shows the project of that id: a key is
 * no project's for good (a rekey can give it to another). On project_changed the page, unless it was left, checks which change it was
 * (checkProject): the tracker address alone, or another project under the key (replaced).
 */
async function syncNow() {
  const p = projectRead.value?.project
  const key = project.value
  const repo = repository.value
  // The project read is the one the link names (a key is upper case): no press between two projects.
  if (!canSync.value || !p || !repo || p.key !== key || presses.has(p.id)) return
  const id = p.id
  presses.begin(id)
  const settings = { label: 'Settings', icon: 'i-lucide-settings', onClick: () => void router.push('/settings?section=github') }
  try {
    const r = await sendSync(key, p, false)
    const w = syncWords(r, key)
    msg.add({ title: w.title, description: w.description || undefined, icon: 'i-lucide-refresh-cw', color: w.warning ? 'warning' : 'success', actions: w.settings ? [settings] : undefined })
    // The project is not the one the press was made for (its tracker address, or the project its key names, changed): the page reads
    // it again and checks which (checkProject), through the live store, so that a read that fails is asked again.
    if (r.stopped === 'project_changed' && !gone && !retired.value) {
      checking = id
      live.ask(reload)
    } else if (shownId() === id) void readList().catch(() => {})
  } catch (e) {
    const err = e instanceof ApiError ? e : new ApiError(0, 'network', (e as Error).message)
    const w = syncFailureWords(err.status, err.code, err.message, repo.space, key)
    msg.add({ title: w.words, icon: w.warning ? 'i-lucide-triangle-alert' : 'i-lucide-refresh-cw', color: w.warning ? 'warning' : 'neutral', actions: w.settings ? [settings] : undefined })
  } finally {
    presses.end(id)
  }
}

// The quiet sync, once per project the page shows, after its first read and once the tokens are listed (a repository on a host a token is
// kept for): nothing of it is shown; every answer, a refusal's too, is dropped.
let quietAsked = ''
watch(
  () => [project.value, canSync.value, tracker.available.value] as const,
  ([key, can, listed]) => {
    if (!can || listed === null || quietAsked === key) return
    quietAsked = key
    void sendSync(key, projectRead.value?.project, true).catch(() => {})
  },
)
/**
 * A press's project_changed checked: the project read afresh, outside the revision gate, which a project that took the key at a lower
 * revision would never pass. The press's own project, still the one shown (its tracker address alone changed): shown as read, through the
 * gate, and the edits queued are sent. Another one, or none: the project was replaced (replaced). A read that fails rejects, and the live
 * store asks the page again, the check with it.
 */
async function checkProject(key: string, id: string): Promise<void> {
  const n = gate.ask()
  let p: ProjectRead | null = null
  try {
    p = await api.project(key)
  } catch (e) {
    if (!noSuch(e)) throw e
  }
  // The page gone, the check made by another read meanwhile: nothing of this one.
  if (gone || retired.value || checking !== id) return
  if (!p || p.project.id !== id || shownId() !== id) {
    replaced(key)
    return
  }
  checking = ''
  if (gate.take(`project:${key}`, n, p.project.rev)) {
    projectRead.value = p
    projectMissing.value = false
  }
}

const labelsById = computed(() => new Map((projectRead.value?.labels ?? []).map((l) => [l.id, l])))
const milestonesById = computed(() => new Map((projectRead.value?.milestones ?? []).map((m) => [m.id, m])))
const narrows = computed(() => filterNarrows(filter.value))

// ---------------------------------------------------------------------------
// The project itself: its description, shown rendered above its tickets and edited in place, and its settings: its close policy, its
// labels and its milestones.

const ABOUT_KEY = 'conductor.dispatchAbout'
/**
 * Whether the whole description is opened under its line, per browser: only once the person opened it ("opened"). A browser that kept
 * the older "shown" starts at the line.
 */
function readAbout(): boolean {
  try {
    return localStorage.getItem(ABOUT_KEY) === 'opened'
  } catch {
    return false
  }
}
const aboutOpen = ref(readAbout())
watch(aboutOpen, (o) => {
  try {
    localStorage.setItem(ABOUT_KEY, o ? 'opened' : 'folded')
  } catch {
    /* storage refused: the choice lasts the page */
  }
})
const description = computed(() => projectRead.value?.project.description ?? '')
/** The description's line: its first paragraph as plain text, whole (the page's CSS cuts it). */
const line = computed(() => descriptionLine(description.value))
/** Whether the project has a description at all: one with no text (only a rule, or images without alt text) is one, and is opened. */
const described = computed(() => description.value.trim() !== '')
/** What the line says: the description's line; for one with no text, that it is there; the prompt to add one only when it is empty. */
const lineWords = computed(() => line.value || (described.value ? `${project.value}'s description` : `Add a description of ${project.value}…`))
const about = useTemplateRef<{ edit: () => void }>('about')
/** The line pressed: the description opened (or folded again); with none, opened in its editor. */
function pressLine() {
  if (described.value) {
    aboutOpen.value = !aboutOpen.value
    return
  }
  aboutOpen.value = true
  void nextTick(() => about.value?.edit())
}
const settingsOpen = ref(false)

/** The description's editor is open (TicketMarkdown's `editing`): its text is the person's, not yet saved. */
const describing = ref(false)
/** Text a person may be writing on the page, not yet saved: a new ticket's, an import's, the settings', the description's. */
const holding = computed(() => newOpen.value || importOpen.value || settingsOpen.value || describing.value)

/**
 * The key names another project now (a rekey gave it the key), or none: nothing the page shows is that project's. The gate is retired,
 * so no reply asked for the old project fills the page and no operation is sent (it would name the key, and reach the project holding
 * it); every edit queued is abandoned; the line says so once, with the edits not sent. The page is then made again for the key, as a
 * navigation to another project makes it, and reads the project that holds the key; while a person's text is open, only once it is
 * closed: the text stays, and a save of it is refused in the gate's words.
 */
function replaced(key: string) {
  if (retired.value) return
  retired.value = `${key} now names another project`
  gate.retire(`${key} now names another project: copy what you wrote, then close it.`)
  const held = holding.value
  const lost = unsent
  const said = [lost ? `${lost} ${lost === 1 ? 'edit was' : 'edits were'} not sent.` : '', held ? 'What you are writing stays until you close it, and cannot be saved.' : '']
  msg.add({ title: `${key}: replaced by another project`, description: said.filter(Boolean).join(' ') || undefined, icon: 'i-lucide-triangle-alert', color: 'warning' })
  if (!held) makeProjectPageAgain(key)
}
watch(holding, (h) => {
  if (!h && retired.value) makeProjectPageAgain(project.value)
})

/** A project's description's bound, the store's, in bytes. */
const MAX_PROJECT_DESCRIPTION = 16 << 10

/**
 * The description saved, made against `base`, the text its editor opened on: none when the project holds it already, and not sent when
 * another person's description came while it was written (the editor then shows theirs). One operation on the project's revision shown.
 */
async function saveDescription(text: string, base: string): Promise<boolean> {
  const read = projectRead.value
  const key = project.value
  if (!read || archived.value) return false
  if (read.project.description !== base) return false
  if (text === read.project.description) return true
  const reply = await ops.run<ProjectReply>((op) => api.editProject(key, { ...op, description: text }), {
    thing: `project:${key}`,
    what: key,
    expectedRev: read.project.rev,
    apply: (r) => {
      if (r.project && key === project.value && projectRead.value) projectRead.value = { ...projectRead.value, project: r.project }
    },
    rev: (r) => r.project?.rev,
    refused: () => void reload().catch(() => {}),
  })
  return !!reply
}

// ---------------------------------------------------------------------------
// Edits from the list, the board, the roadmap and the pickers: one operation per ticket, one after another.

const ops = useDispatchOps(gate)
/**
 * By key, the ticket as the last edit of this page answered with it: a list read sent before that answer and served after it shows the
 * older row, so the row shown and the next edit's base are the newer of the two by revision (newestRows). Forgotten on a snapshot.
 */
const latest = new Map<string, TicketSummary>()

/**
 * A ticket an edit answered with: kept as the latest known, and shown in its row when it is the row's ticket at its revision or later. A
 * ticket of another project than the one shown is no answer of this page's: ignored, nothing kept of it.
 */
function showTicket(t: DispatchTicket) {
  const s = ticketSummaryOf(t)
  if (!keepAnswer(latest, s, projectRead.value?.project.id ?? '')) return
  tickets.value = patchRows(tickets.value, s)
}

/** A ticket as the page knows it now: its row, or the newer answer of an edit. */
function current(key: string): TicketSummary | undefined {
  const row = tickets.value.find((t) => t.key === key)
  const known = latest.get(key)
  return row && (!known || known.id !== row.id || row.rev >= known.rev) ? row : (known ?? row)
}

/** The page is gone: a ticket's read after an edit that fails is not asked again for it. */
let gone = false
onBeforeUnmount(() => (gone = true))
/**
 * The page was left before it showed what one of its edits did (editTickets' `stranded`): the edits queued behind are not made on what
 * it shows, which may not be the store's, and each says it was not sent, rather than being taken for no change and said done.
 */
let stranded = false

/**
 * The page's edits, one after another (serially): each is made when it is sent, against the tickets as the edits before it left them, so a
 * card moved twice in a row, or moved back, ends where it was put last; editTickets reads a ticket again after an answer that showed
 * nothing of it, and after a failure, before the next edit is made. Refused, the page is read again once for the batch, through the live
 * store, so that a read that fails is asked again. The page left, the edits queued are made while it shows what the ones before did; once
 * it was left before it showed that, none is sent. Each edit carries the project and the ticket it was asked for, by their ids (a key is
 * no project's or ticket's for good): one whose key names another ticket when it is made is not sent, and said; once the project was
 * replaced (`retired`), none queued is sent, and the line has said how many.
 */
const editQueue = serially(async (want: readonly Queued[], made: string, make: (t: TicketSummary) => TicketEdit | null) => {
  const ids = new Map(want.map((w) => [w.key, w.id]))
  let pending = want.length
  /** Tickets whose key names another ticket now: not changed, and said. */
  const others: string[] = []
  try {
    // Made for a project the page no longer shows (replaced): none is sent, and the line said how many.
    if (retired.value || projectRead.value?.project.id !== made) return { done: [], failed: [], stranded: false }
    const targets = want.flatMap((w) => {
      const t = current(w.key)
      return t && t.id === w.id ? [t] : []
    })
    const out = await ops.editTickets(
      targets,
      (t) => {
        // This edit is made now: sent, or none.
        pending--
        unsent--
        if (retired.value) return null
        if (current(t.key)?.id !== ids.get(t.key)) {
          others.push(t.key)
          return null
        }
        return make(t)
      },
      { apply: showTicket, refused: () => live.ask(reload), left: () => gone || !!retired.value, stranded: () => stranded },
    )
    if (out.stranded) stranded = true
    for (const w of want) {
      const now = current(w.key)
      if (now && now.id !== w.id && !targets.some((t) => t.key === w.key)) others.push(w.key)
    }
    return out
  } finally {
    unsent -= pending
    if (others.length && !retired.value) msg.add({ title: `${others.join(', ')}: not changed`, description: 'The key names another ticket now.', icon: 'i-lucide-triangle-alert', color: 'warning' })
  }
})
/** An edit as it was asked: the ticket's key, and the id of the ticket the key named then (a key is no ticket's for good). */
interface Queued {
  key: string
  id: string
}
/** The ticket edits asked and not yet made, sent or not: those a replacement of the project abandons, counted on the line. */
let unsent = 0
/** Queues edits of the tickets of `keys`, as the page shows them now, for the project shown now. */
function queueEdits(keys: readonly string[], make: (t: TicketSummary) => TicketEdit | null) {
  const want = keys.map((key) => ({ key, id: current(key)?.id ?? '' }))
  unsent += want.length
  return editQueue(want, projectRead.value?.project.id ?? '', make)
}

// The board's and the roadmap's moves: a card is shown in the column it was moved to until the store answers; refused (a move to Done
// the close policy refuses, in its own words), its entry goes and the card snaps back.
const moves = ref(new Map<string, CardMove & { n: number }>())
let moveN = 0
/** The tickets as the views show them: each card moved in its new column until the store answers. */
const shown = computed(() => withMoves(tickets.value, moves.value))

async function move(key: string, to: CardMove) {
  if (archived.value || retired.value) return
  const n = ++moveN
  moves.value = new Map(moves.value).set(key, { ...to, n })
  try {
    await queueEdits([key], (t) => moveEdit(t, to))
  } finally {
    if (moves.value.get(key)?.n === n) {
      const next = new Map(moves.value)
      next.delete(key)
      moves.value = next
    }
  }
}

// The selection (X on a focused row of the list), kept to the rows still listed.
const selected = ref(new Set<string>())
watch(tickets, (rows) => {
  if (selected.value.size) selected.value = listKeepSelected(selected.value, rows.map((t) => t.key))
})
/** The tickets selected, in the list's order. */
const selectedKeys = computed(() => shown.value.map((t) => t.key).filter((k) => selected.value.has(k)))
function toggleSelected(key: string) {
  selected.value = listToggle(selected.value, key)
}
function clearSelection() {
  selected.value = new Set()
}

// The pickers (S P A L M O): the field of the tickets selected, or of the one focused.
const pickerOpen = ref(false)
const pickerField = ref<PickField>('status')
const pickerKeys = ref<string[]>([])
const pickerTickets = computed(() => pickerKeys.value.map(current).filter((t): t is TicketSummary => !!t))
function openPicker(field: PickField, keys: readonly string[]) {
  if (!keys.length || archived.value || !projectRead.value || retired.value) return
  pickerField.value = field
  pickerKeys.value = [...keys]
  pickerOpen.value = true
}
/** A pick: one operation per ticket, those already holding it left alone; the rows show what was set. */
function picked(value: string | number, adds: boolean) {
  const field = pickerField.value
  const keys = [...pickerKeys.value]
  if (retired.value) return
  void queueEdits(keys, (t) => pickEdit(field, t, value, adds))
}

// ---------------------------------------------------------------------------
// The keys (Owner decisions, 10): plain keys, which pause in a text field and a terminal as every page key does (defineShortcuts), and
// while a dialog is open. The letter that completes one of the layout's G chords (G C, G S, G A) is the chord's.

useShortcutsModal().registerPage(DISPATCH_SHORTCUTS)
const list = useTemplateRef<{ step: (delta: 1 | -1) => void; leave: () => void; focusKey: (key: string) => void; focus: string | null }>('list')
const lastChord = useState<number>('lastChordAt', () => 0)
/** A dialog, a menu (a chip's) or a list of choices (a filter's) is open: its keys are its own. A tooltip shown is none of them. */
function overlaid(): boolean {
  return overlayShown()
}
/** The same, read as each key goes down: while it holds, the page has no keys, so a menu's Escape reaches the menu whole (useOverlaid). */
const overlayOpen = useOverlaid()
function paused(): boolean {
  return Date.now() - lastChord.value <= 150 || pickerOpen.value || newOpen.value || overlaid()
}
/** The ticket the keys act on: the card or row with the focus, else the list's roving focus. */
function focusedKey(): string | null {
  const el = document.activeElement?.closest('[data-ticket-row], [data-ticket-key]')
  const key = el?.getAttribute('data-ticket-row') ?? el?.getAttribute('data-ticket-key')
  if (key) return key
  return view.value === 'list' ? (list.value?.focus ?? null) : null
}
/** The tickets a letter acts on: those selected (in the list), else the focused one. */
function targets(): string[] {
  if (view.value === 'list' && selectedKeys.value.length) return selectedKeys.value
  const key = focusedKey()
  return key ? [key] : []
}
function pick(field: PickField) {
  if (paused()) return
  const keys = targets()
  if (!keys.length) {
    msg.add({ title: 'No ticket to set', description: 'J and K move through the list, X selects; on the board, Tab to a card.', icon: 'i-lucide-info', color: 'neutral' })
    return
  }
  openPicker(field, keys)
}
const pageKeys = {
  j: () => !paused() && list.value?.step(1),
  k: () => !paused() && list.value?.step(-1),
  x: () => {
    if (paused() || view.value !== 'list') return
    const key = list.value?.focus ?? null
    if (key) toggleSelected(key)
  },
  c: () => {
    if (!paused() && projectRead.value && !archived.value && !retired.value) newOpen.value = true
  },
  ...Object.fromEntries(Object.entries(PICK_KEYS).map(([letter, field]) => [letter, () => pick(field)])),
  escape: () => {
    // A dialog's or a menu's Escape is its own.
    if (overlaid()) return
    if (selected.value.size) clearSelection()
    else list.value?.leave()
  },
}
defineShortcuts(computed(() => (overlayOpen.value ? {} : pageKeys)))

// Back from a ticket by Escape (its page sets this): the focus returns to its row or card once the view shows the list read for the
// filter, as many pages as were shown (startPages), a card's folded column (the roadmap's Not planned) unfolded first; a ticket the
// filter leaves out is not waited for.
const cards = useTemplateRef<{ focusCard: (key: string) => Promise<boolean> }>('cards')
watch(
  [shown, view, listed],
  () => {
    const key = backFocus.value
    if (!key || !key.startsWith(`${project.value}-`) || !listed.value) return
    backFocus.value = ''
    backPages.value = null
    if (!shown.value.some((t) => t.key === key)) return
    if (view.value === 'list') list.value?.focusKey(key)
    else void cards.value?.focusCard(key)
  },
  { flush: 'post' },
)

// ---------------------------------------------------------------------------
// The saved views (DispatchViewsBar.vue): a chip applies a view, its filter written to the link and its kind shown.

const bar = useTemplateRef<{ views: DispatchView[]; openSave: () => void; apply: (v: DispatchView) => void }>('bar')
const filters = useTemplateRef<{ openFilter: () => void }>('filters')
/** The link takes the view's filter and kind first; the kind is shown once the link has it, so the view's own watch keeps the filter. */
async function applyView(f: DispatchFilter, kind: ViewKind) {
  await router.replace({ query: { ...(kind !== 'list' ? { view: kind } : {}), ...filterToURL(f) } })
  view.value = kind
}

// ---------------------------------------------------------------------------
// The page's group in the command palette: New ticket, the views, the saved views, and what the selection can be set to.

const palette = usePalette()
const VIEW_WORDS: Record<ViewKind, { label: string; icon: string }> = {
  list: { label: 'Show the list', icon: 'i-lucide-list' },
  board: { label: 'Show the board', icon: 'i-lucide-square-kanban' },
  roadmap: { label: 'Show the roadmap', icon: 'i-lucide-map' },
}
palette.registerPage((): PageGroup => {
  // The selection is the list's, as its bar is.
  const n = view.value === 'list' ? selectedKeys.value.length : 0
  const rows: PageGroup['rows'] = []
  if (n) {
    for (const [letter, field] of Object.entries(PICK_KEYS)) {
      rows.push({ key: `page:selection:${field}`, label: `${PICK_WORDS[field].set} ${n} selected…`, detail: selectedKeys.value.join(', '), icon: PICK_WORDS[field].icon, kbds: [letter.toUpperCase()], disabled: archived.value, run: () => void nextTick(() => openPicker(field, selectedKeys.value)) })
    }
    rows.push({ key: 'page:selection:clear', label: `Clear the selection of ${n}`, icon: 'i-lucide-x', kbds: ['escape'], run: clearSelection })
  }
  rows.push({ key: 'page:filter', label: 'Filter the tickets…', icon: 'i-lucide-list-filter', run: () => void nextTick(() => filters.value?.openFilter()) })
  rows.push({ key: 'page:new-ticket', label: `New ticket in ${project.value}`, icon: 'i-lucide-ticket-plus', kbds: ['C'], disabled: !projectRead.value || archived.value, run: () => void nextTick(() => (newOpen.value = true)) })
  rows.push({ key: 'page:import', label: `Import from GitHub into ${project.value}`, detail: 'An issue or a pull request, by its address', icon: 'i-lucide-github', disabled: !projectRead.value || archived.value, run: () => void nextTick(() => (importOpen.value = true)) })
  if (repository.value) {
    rows.push({ key: 'page:sync', label: 'Sync with GitHub', detail: `The open issues of ${repository.value.space}`, icon: 'i-lucide-refresh-cw', disabled: !canSync.value || syncing.value, run: () => void syncNow() })
  }
  for (const kind of ['list', 'board', 'roadmap'] as const) {
    if (kind !== view.value) rows.push({ key: `page:view:${kind}`, label: VIEW_WORDS[kind].label, icon: VIEW_WORDS[kind].icon, run: () => (view.value = kind) })
  }
  for (const v of bar.value?.views ?? []) {
    rows.push({ key: `page:saved-view:${v.id}`, label: `Saved view: ${v.name}`, detail: `${v.projectId ? `a ${v.kind} of ${project.value}` : `a ${v.kind} of every project`}`, icon: v.projectId ? VIEW_WORDS[v.kind].icon : 'i-lucide-globe', run: () => bar.value?.apply(v) })
  }
  rows.push({ key: 'page:save-view', label: 'Save the filter as a view…', icon: 'i-lucide-bookmark-plus', disabled: archived.value, run: () => void nextTick(() => bar.value?.openSave()) })
  return { label: `${project.value} · Dispatch`, rows }
})
</script>

<template>
  <UDashboardPanel id="dispatch-project" :ui="{ body: 'p-0 sm:p-0 gap-0 sm:gap-0' }">
    <template #header>
      <UDashboardNavbar :toggle="false" :ui="{ left: 'min-w-0 flex-1' }" data-project-header>
        <template #leading>
          <IconButton icon="i-lucide-arrow-left" color="neutral" variant="ghost" label="Back to the projects" to="/dispatch" class="lg:hidden" />
        </template>
        <template #title>
          <span class="flex min-w-0 items-baseline gap-2">
            <NuxtLink to="/dispatch" class="hidden text-muted hover:underline sm:inline">Dispatch</NuxtLink>
            <span class="hidden text-dimmed sm:inline">/</span>
            <span class="flex-none font-mono" data-project-key>{{ project }}</span>
            <span v-if="projectRead" class="min-w-0 truncate text-[13px] font-normal text-muted" data-project-name>{{ projectRead.project.name }}</span>
          </span>
        </template>
        <template #right>
          <IconButton icon="i-lucide-settings-2" color="neutral" variant="ghost" label="The project's settings: its close policy, labels and milestones" :disabled="!projectRead || !!retired" data-project-settings-open @click="settingsOpen = true"><span class="hidden md:inline">Settings</span></IconButton>
          <IconButton
            v-if="repository"
            icon="i-lucide-refresh-cw"
            color="neutral"
            variant="ghost"
            label="Sync with GitHub: import the open issues the project does not hold, and refresh the ones it does"
            :disabled="!canSync"
            :loading="syncing"
            data-dispatch-sync
            @click="syncNow"
            ><span class="hidden md:inline">Sync</span></IconButton
          >
          <IconButton icon="i-lucide-github" color="neutral" variant="ghost" label="Import from GitHub" :disabled="!projectRead || archived || !!retired" data-dispatch-import-open @click="importOpen = true"><span class="hidden md:inline">Import</span></IconButton>
          <IconButton icon="i-lucide-plus" label="New ticket" :disabled="!projectRead || archived || !!retired" data-new-ticket-open @click="newOpen = true"><span class="hidden sm:inline">New ticket</span></IconButton>
          <FullscreenButton class="hidden sm:inline-flex" />
        </template>
      </UDashboardNavbar>
    </template>

    <template #body>
      <div v-if="error && listed" class="flex-none px-4 pt-3 sm:px-6">
        <UAlert color="warning" variant="subtle" icon="i-lucide-triangle-alert" :title="error" />
      </div>

      <PageEmpty v-if="projectMissing" state="missing" :words="`No project has the key ${project}.`" :actions="[{ label: 'Dispatch', icon: 'i-lucide-arrow-left', to: '/dispatch' }]" data-project-missing />

      <template v-else>
        <div class="flex min-w-0 flex-none flex-col gap-2.5 px-4 pt-3 pb-2 sm:px-6">
          <UAlert v-if="archived" color="neutral" variant="subtle" icon="i-lucide-archive" :title="`${project} is archived.`" description="Its tickets are read as they are; nothing of them can be changed until it is unarchived." />
          <!-- Its share, with a sync store alone (docs/plans/sync-seams.md, OS-4). -->
          <DispatchShare v-if="projectRead" :project="projectRead.project" :archived="archived" @changed="(p) => projectRead && (projectRead.project = p)" @rekeyed="(k) => router.push(projectPath(k))" />
          <!-- The description as one line, cut by the CSS and whole in its title; the tracker's link and About at its end. -->
          <div v-if="projectRead" class="flex h-5 min-w-0 items-center gap-3 text-xs" data-project-description-line>
            <button
              type="button"
              class="min-w-0 flex-1 truncate text-left hover:text-default"
              :class="described ? 'text-muted' : 'text-dimmed'"
              :title="line || undefined"
              :disabled="!described && archived"
              :aria-expanded="described ? aboutOpen : undefined"
              data-project-description-text
              @click="pressLine"
            >
              {{ lineWords }}
            </button>
            <a
              v-if="projectRead.project.tracker === 'external' && projectRead.project.trackerUrl"
              :href="projectRead.project.trackerUrl"
              target="_blank"
              rel="noopener noreferrer"
              class="flex min-w-0 flex-none items-center gap-1 text-muted hover:underline sm:max-w-64"
              :title="`Its tickets are tracked at ${projectRead.project.trackerUrl}`"
              :aria-label="`Its tickets are tracked at ${projectRead.project.trackerUrl}`"
              data-project-tracker
            >
              <UIcon :name="TRACKERS.external.icon" class="size-3.5 flex-none" />
              <!-- On a phone the link is its icon alone (named by its label and title), so that the description keeps the line. -->
              <span class="hidden truncate sm:block" data-project-tracker-url>{{ projectRead.project.trackerUrl }}</span>
            </a>
            <UButton :icon="aboutOpen ? 'i-lucide-chevron-up' : 'i-lucide-info'" size="xs" color="neutral" variant="ghost" class="h-5 flex-none py-0" :label="aboutOpen ? 'Fold' : 'About'" :aria-expanded="aboutOpen" :aria-label="aboutOpen ? 'Fold the description' : `About ${project}`" data-project-about-toggle @click="aboutOpen = !aboutOpen" />
          </div>
          <div v-if="projectRead && aboutOpen" class="max-h-72 overflow-y-auto" data-project-about>
            <TicketMarkdown ref="about" :text="description" label="Description" :empty="`Add a description of ${project}…`" :max-bytes="MAX_PROJECT_DESCRIPTION" :save="saveDescription" :disabled="archived" name="project-description" @editing="(e: boolean) => (describing = e)" />
          </div>
          <DispatchFilters ref="filters" v-model="filter" :labels="projectRead?.labels ?? []" :milestones="projectRead?.milestones ?? []" :agents="agents">
            <template #leading>
              <UTabs v-model="view" :items="viewItems" :content="false" size="xs" color="neutral" :ui="{ label: 'sr-only sm:not-sr-only' }" data-project-view />
            </template>
            <template #trailing>
              <span v-if="listed" class="order-7 ml-auto flex-none text-xs whitespace-nowrap text-muted tabular-nums sm:order-none sm:ml-0" data-list-total :data-count="total">{{ total }} {{ total === 1 ? 'ticket' : 'tickets' }}{{ narrows ? ' match' : '' }}</span>
              <DispatchViewsBar v-if="projectRead" ref="bar" class="order-5 sm:order-none" :project="project" :filter="filter" :kind="view" :names="names" :archived="archived" @apply="applyView" />
            </template>
          </DispatchFilters>
          <!-- The selection (X): what its tickets can be set to, one operation each, as the letters and the palette's rows do. -->
          <div v-if="view === 'list' && selectedKeys.length" class="flex flex-wrap items-center gap-1.5 rounded-md bg-elevated/60 px-2 py-1.5" data-selection-bar :data-count="selectedKeys.length">
            <span class="mr-1 text-xs font-medium text-highlighted tabular-nums">{{ selectedKeys.length }} selected</span>
            <UButton v-for="(field, letter) in PICK_KEYS" :key="field" size="xs" color="neutral" variant="outline" :icon="PICK_WORDS[field].icon" :disabled="archived" :data-selection-pick="field" @click="openPicker(field, selectedKeys)">
              {{ PICK_WORDS[field].title }}…<UKbd :value="String(letter).toUpperCase()" size="sm" class="ml-0.5 hidden sm:inline-flex" />
            </UButton>
            <UButton size="xs" color="neutral" variant="ghost" icon="i-lucide-x" label="Clear" class="ml-auto" data-selection-clear @click="clearSelection" />
          </div>
        </div>

        <!-- The project's description has its own About: no first line. Read before it judges, on the list, the Board and the Roadmap. -->
        <PageEmpty v-if="!listed" :state="error ? 'failed' : 'reading'" thing="tickets" :error="error" icon="i-lucide-ticket" @again="load" />
        <!-- A filter's answer is a plain line; a project with no ticket draws the one shape, in place of the list or the columns. -->
        <p v-else-if="!tickets.length && narrows" class="flex flex-1 items-center justify-center p-8 text-center text-sm text-muted" data-list-empty>No ticket matches the filter.</p>
        <PageEmpty
          v-else-if="!tickets.length"
          state="empty"
          icon="i-lucide-ticket"
          :words="`${project} has no tickets yet.`"
          :actions="emptyActions"
          data-list-empty
        />
        <template v-else-if="view === 'list'">
          <div class="min-h-0 flex-1 overflow-y-auto border-t border-default">
            <DispatchTicketList ref="list" :tickets="shown" :labels="labelsById" :milestones="milestonesById" :agents="agents" :now="now" :selected="selected" @toggle="toggleSelected" />
            <div v-if="next" class="flex justify-center p-3">
              <UButton :label="`More (${tickets.length} of ${total})`" icon="i-lucide-chevrons-down" color="neutral" variant="soft" size="sm" :loading="loading" data-list-more @click="more" />
            </div>
          </div>
        </template>
        <template v-else>
          <DispatchBoard v-if="view === 'board'" ref="cards" :tickets="shown" :labels="labelsById" :agents="agents" :locked="archived" @move="(key: string, status: TicketStatus) => move(key, { status })" />
          <DispatchRoadmap v-else ref="cards" :tickets="shown" :labels="labelsById" :milestones="projectRead?.milestones ?? []" :agents="agents" :locked="archived" @move="(key: string, horizon: Horizon) => move(key, { horizon })" />
          <div v-if="next" class="flex flex-none justify-center border-t border-default p-2">
            <UButton :label="`More (${tickets.length} of ${total})`" icon="i-lucide-chevrons-down" color="neutral" variant="soft" size="sm" :loading="loading" data-list-more @click="more" />
          </div>
        </template>
      </template>
    </template>
  </UDashboardPanel>

  <DispatchProjectSettings v-if="projectRead" v-model:open="settingsOpen" :project="project" :read="projectRead" :gate="gate" :archived="archived" @changed="() => void reload().catch(() => {})" />
  <DispatchNewTicket v-model:open="newOpen" :project="project" :gate="gate" @created="created" />
  <DispatchImport v-model:open="importOpen" :project="project" :gate="gate" @created="imported" />
  <DispatchPicker v-model:open="pickerOpen" :field="pickerField" :tickets="pickerTickets" :labels="projectRead?.labels ?? []" :milestones="projectRead?.milestones ?? []" :agents="agents" @pick="picked" />
</template>
