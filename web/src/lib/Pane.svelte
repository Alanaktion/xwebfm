<script lang="ts" module>
  /** Payload of an internal drag, carried in dataTransfer under DRAG_TYPE. */
  export interface DragPayload {
    pane: number
    paths: string[]
  }
  export const DRAG_TYPE = 'application/x-xwebfm'
</script>

<script lang="ts">
  import type { Entry, ExtentTotals } from './api'
  import { humanSize, modeString, octal, parentPath } from './format'
  import { api } from './api'
  import { compareStatus, type PaneState, type Row, type SortKey } from './pane.svelte'
  import { settings } from './settings.svelte'
  import { COLUMNS, type ColumnKey } from './columns'
  import { describe, shade, type ExtentView } from './extents'

  let {
    pane,
    index,
    active,
    onactivate,
    ondrop,
    onupload,
    onopen,
    oncolumns,
    onmenu,
    compareWith = null,
    extents = null,
  }: {
    pane: PaneState
    index: number
    active: boolean
    onactivate: () => void
    /** Internal entries dropped on dir; copy/move are the modifier hints. */
    ondrop: (dir: string, payload: DragPayload, mods: { copy: boolean; move: boolean }) => void
    /** Files dragged in from the desktop. */
    onupload: (dir: string, files: File[]) => void
    /** Double-click on a row. */
    onopen: (row: Row) => void
    /** Opens the column chooser (right-click on the header). */
    oncolumns: () => void
    /**
     * Right-click at (x, y): on a file row (after selecting it if needed),
     * or on empty space or ".." for the folder itself.
     */
    onmenu: (x: number, y: number, onFolder: boolean) => void
    /** The other pane, when comparing directories. */
    compareWith?: PaneState | null
    /** An extent comparison whose results tint rows inside its folders. */
    extents?: ExtentView | null
  } = $props()

  const barPct = (n: number, total: number) => `${(n / total) * 100}%`

  // Compare mode: same-named entries of the other pane, by name.
  let others = $derived(
    compareWith && !compareWith.results && !pane.results
      ? new Map(compareWith.entries.map((e) => [e.name, e]))
      : null,
  )

  // Path bar editing with Tab completion of folder names.
  let pathInput = $state('')
  let pathEl = $state<HTMLInputElement>()
  let completion: { matches: string[]; i: number } | null = null

  $effect(() => {
    if (pane.editingPath) {
      pathInput = pane.path === '/' ? '/' : pane.path + '/'
      completion = null
      queueMicrotask(() => pathEl?.select())
    }
  })

  async function complete(back: boolean) {
    if (!completion) {
      const slash = pathInput.lastIndexOf('/')
      const dir = pathInput.slice(0, slash) || '/'
      const prefix = pathInput.slice(slash + 1).toLowerCase()
      const res = await api.list(dir).catch(() => null)
      if (!res) return
      const matches = res.entries
        .filter(
          (e) =>
            e.type === 'dir' &&
            e.name.toLowerCase().startsWith(prefix) &&
            (settings.showHidden || prefix.startsWith('.') || !e.name.startsWith('.')),
        )
        .map((e) => e.path + '/')
      if (matches.length === 0) return
      if (matches.length === 1) {
        pathInput = matches[0]
        return
      }
      completion = { matches, i: -1 }
    }
    const n = completion.matches.length
    completion.i = (completion.i + (back ? -1 : 1) + n) % n
    pathInput = completion.matches[completion.i]
  }

  function pathKey(ev: KeyboardEvent) {
    if (ev.key === 'Tab') {
      ev.preventDefault()
      complete(ev.shiftKey)
      return
    }
    completion = null
    if (ev.key === 'Enter') {
      ev.preventDefault()
      let p = pathInput.trim()
      if (!p.startsWith('/')) p = '/' + p
      if (p.length > 1) p = p.replace(/\/+$/, '')
      pane.navigate(p)
    } else if (ev.key === 'Escape') {
      pane.editingPath = false
    }
  }

  // Type-to-filter box.
  let filterEl = $state<HTMLInputElement>()
  let filterFocused = $state(false)
  $effect(() => {
    if (pane.focusFilter)
      queueMicrotask(() => {
        filterEl?.focus()
        filterEl?.setSelectionRange(pane.filter.length, pane.filter.length)
      })
  })

  function filterKey(ev: KeyboardEvent) {
    if (ev.key === 'Escape') {
      pane.filter = ''
      filterEl?.blur()
    } else if (ev.key === 'Enter' || ev.key === 'ArrowDown') {
      ev.preventDefault()
      pane.cursor = pane.rows[0]?.parent && pane.rows.length > 1 ? 1 : 0
      filterEl?.blur()
    }
  }

  const columnClass: Record<ColumnKey, string> = { size: 'num', disk: 'num', mode: '', owner: '', mtime: 'date' }
  let shown = $derived(COLUMNS.filter((c) => settings.columns[c.key]))
  let columns = $derived<[SortKey, string, string][]>([
    ['name', 'Name', ''],
    ...shown.map((c): [SortKey, string, string] => [c.key, c.label, columnClass[c.key]]),
  ])

  const icon: Record<string, string> = { dir: '📁', symlink: '🔗', file: '📄' }
  const fmtDate = (s: string) => new Date(s).toLocaleString()

  /** Whether an entry's owner differs from the listed folder's owner. */
  function mismatch(e: Entry): boolean {
    const d = pane.dir
    return !pane.results && !!d && (e.uid !== d.uid || e.gid !== d.gid)
  }

  function ownerNote(e: Entry): string {
    const notes = []
    if (!e.user) notes.push(`uid ${e.uid} has no user account`)
    if (!e.group) notes.push(`gid ${e.gid} has no group`)
    const d = pane.dir
    if (mismatch(e) && d) notes.push(`folder is owned by ${d.user ?? d.uid}:${d.group ?? d.gid}`)
    return notes.join('; ')
  }

  /** A result's path relative to the search root. */
  function relative(p: string): string {
    const root = pane.results?.root ?? '/'
    return root === '/' ? p.slice(1) : p.slice(root.length + 1)
  }

  let dropTarget = $state<string | null>(null)
  let body: HTMLElement

  let crumbs = $derived(
    pane.path
      .split('/')
      .filter(Boolean)
      .map((name, i, parts) => ({ name, path: '/' + parts.slice(0, i + 1).join('/') })),
  )

  // Keep the cursor row visible during keyboard navigation.
  // Only when the cursor moves: activating a pane by clicking it must not
  // scroll it back to a cursor row that is out of view.
  let lastCursor = -1
  $effect(() => {
    const cursor = pane.cursor
    if (active && cursor !== lastCursor) body?.querySelector(`[data-row="${cursor}"]`)?.scrollIntoView({ block: 'nearest' })
    lastCursor = cursor
  })

  function dragStart(ev: DragEvent, entry: Entry) {
    // Dragging a selected row drags the whole selection; otherwise just it.
    const paths = pane.selected.has(entry.path) ? [...pane.selected] : [entry.path]
    const payload: DragPayload = { pane: index, paths }
    ev.dataTransfer!.setData(DRAG_TYPE, JSON.stringify(payload))
    ev.dataTransfer!.setData('text/plain', paths.join('\n'))
    ev.dataTransfer!.effectAllowed = 'copyMove'
  }

  /** The directory a row accepts drops into, or null. */
  function rowTarget(row: Row): string | null {
    if (row.parent) return row.path
    return row.entry.type === 'dir' ? row.entry.path : null
  }

  function dragOver(ev: DragEvent, dir: string | null) {
    const types = ev.dataTransfer?.types ?? []
    if (!dir || !(types.includes(DRAG_TYPE) || types.includes('Files'))) return
    ev.preventDefault()
    ev.stopPropagation()
    dropTarget = dir
    if (types.includes('Files')) ev.dataTransfer!.dropEffect = 'copy'
    else if (ev.ctrlKey || ev.altKey) ev.dataTransfer!.dropEffect = 'copy'
    else if (ev.shiftKey) ev.dataTransfer!.dropEffect = 'move'
  }

  function drop(ev: DragEvent, dir: string | null) {
    if (!dir) return
    ev.preventDefault()
    ev.stopPropagation()
    dropTarget = null
    const dt = ev.dataTransfer!
    const raw = dt.getData(DRAG_TYPE)
    if (raw) {
      const payload = JSON.parse(raw) as DragPayload
      // Ignore drops of an entry onto itself or into the directory it's already in.
      if (payload.paths.some((p) => p === dir) || payload.paths.every((p) => parentPath(p) === dir)) return
      ondrop(dir, payload, { copy: ev.ctrlKey || ev.altKey, move: ev.shiftKey })
    } else if (dt.files.length) {
      onupload(dir, [...dt.files])
    }
  }
