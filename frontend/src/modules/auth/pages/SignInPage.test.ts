// @vitest-environment jsdom

import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import SignInPage from './SignInPage.vue'

const mocks = vi.hoisted(() => ({
  push: vi.fn(),
  signIn: vi.fn(),
  getDeployment: vi.fn(),
  query: {} as Record<string, string>,
}))

vi.mock('@/shared/api/deployment', () => ({
  getDeployment: mocks.getDeployment,
}))

vi.mock('@/modules/auth/store/session', () => ({
  useSessionStore: () => ({ signIn: mocks.signIn }),
}))

vi.mock('vue-router', () => ({
  useRoute: () => ({ query: mocks.query }),
  useRouter: () => ({ push: mocks.push }),
}))

describe('SignInPage', () => {
  beforeEach(() => {
    mocks.push.mockReset()
    mocks.signIn.mockReset()
    mocks.getDeployment.mockReset()
    mocks.getDeployment.mockResolvedValue({ profile: 'strict', insecureHttp: false })
    mocks.query = {}
  })

  it('toggles password visibility with an accessible control', async () => {
    const wrapper = mount(SignInPage)
    const password = wrapper.get('input[autocomplete="current-password"]')
    const toggle = wrapper.get('button[aria-label="Show password"]')

    expect(password.attributes('type')).toBe('password')
    expect(password.element.closest('label')?.contains(toggle.element)).toBe(false)
    await toggle.trigger('click')
    expect(password.attributes('type')).toBe('text')
    expect(wrapper.get('button[aria-label="Hide password"]').attributes('aria-label')).toBe('Hide password')
  })

  it('explains that new users require an invitation', () => {
    const wrapper = mount(SignInPage)

    expect(wrapper.text()).toContain('New users are invited by an administrator.')
  })

  it('renders a sign-in error as an alert', async () => {
    mocks.signIn.mockRejectedValue(new Error('no session'))
    const wrapper = mount(SignInPage)

    await wrapper.get('input[autocomplete="current-password"]').setValue('wrong-password')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(wrapper.get('[role="alert"]').text()).toBe('Sign in failed')
    expect(mocks.push).not.toHaveBeenCalled()
  })

  it('does not prefill a default administrator email', () => {
    const wrapper = mount(SignInPage)

    expect((wrapper.get('input[autocomplete="email"]').element as HTMLInputElement).value).toBe('')
  })

  it('redirects to projects after a successful sign-in', async () => {
    mocks.signIn.mockResolvedValue(undefined)
    const wrapper = mount(SignInPage)

    await wrapper.get('input[autocomplete="email"]').setValue('operator@example.com')
    await wrapper.get('input[autocomplete="current-password"]').setValue('password')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(mocks.signIn).toHaveBeenCalledWith('operator@example.com', 'password')
    expect(mocks.push).toHaveBeenCalledWith('/projects')
  })

  it('hides single sign-on when the installation does not advertise it', async () => {
    const wrapper = mount(SignInPage)
    await flushPromises()

    expect(wrapper.text()).not.toContain('Continue with')
  })

  it('starts single sign-on with the requested redirect', async () => {
    mocks.getDeployment.mockResolvedValue({ profile: 'strict', insecureHttp: false, oidc: { displayName: 'Pocket ID' } })
    mocks.query = { redirect: '/projects/team' }
    const assign = vi.fn()
    vi.stubGlobal('location', { ...window.location, assign })
    const wrapper = mount(SignInPage)
    await flushPromises()

    const button = wrapper.findAll('button').find((candidate) => candidate.text().includes('Continue with Pocket ID'))
    expect(button).toBeDefined()
    await button!.trigger('click')

    expect(assign).toHaveBeenCalledWith('/auth/oidc/login?redirect=%2Fprojects%2Fteam')
    vi.unstubAllGlobals()
  })

  it('explains a single sign-on failure returned by the callback', async () => {
    mocks.query = { oidc_error: 'not_linked' }
    const wrapper = mount(SignInPage)
    await flushPromises()

    expect(wrapper.get('[role="alert"]').text()).toContain('No Grom account is linked to this identity')
  })
})
