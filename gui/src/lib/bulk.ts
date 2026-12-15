import { apiErrorMessage } from '@/services/api'

export interface BulkFailure<T> {
  item: T
  error: string
}

export interface BulkResult<T> {
  succeeded: T[]
  failed: BulkFailure<T>[]
}

// runBulk applies action to every item, a few at a time so a long selection
// does not flood the server, and reports which succeeded and why the others
// failed. It never throws: one failure does not stop the others.
export async function runBulk<T>(
  items: T[],
  action: (item: T) => Promise<unknown>,
  fallbackError: string,
  concurrency = 4,
): Promise<BulkResult<T>> {
  const outcome: ({ ok: true } | { ok: false; error: string })[] = new Array(items.length)
  let next = 0
  async function worker() {
    while (next < items.length) {
      const i = next++
      try {
        await action(items[i]!)
        outcome[i] = { ok: true }
      } catch (e) {
        outcome[i] = { ok: false, error: apiErrorMessage(e, fallbackError) }
      }
    }
  }
  await Promise.all(Array.from({ length: Math.min(concurrency, items.length) }, worker))

  const result: BulkResult<T> = { succeeded: [], failed: [] }
  items.forEach((item, i) => {
    const o = outcome[i]!
    if (o.ok) result.succeeded.push(item)
    else result.failed.push({ item, error: o.error })
  })
  return result
}

// BulkSummaryData is what BulkSummary shows of a bulk action.
export interface BulkSummaryData {
  action: string
  succeeded: number
  failures: { name: string; error: string }[]
}

// summarize turns a bulk result into what BulkSummary shows, naming each row
// it failed on.
export function summarize<T>(action: string, result: BulkResult<T>, name: (item: T) => string): BulkSummaryData {
  return {
    action,
    succeeded: result.succeeded.length,
    failures: result.failed.map((f) => ({ name: name(f.item), error: f.error })),
  }
}
