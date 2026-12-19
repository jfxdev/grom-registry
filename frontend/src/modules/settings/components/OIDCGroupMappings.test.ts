// @vitest-environment jsdom

import { APIError } from '@/shared/api/client'
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import OIDCGroupMappings from './OIDCGroupMappings.vue'

const mocks = vi.hoisted(() => ({
  getOIDCSettings: vi.fn(),
  listOIDCGroupMappings: vi.fn(),
  createOIDCGroupMapping: vi.fn(),
  deleteOIDCGroupMapping: vi.fn(),
  listProjects: vi.fn(),
  restore: vi.fn(),
}))

vi.mock('@/modules/auth/store/session', () => ({
  useSessionStore: () => ({ restore: mocks.restore }),
}))

vi.mock('@/modules/settings/api/settings', () => ({
  oidcKeys: { settings: ['oidc-settings'], mappings: ['oidc-group-mappings'] },
  getOIDCSettings: mocks.getOIDCSettings,
  listOIDCGroupMappings: mocks.listOIDCGroupMappings,
  createOIDCGroupMapping: mocks.createOIDCGroupMapping,
  deleteOIDCGroupMapping: mocks.deleteOIDCGroupMapping,
}))

vi.mock('@/modules/projects/api/projects', () => ({
  listProjects: mocks.listProjects,
  projectKeys: { all: ['projects'] },
}))

const enabledSettings = {
  enabled: true,
  displayName: 'Pocket ID',
  issuer: 'https://id.example.com',
  redirectUri: 'https://grom.example.com/auth/oidc/callback',
  groupsClaim: 'groups',
  scopes: ['openid', 'email', 'profile', 'groups'],
  autoCreateUsers: false,
  linkedUsers: 2,
}

function mountSection() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return mount(OIDCGroupMappings, { attachTo: document.body, global: { plugins: [[VueQueryPlugin, { queryClient }]] } })
}

async function choose(wrapper: ReturnType<typeof mountSection>, ariaLabel: string, text: string) {
  const search = wrapper.get(`input[aria-label="${ariaLabel}"]`)
  await search.trigger('focus')
  await new Promise((resolve) => window.setTimeout(resolve, 0))
  await search.setValue(text)
  await flushPromises()
  const option = Array.from(document.querySelectorAll<HTMLElement>('[role="option"]')).find((candidate) => candidate.textContent?.includes(text))
  expect(option, `option ${text}`).toBeDefined()
  option!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
  await flushPromises()
}

