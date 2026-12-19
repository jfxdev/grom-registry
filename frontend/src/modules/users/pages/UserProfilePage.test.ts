// @vitest-environment jsdom

import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UserProfilePage from './UserProfilePage.vue'

const mocks = vi.hoisted(() => ({
  changePassword: vi.fn(),
  createViewerRegistryToken: vi.fn(),
  listViewerRegistryTokens: vi.fn(),
  revokeViewerRegistryToken: vi.fn(),
  getCurrentOIDCIdentity: vi.fn(),
  startCurrentOIDCLink: vi.fn(),
  unlinkCurrentOIDCIdentity: vi.fn(),
  replace: vi.fn(),
  restore: vi.fn(),
  query: {} as Record<string, string>,
  user: {
    id: '8a24b252-3aa7-4cc7-8384-52441dab9f1d',
    email: 'alex@example.com',
    username: 'alex',
    systemAdmin: false,
    systemViewer: false,
    createdAt: '2026-07-27T00:00:00Z',
  },
}))

vi.mock('@/modules/auth/api/session', () => ({
  changePassword: mocks.changePassword,
}))

vi.mock('@/modules/users/api/viewerRegistryTokens', () => ({
  createViewerRegistryToken: mocks.createViewerRegistryToken,
  listViewerRegistryTokens: mocks.listViewerRegistryTokens,
  revokeViewerRegistryToken: mocks.revokeViewerRegistryToken,
  viewerRegistryTokenKeys: { all: ['viewer-registry-tokens'] },
}))

vi.mock('@/modules/auth/api/oidc', async (importOriginal) => ({
  ...await importOriginal<typeof import('@/modules/auth/api/oidc')>(),
  getCurrentOIDCIdentity: mocks.getCurrentOIDCIdentity,
  startCurrentOIDCLink: mocks.startCurrentOIDCLink,
  unlinkCurrentOIDCIdentity: mocks.unlinkCurrentOIDCIdentity,
}))

vi.mock('vue-router', () => ({
  useRoute: () => ({ query: mocks.query }),
  useRouter: () => ({ replace: mocks.replace }),
}))

vi.mock('@/modules/auth/store/session', () => ({
  useSessionStore: () => ({
    user: mocks.user,
    restore: mocks.restore,
  }),
}))

function mountPage() {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false } },
  })
  return mount(UserProfilePage, {
    global: { plugins: [[VueQueryPlugin, { queryClient }]] },
  })
}

