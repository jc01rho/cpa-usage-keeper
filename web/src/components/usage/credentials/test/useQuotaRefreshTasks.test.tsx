// @vitest-environment happy-dom

import { act, useEffect } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, fetchUsageQuotaCache, fetchUsageQuotaRefreshTask, refreshUsageQuotas } from '@/lib/api'
import type { UsageQuotaCheckResponse, UsageQuotaRefreshResponse, UsageQuotaRefreshTaskResponse } from '@/lib/types'
import { quotaIdentityKey } from '../quotaIdentity'
import { useQuotaRefreshTasks } from '../useQuotaRefreshTasks'
import { useQuotaCache } from '../useQuotaCache'

vi.mock('@/lib/api', async (importOriginal) => ({
  ...await importOriginal<typeof import('@/lib/api')>(),
  fetchUsageQuotaCache: vi.fn(),
  fetchUsageQuotaRefreshTask: vi.fn(),
  refreshUsageQuotas: vi.fn(),
}))

let latest: ReturnType<typeof useQuotaRefreshTasks> | null = null
let quotaCache: Record<string, UsageQuotaCheckResponse> = {}
function Harness({ enabled = true, onAuthRequired, authIndexes = ['auth-1'] }: { enabled?: boolean; onAuthRequired?: () => void; authIndexes?: string[] }) {
  const cache = useQuotaCache({ enabled, authIndexes, onAuthRequired })
  const result = useQuotaRefreshTasks({ enabled, currentAuthIndexes: authIndexes, quotaStateByAuthIndex: cache.quotaStateByAuthIndex, applyRefreshUpdates: cache.applyRefreshUpdates, onAuthRequired })
  useEffect(() => {
    latest = { ...result, resetQuotaRefreshTasks: () => { cache.resetQuotaCache(); result.resetQuotaRefreshTasks() } }
    quotaCache = cache.quotaResponseByAuthIndex
  }, [result, cache])
  return null
}

const submission: UsageQuotaRefreshResponse = { tasks: [{ authIndex: 'auth-1' }], rejected: [], accepted: 1, skipped: 0, limit: 1 }

