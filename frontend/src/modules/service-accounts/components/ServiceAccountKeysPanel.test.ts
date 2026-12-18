// @vitest-environment jsdom

import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ServiceAccountKeysPanel from './ServiceAccountKeysPanel.vue'

const mocks = vi.hoisted(() => ({
  listServiceAccountTokens: vi.fn(),
  createServiceAccountToken: vi.fn(),
}))

vi.mock('../api/serviceAccounts', () => ({
  createServiceAccountToken: mocks.createServiceAccountToken,
  listServiceAccountTokens: mocks.listServiceAccountTokens,
  revokeServiceAccountToken: vi.fn(),
  serviceAccountKeys: { tokens: (id: string) => ['service-accounts', id, 'tokens'] },
}))

function mountPanel(attachTo?: HTMLElement) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return mount(ServiceAccountKeysPanel, {
    attachTo,
    props: {
      account: { id: 'account-1', name: 'Payments CI', username: 'payments-ci', description: '', createdAt: '2026-08-11T00:00:00Z' },
    },
    global: { plugins: [[VueQueryPlugin, { queryClient }]] },
  })
}

describe('ServiceAccountKeysPanel', () => {
  beforeEach(() => {
    mocks.listServiceAccountTokens.mockReset()
    mocks.createServiceAccountToken.mockReset()
    mocks.listServiceAccountTokens.mockResolvedValue({
      items: [
        { id: 'key-1', publicId: 'key-1', name: 'CI', serviceAccountId: 'account-1', access: 'registry', createdAt: '2026-08-11T00:00:00Z' },
        { id: 'key-2', publicId: 'key-2', name: 'Deploy', serviceAccountId: 'account-1', access: 'metadata', lifecycleConfig: true, createdAt: '2026-08-11T00:00:00Z' },
        { id: 'key-3', publicId: 'key-3', name: 'Gateway', serviceAccountId: 'account-1', access: 'metadata', createdAt: '2026-08-11T00:00:00Z' },
        { id: 'key-4', publicId: 'key-4', name: 'Release', serviceAccountId: 'account-1', access: 'registry', lifecycleConfig: true, createdAt: '2026-08-11T00:00:00Z' },
      ],
      activeCount: 3,
      maxActiveCount: 3,
      nextCursor: 'next-page',
    })
  })

  it('uses the server-wide active count and renders token pagination', async () => {
    const wrapper = mountPanel()
    await flushPromises()

    expect(wrapper.findAll('button').find((button) => button.text().includes('New key'))?.attributes('disabled')).toBeDefined()
    expect(wrapper.find('[aria-label="Pagination"]').exists()).toBe(true)

    await wrapper.findAll('button').find((button) => button.text() === 'Next')!.trigger('click')
    await flushPromises()

    expect(mocks.listServiceAccountTokens).toHaveBeenCalledWith('account-1', 'next-page')
  })

  it('creates a key from a dialog with the calendar expiration picker', async () => {
    mocks.listServiceAccountTokens.mockResolvedValueOnce({ items: [], activeCount: 0, maxActiveCount: 3 })
    const wrapper = mountPanel(document.body)
    await flushPromises()

    const trigger = wrapper.findAll('button').find((button) => button.text().includes('New key'))!
    trigger.element.focus()
    await trigger.trigger('click')

    expect(wrapper.get('dialog[aria-labelledby="create-access-key-title"]').text()).toContain('Create access key')
    expect(wrapper.find('dialog [aria-label="Previous month"]').exists()).toBe(true)
    expect(wrapper.find('dialog input[type="datetime-local"]').exists()).toBe(false)

    await wrapper.get('dialog[aria-labelledby="create-access-key-title"]').trigger('cancel')
    await flushPromises()
    expect(document.activeElement).toBe(trigger.element)
    wrapper.unmount()
  })

  it('shows each key access level combined with the lifecycle configuration grant', async () => {
    const wrapper = mountPanel()
    await flushPromises()

    const badges = wrapper.findAll('.key-row').map((row) => row.findAll('.key-meta > *').map((badge) => badge.text()).slice(0, -1))
    expect(badges).toHaveLength(4)
    expect(badges[0]).toEqual(['Registry', 'Active', 'Last used never'])
    expect(badges[1]).toEqual(['Metadata only', '+ Lifecycle configuration', 'Active', 'Last used never'])
    expect(badges[2]).toEqual(['Metadata only', 'Active', 'Last used never'])
    expect(badges[3]).toEqual(['Registry', '+ Lifecycle configuration', 'Active', 'Last used never'])
  })

  it('provisions either access level with or without the lifecycle configuration grant', async () => {
    mocks.listServiceAccountTokens.mockResolvedValue({ items: [], activeCount: 0, maxActiveCount: 3 })
    mocks.createServiceAccountToken.mockResolvedValue({ token: {}, secret: 'grm_public_secret' })
    const wrapper = mountPanel(document.body)
    await flushPromises()

    const createWith = async (keyName: string, access: 'registry' | 'metadata', lifecycleConfig: boolean) => {
      await wrapper.findAll('button').find((button) => button.text().includes('New key'))!.trigger('click')
      const dialog = wrapper.get('dialog[aria-labelledby="create-access-key-title"]')
      const registry = dialog.get<HTMLInputElement>('input[type="radio"][value="registry"]')
      const metadata = dialog.get<HTMLInputElement>('input[type="radio"][value="metadata"]')
      const grant = dialog.get<HTMLInputElement>('input[type="checkbox"][name="key-lifecycle-config"]')
      expect(registry.element.checked).toBe(true)
      expect(grant.element.checked).toBe(false)
      await dialog.get('input[required]').setValue(keyName)
      if (lifecycleConfig) await grant.setValue(true)
      if (access === 'metadata') await metadata.setValue(true)
      expect(registry.element.checked).toBe(access === 'registry')
      expect(metadata.element.checked).toBe(access === 'metadata')
      expect(grant.element.checked).toBe(lifecycleConfig)
      await dialog.get('form').trigger('submit')
      await flushPromises()
      const [, body] = mocks.createServiceAccountToken.mock.lastCall!
      expect(body).toMatchObject({ name: keyName, access })
      expect('lifecycleConfig' in body).toBe(lifecycleConfig)
      if (lifecycleConfig) expect(body.lifecycleConfig).toBe(true)
    }

    await createWith('Pipeline', 'registry', false)
    await createWith('Gateway', 'metadata', false)
    await createWith('Retention', 'metadata', true)
    await createWith('Release', 'registry', true)
    expect(mocks.createServiceAccountToken).toHaveBeenCalledTimes(4)
    wrapper.unmount()
  })
})
