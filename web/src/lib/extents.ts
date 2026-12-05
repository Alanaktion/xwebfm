import type { ExtentNode, ExtentReport, ExtentStatus, ExtentTotals } from './api'
import { humanSize, joinPath } from './format'

/** How a row is shown: a file's status, or a folder's rolled-up one. */
export type ExtentShade = Exclude<ExtentStatus, 'empty'> | 'none'

/** Rolls a folder's totals up into one status. */
export function folderStatus(t: ExtentTotals | undefined): ExtentShade {
  if (!t) return 'none'
  const present = t.shared + t.copy
  const problems = t.missing + t.partial + t.errors
  if (present + problems === 0) return 'none' // only empty files, or nothing
  if (problems === 0) return t.copy && !t.shared ? 'copy' : 'shared'
  if (present === 0 && t.partial === 0) return t.errors && !t.missing ? 'error' : 'missing'
  return 'partial'
}

export function shade(n: ExtentNode): ExtentShade {
  if (n.type === 'dir') return folderStatus(n.totals)
  return !n.status || n.status === 'empty' ? 'none' : n.status
}

/** Whether a node needs attention: missing, partly shared, or unreadable. */
export function isProblem(n: ExtentNode): boolean {
  if (n.type === 'dir') {
    const t = n.totals
    return !!t && t.missing + t.partial + t.errors > 0
  }
  return n.status === 'missing' || n.status === 'partial' || n.status === 'error'
}

const pct = (a: number, b: number) => (b ? `${Math.floor((a / b) * 1000) / 10}%` : '0%')

/** Tooltip text for a row. */
export function describe(n: ExtentNode, refName: string): string {
  const where = n.match ? ` ${refName}/${n.match}` : ''
  if (n.type === 'dir') {
    const t = n.totals
    if (!t || !t.files) return 'No files'
    const parts = [`${t.files.toLocaleString()} files`]
    if (t.shared) parts.push(`${t.shared.toLocaleString()} shared`)
    if (t.copy) parts.push(`${t.copy.toLocaleString()} copies`)
    if (t.partial) parts.push(`${t.partial.toLocaleString()} partial`)
    if (t.missing) parts.push(`${t.missing.toLocaleString()} missing`)
    if (t.errors) parts.push(`${t.errors.toLocaleString()} unreadable`)
    if (t.empty) parts.push(`${t.empty.toLocaleString()} empty`)
    return parts.join(' · ') + (t.missingBytes ? `\n${humanSize(t.missingBytes)} not in ${refName}` : '')
  }
  switch (n.status) {
    case 'shared':
      return `Shares all its extents with${where || ` files in ${refName}`}`
    case 'copy':
      return `Identical copy of${where}, but stored separately (not sharing extents)` +
        (n.inline ? '\nSmall file stored inline in metadata, which can never share extents' : '')
    case 'partial':
      return `${pct(n.shared ?? 0, n.data ?? 0)} of its data is shared${where ? ` (with${where})` : ''}`
    case 'missing':
      return `Not in ${refName}: no shared extents or identical copy` + (n.inline ? '\nSmall file stored inline in metadata' : '')
    case 'error':
      return `Couldn't read: ${n.error ?? 'unknown error'}`
    case 'empty':
      return 'Empty file'
  }
  return ''
}

/** An extent comparison result, indexed by absolute path. */
export class ExtentView {
  readonly report: ExtentReport
  readonly refName: string
  #byPath = new Map<string, ExtentNode>()

  constructor(report: ExtentReport) {
    this.report = report
    this.refName = report.reference.split('/').pop() || '/'
    const visit = (dir: string, n: ExtentNode) => {
      for (const c of n.children ?? []) {
        const p = joinPath(dir, c.name)
        this.#byPath.set(p, c)
        if (c.children) visit(p, c)
      }
    }
    this.#byPath.set(report.source, report.root)
    visit(report.source, report.root)
  }

  get totals(): ExtentTotals {
    return this.report.root.totals!
  }

  get(path: string): ExtentNode | undefined {
    return this.#byPath.get(path)
  }

  /** Whether path is the source or reference root or inside one. */
  covers(path: string): boolean {
    return [this.report.source, this.report.reference].some(
      (r) => path === r || path.startsWith(r === '/' ? r : r + '/'),
    )
  }

  /** Paths of problem files (missing, partial, unreadable), largest first. */
  problemFiles(): string[] {
    const out: { path: string; size: number }[] = []
    for (const [path, n] of this.#byPath) {
      if (n.type !== 'dir' && isProblem(n)) out.push({ path, size: n.size ?? 0 })
    }
    return out.sort((a, b) => b.size - a.size).map((f) => f.path)
  }
}