describe('UserProfilePage', () => {
  beforeEach(() => {
	    mocks.user.systemViewer = false
    mocks.changePassword.mockReset()
    mocks.createViewerRegistryToken.mockReset()
    mocks.listViewerRegistryTokens.mockReset()
    mocks.revokeViewerRegistryToken.mockReset()
    mocks.listViewerRegistryTokens.mockResolvedValue([])
    mocks.getCurrentOIDCIdentity.mockReset()
    mocks.startCurrentOIDCLink.mockReset()
    mocks.unlinkCurrentOIDCIdentity.mockReset()
    mocks.replace.mockReset()
    mocks.restore.mockReset()
    mocks.restore.mockResolvedValue(undefined)
    mocks.query = {}
    mocks.getCurrentOIDCIdentity.mockResolvedValue({ enabled: false, linked: false, passwordSet: true })
  })

  it('does not submit mismatched password confirmation', async () => {
    const wrapper = mountPage()
    const passwordInputs = wrapper.findAll('input[type="password"]')

    await passwordInputs[0]!.setValue('current-password')
    await passwordInputs[1]!.setValue('replacement-password')
    await passwordInputs[2]!.setValue('different-password')
    await wrapper.get('form').trigger('submit')

    expect(wrapper.get('[role="alert"]').text()).toContain('do not match')
    expect(mocks.changePassword).not.toHaveBeenCalled()
  })

  it('changes the password after confirming the current password', async () => {
    mocks.changePassword.mockResolvedValue(undefined)
    const wrapper = mountPage()
    const passwordInputs = wrapper.findAll('input[type="password"]')

    await passwordInputs[0]!.setValue('current-password')
    await passwordInputs[1]!.setValue('replacement-password')
    await passwordInputs[2]!.setValue('replacement-password')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(mocks.changePassword).toHaveBeenCalledWith(
      {
        currentPassword: 'current-password',
        newPassword: 'replacement-password',
      },
      expect.any(Object),
    )
    expect(wrapper.get('[role="status"]').text()).toContain('changed successfully')
  })

  it('lets Viewers create and reveal a read-only registry token', async () => {
    mocks.user.systemViewer = true
    mocks.createViewerRegistryToken.mockResolvedValue({ token: { id: 'token-1', publicId: 'public', name: 'Local Docker', createdAt: '2026-08-08T00:00:00Z' }, secret: 'grm_public_secret' })
    const wrapper = mountPage()
    await flushPromises()
    await wrapper.get('input[placeholder="Local registry client"]').setValue('Local Docker')
    await wrapper.findAll('form').find((form) => form.text().includes('Create read-only token'))!.trigger('submit')
    await flushPromises()
    expect(mocks.createViewerRegistryToken).toHaveBeenCalledWith({ name: 'Local Docker' })
    expect(wrapper.text()).toContain('grm_public_secret')
    expect(wrapper.text()).toContain('pull only')
  })

  it('requires a viewer to revoke the active token before creating another one', async () => {
    mocks.user.systemViewer = true
    mocks.listViewerRegistryTokens.mockResolvedValue([{ id: 'token-1', publicId: 'public', name: 'Local Docker', createdAt: '2026-08-08T00:00:00Z' }])
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).toContain('Revoke the active token before creating another one.')
    expect(wrapper.find('input[placeholder="Local registry client"]').exists()).toBe(false)
  })

  it('hides single sign-on when it is not configured', async () => {
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).not.toContain('Single sign-on')
  })

  it('starts linking the signed-in account with the identity provider', async () => {
    mocks.getCurrentOIDCIdentity.mockResolvedValue({ enabled: true, displayName: 'Pocket ID', linked: false, passwordSet: true })
    mocks.startCurrentOIDCLink.mockResolvedValue({ authorizationUrl: 'https://id.example.com/authorize?state=abc' })
    const assign = vi.fn()
    vi.stubGlobal('location', { ...window.location, assign })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).toContain('Not linked')
    await wrapper.findAll('button').find((button) => button.text().includes('Link Pocket ID'))!.trigger('click')
    await flushPromises()

    expect(mocks.startCurrentOIDCLink).toHaveBeenCalled()
    expect(assign).toHaveBeenCalledWith('https://id.example.com/authorize?state=abc')
    vi.unstubAllGlobals()
  })

  it('confirms a completed link and clears the callback query', async () => {
    mocks.query = { oidc: 'linked' }
    mocks.getCurrentOIDCIdentity.mockResolvedValue({ enabled: true, displayName: 'Pocket ID', linked: true, passwordSet: true, lastLoginAt: null })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.text()).toContain('Your account is now linked.')
    expect(mocks.replace).toHaveBeenCalledWith({ query: {} })
  })

  it('reports a link failure returned by the callback', async () => {
    mocks.query = { oidc_error: 'already_linked' }
    mocks.getCurrentOIDCIdentity.mockResolvedValue({ enabled: true, displayName: 'Pocket ID', linked: false, passwordSet: true })
    const wrapper = mountPage()
    await flushPromises()

    expect(wrapper.get('[role="alert"]').text()).toContain('already linked to another Grom account')
  })

  it('unlinks the identity and refreshes the status', async () => {
    mocks.getCurrentOIDCIdentity.mockResolvedValue({ enabled: true, displayName: 'Pocket ID', linked: true, passwordSet: true, lastLoginAt: null })
    mocks.unlinkCurrentOIDCIdentity.mockResolvedValue(undefined)
    const wrapper = mountPage()
    await flushPromises()

    await wrapper.findAll('button').find((button) => button.text().includes('Unlink Pocket ID'))!.trigger('click')
    await flushPromises()

    expect(mocks.unlinkCurrentOIDCIdentity).toHaveBeenCalled()
    expect(mocks.getCurrentOIDCIdentity).toHaveBeenCalledTimes(2)
    // Unlinking can revoke group-granted roles, so the session is reloaded.
    expect(mocks.restore).toHaveBeenCalled()
  })

  it('keeps the only sign-in method of an account without a password', async () => {
    mocks.getCurrentOIDCIdentity.mockResolvedValue({ enabled: true, displayName: 'Pocket ID', linked: true, passwordSet: false, lastLoginAt: null })
    const wrapper = mountPage()
    await flushPromises()

    const unlink = wrapper.findAll('button').find((button) => button.text().includes('Unlink Pocket ID'))!
    expect(unlink.attributes('disabled')).toBeDefined()
    expect(wrapper.text()).not.toContain('Change password')
  })
})
