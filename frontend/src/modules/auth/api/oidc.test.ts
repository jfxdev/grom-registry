import { describe, expect, it } from 'vitest'
import { oidcErrorMessage, oidcLoginURL } from './oidc'

describe('oidcLoginURL', () => {
  it('keeps only same-origin redirect paths', () => {
    expect(oidcLoginURL()).toBe('/auth/oidc/login')
    expect(oidcLoginURL('/projects/team?tab=members')).toBe('/auth/oidc/login?redirect=%2Fprojects%2Fteam%3Ftab%3Dmembers')
    expect(oidcLoginURL('//evil.example.com')).toBe('/auth/oidc/login')
    expect(oidcLoginURL('https://evil.example.com')).toBe('/auth/oidc/login')
  })
})

describe('oidcErrorMessage', () => {
  it('maps callback codes to guidance and ignores missing codes', () => {
    expect(oidcErrorMessage(undefined)).toBe('')
    expect(oidcErrorMessage(['not_linked'])).toBe('')
    expect(oidcErrorMessage('email_unverified')).toContain('link the account from your profile')
    expect(oidcErrorMessage('unexpected')).toBe('Single sign-on failed. Try again.')
    for (const inherited of ['constructor', 'toString', '__proto__', 'hasOwnProperty']) {
      expect(oidcErrorMessage(inherited)).toBe('Single sign-on failed. Try again.')
    }
  })
})