</script>

{#snippet coverage(t: ExtentTotals)}
  {@const total = Math.max(1, t.sharedBytes + t.copyBytes + t.missingBytes)}
  <span class="ext-bar" aria-hidden="true"
    ><span class="seg shared" style:width={barPct(t.sharedBytes, total)}></span><span class="seg copy" style:width={barPct(t.copyBytes, total)}
    ></span><span class="seg missing" style:width={barPct(t.missingBytes, total)}></span></span
  >
{/snippet}

<!-- Keyboard navigation is handled globally in App; these handlers are for mouse focus and drops. -->
<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<section
  class="pane"
  class:active
  class:droptarget={dropTarget === pane.path}
  onmousedown={onactivate}
  ondragover={(e) => dragOver(e, pane.path)}
  ondragleave={(e) => {
    if (!(e.currentTarget as Node).contains(e.relatedTarget as Node)) dropTarget = null
  }}
  ondrop={(e) => drop(e, pane.path)}
  aria-label="Pane {index + 1}"
>
  <header>
    {#if pane.results}
      <div class="results-bar">
        <button onclick={() => pane.navigate(pane.path)} title="Back to {pane.path}">← Back</button>
        <span>
          🔍 {pane.results.label}: {pane.resultEntries.length}{pane.results.truncated ? '+' : ''}
          result{pane.resultEntries.length === 1 ? '' : 's'} in <span class="mono">{pane.results.root}</span>
        </span>
      </div>
    {:else}
      {#if pane.editingPath}
        <input
          bind:this={pathEl}
          bind:value={pathInput}
          class="pathinput mono"
          aria-label="Path (Tab completes)"
          autocomplete="off"
          spellcheck="false"
          onkeydown={pathKey}
          onblur={() => (pane.editingPath = false)}
        />
      {:else}
        <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
        <nav
          class="crumbs mono"
          title="Click empty space or press Ctrl+L to type a path"
          onclick={(e) => e.target === e.currentTarget && (pane.editingPath = true)}
        >
          <button class="link" onclick={() => pane.navigate('/')}>/</button>
          {#each crumbs as c, i}
            {#if i > 0}<span>/</span>{/if}
            <button class="link" onclick={() => pane.navigate(c.path)}>{c.name}</button>
          {/each}
        </nav>
      {/if}
    {/if}
    {#if pane.filter || pane.focusFilter}
      <input
        bind:this={filterEl}
        bind:value={pane.filter}
        class="filter"
        class:hidden={!pane.filter && !filterFocused}
        onfocus={() => (filterFocused = true)}
        onblur={() => (filterFocused = false)}
        placeholder="Filter"
        aria-label="Filter names"
        autocomplete="off"
        spellcheck="false"
        onkeydown={filterKey}
      />
    {/if}
    <span class="count">
      {#if pane.loading && !pane.stale}<span class="spinner small" aria-label="Refreshing"></span>{/if}
      {#if pane.selected.size}{pane.selected.size} selected{/if}
    </span>
    <button onclick={() => pane.load()} disabled={pane.loading} title="Refresh">⟳</button>
  </header>

  <div
    class="body"
    bind:this={body}
    role="presentation"
    oncontextmenu={(ev) => {
      ev.preventDefault()
      pane.selected.clear()
      onmenu(ev.clientX, ev.clientY, true)
    }}
  >
    {#if pane.error}<p class="error">{pane.error}</p>{/if}
    {#if pane.stale && !pane.results}
      <div class="loading" role="status">
        <span class="spinner"></span> Loading <span class="mono">{pane.path}</span>…
      </div>
    {/if}
    <table class:hidden={pane.stale && !pane.results}>
      <thead
        oncontextmenu={(ev) => {
          ev.preventDefault()
          ev.stopPropagation()
          oncolumns()
        }}
        title="Right-click to choose columns"
      >
        <tr>
          {#each columns as [key, label, cls]}
            <th class={cls} aria-sort={pane.sort.key === key ? (pane.sort.desc ? 'descending' : 'ascending') : 'none'}>
              <button class="sort" onclick={() => pane.sortBy(key)}>
                {label}{#if pane.sort.key === key}<span class="arrow">{pane.sort.desc ? '▼' : '▲'}</span>{/if}
              </button>
            </th>
          {/each}
        </tr>
      </thead>
      <tbody>
        {#each pane.rows as row, i (row.parent ? '..' : row.entry.path)}
          {@const target = rowTarget(row)}
          {@const e = row.parent ? null : row.entry}
          {@const ext = e && extents ? extents.get(e.path) : undefined}
          {@const cmp = e && others && !ext ? compareStatus(e, others.get(e.name)) : null}
          {@const exs = ext ? shade(ext) : null}
          <tr
            data-row={i}
            class:cursor={active && pane.cursor === i}
            class:selected={e && pane.selected.has(e.path)}
            class:cmp-only={cmp === 'only'}
            class:cmp-diff={cmp === 'diff'}
            class:ext-shared={exs === 'shared'}
            class:ext-copy={exs === 'copy'}
            class:ext-partial={exs === 'partial'}
            class:ext-missing={exs === 'missing'}
            class:ext-error={exs === 'error'}
            title={ext && extents
              ? describe(ext, extents.refName)
              : cmp === 'only'
                ? 'Not in the other pane'
                : cmp === 'diff'
                  ? 'Differs from the other pane'
                  : undefined}
            class:droptarget={target !== null && dropTarget === target && target !== pane.path}
            draggable={e ? 'true' : 'false'}
            onclick={(ev) => pane.click(i, ev)}
            ondblclick={() => onopen(row)}
            oncontextmenu={(ev) => {
              ev.preventDefault()
              ev.stopPropagation()
              pane.contextSelect(i)
              onmenu(ev.clientX, ev.clientY, row.parent)
            }}
            ondragstart={(ev) => e && dragStart(ev, e)}
            ondragover={(ev) => dragOver(ev, target)}
            ondrop={(ev) => drop(ev, target)}
          >
            {#if e}
              <td class="name">
                <span aria-hidden="true">{icon[e.type] ?? '•'}</span>
                {pane.results ? relative(e.path) : e.name}{#if e.type === 'dir'}/{/if}
                {#if e.linkTarget}<span class="muted">→ {e.linkTarget}</span>{/if}
                {#if ext?.type === 'dir' && ext.totals && ext.totals.files > 0}
                  {@const t = ext.totals}
                  {#if !shown.some((c) => c.key === 'size')}{@render coverage(t)}{/if}
                  {#if t.missing || t.partial || t.errors}<span class="ext-note"
                      >{[t.missing && `${t.missing.toLocaleString()} missing`, t.partial && `${t.partial.toLocaleString()} partial`, t.errors && `${t.errors.toLocaleString()} unreadable`]
                        .filter(Boolean)
                        .join(' · ')}</span
                    >{/if}
                {:else if ext?.status === 'partial' && ext.data}
                  <span class="ext-note">{Math.floor(((ext.shared ?? 0) / ext.data) * 100)}% shared</span>
                {:else if ext?.status === 'copy'}
                  <span class="ext-note">copy</span>
                {/if}
                {#if pane.results?.matches?.[e.path]}
                  {@const m = pane.results.matches[e.path]}
                  <div class="snippet mono" title="Line {m.line}: {m.text}"><span class="muted">{m.line}:</span> {m.text}</div>
                {/if}
              </td>
              {#each shown as c (c.key)}
                {#if c.key === 'size'}
                  <td class="num">
                    {#if e.type !== 'dir'}{humanSize(e.size)}{:else if ext?.totals?.files}{@render coverage(ext.totals)}{:else if pane.dirSizes.has(e.path)}<span
                        class="computed"
                        title="Total size from the last disk-usage scan">{humanSize(pane.dirSizes.get(e.path)!)}</span
                      >{/if}
                  </td>
                {:else if c.key === 'disk'}
                  <td class="num muted">{humanSize(e.disk)}</td>
                {:else if c.key === 'mode'}
                  <td class="mono" title={octal(e.mode) + (e.acl ? ' + ACL' : '')}>{modeString(e.type, e.mode)}{e.acl ? '+' : ''}</td>
                {:else if c.key === 'owner'}
                  <td
                    class="mono"
                    class:mismatch={mismatch(e)}
                    class:orphan={!e.user || !e.group}
                    title={ownerNote(e)}
                  >
                    {e.user ?? e.uid}:{e.group ?? e.gid}
                  </td>
                {:else}
                  <td class="muted date">{fmtDate(e.mtime)}</td>
                {/if}
              {/each}
            {:else}
              <td class="name" colspan={1 + shown.length}><span aria-hidden="true">📁</span> ..</td>
            {/if}
          </tr>
        {/each}
      </tbody>
    </table>
    {#if pane.results && pane.resultEntries.length === 0}
      <p class="muted empty">No matches</p>
    {:else if !pane.results && !pane.stale && !pane.error && pane.entries.length === 0}
      <p class="muted empty">Empty directory — drop files here to upload</p>
    {:else if !pane.stale && pane.visible.length === 0 && (pane.filter || !settings.showHidden)}
      <p class="muted empty">Nothing matches{pane.filter ? ` “${pane.filter}”` : ''}{!settings.showHidden ? ' (hidden files are not shown)' : ''}</p>
    {/if}
  </div>
  {#if pane.fs && !pane.results}
    <footer class="fsinfo" title="{humanSize(pane.fs.free)} free including space reserved for root">
      {humanSize(pane.fs.avail)} free of {humanSize(pane.fs.total)} · {pane.fs.type}{pane.fs.reflink ? ' · reflinks' : ''}
    </footer>
  {/if}
</section>

<style>
  .pane {
    display: flex;
    flex-direction: column;
    min-width: 0;
    min-height: 0;
    border: 1px solid var(--border);
    border-radius: 8px;
    overflow: hidden;
  }
  .pane.active { border-color: var(--accent); }
  .pane.droptarget { outline: 2px dashed var(--accent); outline-offset: -2px; }
  header {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 10px;
    border-bottom: 1px solid var(--border);
    background: var(--hover);
  }
  .crumbs { display: flex; flex-wrap: wrap; gap: 2px; align-items: center; color: var(--muted); flex: 1; min-width: 0; }
  .count { color: var(--muted); font-size: 12px; white-space: nowrap; }
  header button:not(.link) { padding: 0 8px; }
  .body { overflow: auto; flex: 1; }
  table { width: 100%; border-collapse: collapse; user-select: none; }
  th {
    text-align: left;
    font-weight: 500;
    color: var(--muted);
    padding: 4px 8px;
    border-bottom: 1px solid var(--border);
    position: sticky;
    top: 0;
    background: var(--bg);
  }
  td { padding: 3px 8px; white-space: nowrap; cursor: default; }
  tbody tr:hover { background: var(--hover); }
  tr.selected { background: var(--selected); }
  tr.selected:hover { background: var(--selected); }
  tr.cursor td { box-shadow: inset 0 1px var(--accent), inset 0 -1px var(--accent); }
  tr.droptarget td { background: var(--accent); color: #fff; }
  .num { text-align: right; }
  .name { width: 100%; white-space: normal; word-break: break-all; }
  .snippet { font-size: 12px; opacity: 0.85; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; max-width: 0; min-width: 100%; }
  .muted { color: var(--muted); }
  .empty { text-align: center; padding: 24px; }
  .hidden { display: none; }
  .pathinput { flex: 1; min-width: 0; padding: 1px 6px; }
  .crumbs { cursor: text; }
  .filter { width: 9em; padding: 1px 6px; font-size: 12px; }
  .filter.hidden { display: inline-block; width: 0; padding: 0; border: 0; }
  th { padding: 0; }
  button.sort {
    border: none;
    background: none;
    color: inherit;
    font: inherit;
    padding: 4px 8px;
    width: 100%;
    text-align: inherit;
    border-radius: 0;
  }
  th.num button.sort { text-align: right; }
  .arrow { font-size: 9px; margin-left: 4px; }
  tr.cmp-only td { background: color-mix(in srgb, var(--ok) 14%, transparent); }
  tr.cmp-diff td { background: color-mix(in srgb, var(--warn) 18%, transparent); }
  tr.ext-shared td { background: color-mix(in srgb, var(--ok) 9%, transparent); }
  tr.ext-copy td { background: color-mix(in srgb, var(--accent) 14%, transparent); }
  tr.ext-partial td { background: color-mix(in srgb, var(--warn) 20%, transparent); }
  tr.ext-missing td { background: color-mix(in srgb, var(--danger) 16%, transparent); }
  tr.ext-error td { color: var(--danger); }
  .ext-bar {
    display: inline-flex;
    flex: none;
    width: 60px;
    height: 6px;
    margin-left: 8px;
    vertical-align: middle;
    border-radius: 3px;
    overflow: hidden;
    background: var(--border);
  }
  .ext-bar .seg { height: 100%; }
  .ext-bar .shared { background: var(--ok); }
  .ext-bar .copy { background: var(--accent); }
  .ext-bar .missing { background: var(--danger); }
  .ext-note { margin-left: 6px; font-size: 11px; color: var(--muted); white-space: nowrap; word-break: normal; }
  .results-bar { display: flex; align-items: center; gap: 8px; flex: 1; min-width: 0; }
  .results-bar span { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .results-bar button { padding: 0 8px; }
  .computed { font-style: italic; color: var(--muted); }
  td.mismatch { color: var(--warn); }
  td.orphan { color: var(--danger); }
  .fsinfo {
    border-top: 1px solid var(--border);
    padding: 3px 10px;
    font-size: 12px;
    color: var(--muted);
    background: var(--hover);
  }
  /* Fades in after a short delay so fast loads don't flash. */
  .loading {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 24px 12px;
    color: var(--muted);
    justify-content: center;
    animation: appear 0.2s 0.15s both;
  }
  @keyframes appear {
    from { opacity: 0; }
    to { opacity: 1; }
  }
  .spinner {
    width: 16px;
    height: 16px;
    border: 2px solid var(--border);
    border-top-color: var(--accent);
    border-radius: 50%;
    animation: spin 0.8s linear infinite;
    display: inline-block;
    vertical-align: middle;
  }
  .spinner.small { width: 10px; height: 10px; border-width: 2px; margin-right: 4px; }
  @keyframes spin {
    to { transform: rotate(360deg); }
  }
  .error { padding: 0 10px; }
  @media (max-width: 1100px) {
    .date { display: none; }
  }
  button.link { border: none; background: none; padding: 0 2px; color: var(--accent); font: inherit; }
  button.link:hover { text-decoration: underline; }
</style>
