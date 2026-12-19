// @vitest-environment jsdom

import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import SettingsPage from './SettingsPage.vue'

const mocks = vi.hoisted(() => ({
  getInstallationDiagnostics: vi.fn(),
  getGarbageCollectionOverview: vi.fn(),
  runGarbageCollection: vi.fn(),
  getOIDCSettings: vi.fn(),
}))

vi.mock('../api/settings', () => ({
  getInstallationDiagnostics: mocks.getInstallationDiagnostics,
  getGarbageCollectionOverview: mocks.getGarbageCollectionOverview,
  runGarbageCollection: mocks.runGarbageCollection,
  getOIDCSettings: mocks.getOIDCSettings,
  listOIDCGroupMappings: vi.fn().mockResolvedValue([]),
  createOIDCGroupMapping: vi.fn(),
  deleteOIDCGroupMapping: vi.fn(),
  oidcKeys: { settings: ['oidc-settings'], mappings: ['oidc-group-mappings'] },
}))

vi.mock('@/modules/auth/store/session', () => ({
  useSessionStore: () => ({ restore: vi.fn() }),
}))

function overview(overrides = {}) {
  return {
    schedule: { enabled: false, window: { start: '03:00', durationMinutes: 120, timezone: 'UTC' }, nextRunAt: null, lastAttempt: null },
    runs: [],
    ...overrides,
  }
}

function diagnostics(overrides = {}) {
  return {
    checkedAt: '2026-09-07T12:00:00Z',
    deployment: { profile: 'strict', insecureHttp: false },
    database: { kind: 'postgres', status: 'available' },
    migration: { status: 'current', appliedVersion: '202608300001', appliedAt: '2026-09-07T11:00:00Z' },
    signing: { status: 'loaded', algorithm: 'RS256', keyId: 'grom-default' },
    distribution: { status: 'available', apiVersion: 'registry/2.0' },
    storage: { status: 'available', usedBytes: 2048 },
    backup: { status: 'available', lastBackupAt: '2026-09-07T10:00:00Z' },
    ...overrides,
  }
}

function mountPage() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return mount(SettingsPage, { global: { plugins: [[VueQueryPlugin, { queryClient }]] } })
}

describe('SettingsPage', () => {
  beforeEach(() => {
    mocks.getInstallationDiagnostics.mockReset()
    mocks.runGarbageCollection.mockReset()
    mocks.getGarbageCollectionOverview.mockReset()
    mocks.getOIDCSettings.mockReset()
    mocks.getOIDCSettings.mockResolvedValue({ enabled: false, autoCreateUsers: false, linkedUsers: 0 })
    mocks.getInstallationDiagnostics.mockResolvedValue(diagnostics())
    mocks.getGarbageCollectionOverview.mockResolvedValue(overview())
    mocks.runGarbageCollection.mockResolvedValue({ reclaimedBytes: 1024, durationMs: 4000 })
  })

  it('renders live diagnostics and refreshes them manually', async () => {
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).toContain('Installation')
    expect(wrapper.text()).toContain('Diagnostics')
    expect(wrapper.text()).toContain('PostgreSQL')
    expect(wrapper.text()).toContain('202608300001')
    expect(wrapper.text()).toContain('registry/2.0')
    expect(wrapper.text()).toContain('RS256')
    expect(wrapper.text()).toContain('grom-default')
    expect(wrapper.text()).toContain('Last backup')
    expect(wrapper.text()).toContain('Maintenance')
    expect(wrapper.text()).toContain('Run garbage collection')

    await wrapper.get('[aria-label="Refresh diagnostics"]').trigger('click')
    await flushPromises()
    expect(mocks.getInstallationDiagnostics).toHaveBeenCalledTimes(2)
  })

  it('keeps partial diagnostics useful and disables maintenance when storage is unavailable', async () => {
    mocks.getInstallationDiagnostics.mockResolvedValue(diagnostics({
      deployment: { profile: 'permissive', insecureHttp: true },
      migration: { status: 'pending', appliedVersion: null, appliedAt: null },
      signing: { status: 'unavailable', algorithm: null, keyId: null },
      distribution: { status: 'available', apiVersion: null },
      storage: { status: 'unavailable', usedBytes: null },
      backup: { status: 'available', lastBackupAt: null },
    }))
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).toContain('Pending')
    expect(wrapper.text()).toContain('Not reported')
    expect(wrapper.text()).toContain('No recovery point yet')
    expect(wrapper.text()).toContain('Insecure HTTP')
    const garbageCollection = wrapper.findAll('button').find((button) => button.text().includes('Run garbage collection'))
    expect(garbageCollection?.attributes('disabled')).toBeDefined()
  })

  it('keeps garbage collection in the maintenance section and refreshes diagnostics after completion', async () => {
    const wrapper = mountPage()
    await flushPromises()

    const garbageCollection = wrapper.findAll('button').find((button) => button.text().includes('Run garbage collection'))
    await garbageCollection!.trigger('click')
    await flushPromises()

    expect(mocks.runGarbageCollection).toHaveBeenCalledOnce()
    expect(wrapper.text()).toContain('Reclaimed')
    expect(mocks.getInstallationDiagnostics).toHaveBeenCalledTimes(2)
  })

  it('reports sizes with size units and shows the collection schedule and history', async () => {
    mocks.getInstallationDiagnostics.mockResolvedValue(diagnostics({ storage: { status: 'available', usedBytes: 2_500_000_000 } }))
    mocks.getGarbageCollectionOverview.mockResolvedValue(overview({
      schedule: {
        enabled: true,
        window: { start: '04:00', durationMinutes: 90, timezone: 'America/Sao_Paulo' },
        nextRunAt: '2026-12-19T07:00:00Z',
        lastAttempt: { status: 'completed', message: 'Reclaimed 980.3 MB in 12s.', windowAt: '2026-12-18T07:00:00Z', runId: 'run-1', startedAt: '2026-12-18T07:01:00Z', completedAt: '2026-12-18T07:01:12Z', updatedAt: '2026-12-18T07:01:12Z' },
      },
      runs: [
        { id: 'run-1', trigger: 'scheduled', status: 'completed', message: 'Collection completed.', startedAt: '2026-12-18T07:01:00Z', completedAt: '2026-12-18T07:01:12Z', durationMs: 12000, bytesBefore: 3_000_000_000, bytesAfter: 2_019_700_000, reclaimedBytes: 980_300_000 },
      ],
    }))
    mocks.runGarbageCollection.mockResolvedValue({ reclaimedBytes: 980_300_000, durationMs: 4000 })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).toMatch(/2[.,]5 GB/)
    expect(wrapper.text()).toContain('Scheduled collection')
    expect(wrapper.text()).toContain('Daily at 04:00 (America/Sao_Paulo) for 1h 30m')
    expect(wrapper.text()).toContain('Next run')
    expect(wrapper.text()).toContain('Reclaimed 980.3 MB in 12s.')
    expect(wrapper.text()).toContain('Recent collections')
    expect(wrapper.text()).toMatch(/Reclaimed 980[.,]3 MB/)
    expect(wrapper.text()).toContain('12s')

    const garbageCollection = wrapper.findAll('button').find((button) => button.text().includes('Run garbage collection'))
    await garbageCollection!.trigger('click')
    await flushPromises()
    expect(wrapper.text()).toMatch(/Reclaimed 980[.,]3 MB in 4s\./)
    expect(wrapper.text()).not.toContain('mi bytes')
    expect(mocks.getGarbageCollectionOverview).toHaveBeenCalledTimes(2)
  })
})