describe('OIDCGroupMappings', () => {
  let wrapper: ReturnType<typeof mountSection> | undefined

  beforeEach(() => {
    HTMLElement.prototype.scrollIntoView = () => {}
    for (const mock of Object.values(mocks)) mock.mockReset()
    mocks.getOIDCSettings.mockResolvedValue(enabledSettings)
    mocks.listOIDCGroupMappings.mockResolvedValue([])
    mocks.listProjects.mockResolvedValue({ items: [{ id: 'p1', slug: 'payments', name: 'Payments' }] })
    mocks.restore.mockResolvedValue(undefined)
  })

  afterEach(() => {
    wrapper?.unmount()
    wrapper = undefined
    document.body.replaceChildren()
  })

  it('explains how to enable single sign-on when it is not configured', async () => {
    mocks.getOIDCSettings.mockResolvedValue({ enabled: false, autoCreateUsers: false, linkedUsers: 0 })
    wrapper = mountSection()
    await flushPromises()

    expect(wrapper.text()).toContain('Not configured')
    expect(wrapper.text()).toContain('GROM_OIDC_ISSUER_URL')
    expect(mocks.listOIDCGroupMappings).not.toHaveBeenCalled()
  })

  it('shows the provider settings and existing mappings', async () => {
    mocks.listOIDCGroupMappings.mockResolvedValue([
      { id: 'm1', group: 'grom-admins', target: 'administrator', createdAt: '2026-12-19T00:00:00Z' },
      { id: 'm2', group: 'payments-dev', target: 'project', project: { id: 'p1', slug: 'payments', name: 'Payments' }, role: 'writer', createdAt: '2026-12-19T00:00:00Z' },
    ])
    wrapper = mountSection()
    await flushPromises()

    expect(wrapper.text()).toContain('https://grom.example.com/auth/oidc/callback')
    expect(wrapper.text()).toContain('openid email profile groups')
    expect(wrapper.text()).toContain('Grom administrator')
    expect(wrapper.text()).toContain('writer in Payments')
  })

  it('maps a group to the administrator role', async () => {
    mocks.createOIDCGroupMapping.mockResolvedValue({ id: 'm1', group: 'grom-admins', target: 'administrator', createdAt: '2026-12-19T00:00:00Z' })
    wrapper = mountSection()
    await flushPromises()

    await wrapper.get('input[placeholder="grom-admins"]').setValue(' grom-admins ')
    await choose(wrapper, 'Mapping target', 'Grom administrator')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(mocks.createOIDCGroupMapping).toHaveBeenCalledWith({ group: 'grom-admins', target: 'administrator' })
    expect(mocks.listOIDCGroupMappings).toHaveBeenCalledTimes(2)
  })

  it('maps a group to a project role', async () => {
    mocks.createOIDCGroupMapping.mockResolvedValue({})
    wrapper = mountSection()
    await flushPromises()

    await wrapper.get('input[placeholder="grom-admins"]').setValue('payments-dev')
    await wrapper.get('form').trigger('submit')
    expect(wrapper.get('[role="alert"]').text()).toContain('Choose the project')

    await choose(wrapper, 'Mapped project', 'Payments (payments)')
    await choose(wrapper, 'Mapped project role', 'Writer')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(mocks.createOIDCGroupMapping).toHaveBeenCalledWith({ group: 'payments-dev', target: 'project', project: 'payments', role: 'writer' })
  })

  it('reports a duplicate mapping and deletes an existing one', async () => {
    mocks.listOIDCGroupMappings.mockResolvedValue([{ id: 'm1', group: 'grom-viewers', target: 'viewer', createdAt: '2026-12-19T00:00:00Z' }])
    mocks.createOIDCGroupMapping.mockRejectedValue(new APIError(409, 'mapping_exists', 'This group already has a mapping for that target'))
    mocks.deleteOIDCGroupMapping.mockResolvedValue(undefined)
    wrapper = mountSection()
    await flushPromises()

    await wrapper.get('input[placeholder="grom-admins"]').setValue('grom-viewers')
    await choose(wrapper, 'Mapping target', 'Grom viewer')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('already has a mapping')

    await wrapper.get('button[aria-label="Delete mapping for grom-viewers"]').trigger('click')
    await flushPromises()
    expect(mocks.deleteOIDCGroupMapping).toHaveBeenCalledWith('m1', expect.any(Object))
  })

  it('offers every project, however many pages they span', async () => {
    mocks.listProjects
      .mockResolvedValueOnce({ items: [{ id: 'p1', slug: 'payments', name: 'Payments' }], nextCursor: 'page-2' })
      .mockResolvedValueOnce({ items: [{ id: 'p2', slug: 'billing', name: 'Billing' }] })
    mocks.createOIDCGroupMapping.mockResolvedValue({})
    wrapper = mountSection()
    await flushPromises()

    expect(mocks.listProjects).toHaveBeenNthCalledWith(1, '', 100)
    expect(mocks.listProjects).toHaveBeenNthCalledWith(2, 'page-2', 100)
    await wrapper.get('input[placeholder="grom-admins"]').setValue('billing-dev')
    await choose(wrapper, 'Mapped project', 'Billing (billing)')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(mocks.createOIDCGroupMapping).toHaveBeenCalledWith({ group: 'billing-dev', target: 'project', project: 'billing', role: 'reader' })
  })

  it('reports an incomplete sync and refreshes the account and mappings', async () => {
    mocks.createOIDCGroupMapping.mockRejectedValue(new APIError(503, 'oidc_sync_incomplete', 'Linked users could not be updated, so the group mapping change was not applied. Try again.'))
    wrapper = mountSection()
    await flushPromises()

    await wrapper.get('input[placeholder="grom-admins"]').setValue('grom-admins')
    await choose(wrapper, 'Mapping target', 'Grom administrator')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(wrapper.get('[role="alert"]').text()).toContain('was not applied')
    expect(mocks.listOIDCGroupMappings).toHaveBeenCalledTimes(2)
    expect(mocks.restore).toHaveBeenCalled()
  })
})