describe('quota refresh task ownership', () => {
  let root: Root
  let container: HTMLDivElement

  beforeEach(() => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true
    vi.useFakeTimers()
    vi.mocked(fetchUsageQuotaCache).mockReset().mockResolvedValue({ items: [] })
    vi.mocked(refreshUsageQuotas).mockReset()
    vi.mocked(fetchUsageQuotaRefreshTask).mockReset()
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => root.unmount())
    container.remove()
    latest = null
    quotaCache = {}
    vi.useRealTimers()
  })

  it('does not submit a remote instance refresh to the legacy instance', async () => {
    const remote = quotaIdentityKey('instance-remote', 'shared')
    vi.mocked(refreshUsageQuotas).mockImplementation(async (_indexes, _signal, instanceId) => instanceId
      ? { tasks: [], rejected: [{ authIndex: 'shared', error: 'instance_unsupported' }], accepted: 0, skipped: 1, limit: 1 }
      : { tasks: [{ authIndex: 'shared' }], rejected: [], accepted: 1, skipped: 0, limit: 1 })
    vi.mocked(fetchUsageQuotaRefreshTask).mockResolvedValue({ authIndex: 'shared', status: 'completed', quota: { id: 'legacy', quota: [] } })
    await act(async () => root.render(<Harness />))

    await act(async () => latest!.refreshQuotaForAuthIndex(remote))

    expect(latest!.quotaStateByAuthIndex[remote]?.refreshStatus).toBe('failed')
    expect(quotaCache[remote]).toBeUndefined()
  })

  it('keeps accepted and rejected refreshes separate across instances', async () => {
    const legacy = quotaIdentityKey('instance-legacy', 'shared')
    const remote = quotaIdentityKey('instance-remote', 'shared')
    vi.mocked(refreshUsageQuotas).mockImplementation(async (_indexes, _signal, instanceId) => instanceId === 'instance-remote'
      ? { tasks: [], rejected: [{ authIndex: 'shared', error: 'instance_unsupported' }], accepted: 0, skipped: 1, limit: 1 }
      : { tasks: [{ authIndex: 'shared' }], rejected: [], accepted: 1, skipped: 0, limit: 1 })
    vi.mocked(fetchUsageQuotaRefreshTask).mockResolvedValue({ authIndex: 'shared', status: 'completed', quota: { id: 'legacy', quota: [] } })
    await act(async () => root.render(<Harness authIndexes={[legacy, remote]} />))

    await act(async () => latest!.refreshQuotaForCurrentCredentialPage())

    expect(quotaCache[legacy]?.id).toBe('legacy')
    expect(quotaCache[remote]).toBeUndefined()
    expect(latest!.quotaStateByAuthIndex[remote]?.refreshStatus).toBe('failed')
  })

  it('ignores an accepted POST returned after reset and lets a new manual refresh work', async () => {
    let resolveOld!: (value: UsageQuotaRefreshResponse) => void
    vi.mocked(refreshUsageQuotas)
      .mockImplementationOnce(() => new Promise((resolve) => { resolveOld = resolve }))
      .mockResolvedValueOnce(submission)
    vi.mocked(fetchUsageQuotaRefreshTask).mockResolvedValue({ authIndex: 'auth-1', status: 'completed', quota: { id: 'new', quota: [] } })
    await act(async () => root.render(<Harness />))
    let oldSubmit!: Promise<void>
    await act(async () => { oldSubmit = latest!.refreshQuotaForCurrentCredentialPage() })
    expect(latest!.quotaRefreshing).toBe(true)
    await act(async () => latest!.resetQuotaRefreshTasks())
    expect(latest!.quotaRefreshing).toBe(false)
    await act(async () => { resolveOld(submission); await oldSubmit })
    expect(latest!.quotaStateByAuthIndex).toEqual({})
    expect(fetchUsageQuotaRefreshTask).not.toHaveBeenCalled()

    await act(async () => latest!.refreshQuotaForAuthIndex('auth-1'))
    expect(refreshUsageQuotas).toHaveBeenCalledTimes(2)
    expect(latest!.quotaStateByAuthIndex['auth-1']?.refreshStatus).toBe('completed')
    expect(quotaCache['auth-1']?.id).toBe('new')
  })

  it('settles a disappeared 404 task without leaving queued status or reporting completion', async () => {
    vi.mocked(refreshUsageQuotas).mockResolvedValue(submission)
    vi.mocked(fetchUsageQuotaRefreshTask)
      .mockResolvedValueOnce({ authIndex: 'auth-1', status: 'completed', quota: { id: 'old', quota: [] } })
      .mockRejectedValueOnce(new ApiError('missing', 404))
    await act(async () => root.render(<Harness />))
    await act(async () => latest!.refreshQuotaForAuthIndex('auth-1'))
    expect(quotaCache['auth-1']?.id).toBe('old')
    await act(async () => latest!.refreshQuotaForAuthIndex('auth-1'))
    expect(latest!.quotaStateByAuthIndex['auth-1']).toBeUndefined()
    expect(quotaCache).toEqual({})
    await act(async () => vi.advanceTimersByTimeAsync(5_000))
    expect(fetchUsageQuotaRefreshTask).toHaveBeenCalledTimes(2)
  })

  it('discards a late polling GET after reset', async () => {
    let resolvePoll!: (value: UsageQuotaRefreshTaskResponse) => void
    vi.mocked(refreshUsageQuotas).mockResolvedValue(submission)
    vi.mocked(fetchUsageQuotaRefreshTask).mockImplementationOnce(() => new Promise((resolve) => { resolvePoll = resolve }))
    await act(async () => root.render(<Harness />))
    await act(async () => latest!.refreshQuotaForAuthIndex('auth-1'))
    const signal = vi.mocked(fetchUsageQuotaRefreshTask).mock.calls[0][1]!
    await act(async () => latest!.resetQuotaRefreshTasks())
    expect(signal.aborted).toBe(true)
    await act(async () => resolvePoll({ authIndex: 'auth-1', status: 'completed', quota: { id: 'old', quota: [] } }))
    expect(latest!.quotaStateByAuthIndex).toEqual({})
    expect(quotaCache).toEqual({})
  })

  it('does not publish a late quota POST error after the component unmounts', async () => {
    let rejectOld!: (error: Error) => void
    const onAuthRequired = vi.fn()
    vi.mocked(refreshUsageQuotas).mockImplementationOnce(() => new Promise((_resolve, reject) => { rejectOld = reject }))
    await act(async () => root.render(<Harness onAuthRequired={onAuthRequired} />))
    let submit!: Promise<void>
    await act(async () => { submit = latest!.refreshQuotaForAuthIndex('auth-1') })
    await act(async () => root.unmount())
    await act(async () => { rejectOld(new ApiError('unauthorized', 401)); await submit })
    expect(onAuthRequired).not.toHaveBeenCalled()
    expect(fetchUsageQuotaRefreshTask).not.toHaveBeenCalled()
  })
})
