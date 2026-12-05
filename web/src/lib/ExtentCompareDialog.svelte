<script lang="ts">
  import { untrack } from 'svelte'
  import { api, type Job } from './api'
  import Modal from './Modal.svelte'

  let {
    source: initialSource,
    reference: initialReference,
    copies: initialCopies = true,
    onclose,
    onstart,
  }: {
    source: string
    reference: string
    copies?: boolean
    onclose: () => void
    /** Called with the submitted job and its options. */
    onstart: (job: Job, copies: boolean) => void
  } = $props()

  let source = $state(untrack(() => initialSource))
  let reference = $state(untrack(() => initialReference))
  let copies = $state(untrack(() => initialCopies))
  let busy = $state(false)
  let error = $state('')

  async function submit() {
    busy = true
    error = ''
    try {
      const job = await api.jobs.submit({ kind: 'extentcompare', paths: [source.trim(), reference.trim()], extents: { copies } })
      onstart(job, copies)
    } catch (e) {
      error = (e as Error).message
      busy = false
    }
  }
</script>

<Modal title="Compare extents" submitLabel="Compare" {busy} {error} onsubmit={submit} {onclose}>
  <p class="muted">
    Checks whether every file in the source folder is also stored in the reference folder: sharing the same data on disk
    (reflinks, deduplication, hard links), or as an identical copy. Both folders must be on the same btrfs or xfs filesystem.
  </p>
  <label for="ext-src">Source (the folder to check, e.g. Downloads)</label>
  <input id="ext-src" class="mono" bind:value={source} style="width: 100%" autocomplete="off" />
  <div class="swap">
    <button type="button" onclick={() => ([source, reference] = [reference, source])} title="Swap source and reference">⇅ Swap</button>
  </div>
  <label for="ext-ref">Reference (where the files should be, e.g. a curated library)</label>
  <input id="ext-ref" class="mono" bind:value={reference} style="width: 100%" autocomplete="off" />
  <label class="check">
    <input type="checkbox" bind:checked={copies} />
    Find plain copies: compare the content of unshared files with same-size reference files
  </label>
  <p class="muted small">
    Small files stored inline in btrfs metadata can never share extents, so they're always compared by content.
  </p>
</Modal>

<style>
  .swap { display: flex; justify-content: center; margin: 4px 0; }
  .swap button { padding: 1px 10px; }
  .small { font-size: 12px; }
</style>
