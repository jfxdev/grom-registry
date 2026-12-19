import { apiRequest } from '@/shared/api/client'
import type { OIDCAuthorization, OIDCIdentityStatus } from '@/shared/api/models'

export const oidcIdentityKeys = {
  all: ['oidc-identity'] as const,
  // Scoped to the account so a later sign-in never reuses another user's status.
  current: (userId: string) => ['oidc-identity', userId] as const,
}

export const OIDC_LOGIN_PATH = '/auth/oidc/login'

export function oidcLoginURL(redirect?: string) {
  if (!redirect || !redirect.startsWith('/') || redirect.startsWith('//')) return OIDC_LOGIN_PATH
  return `${OIDC_LOGIN_PATH}?${new URLSearchParams({ redirect }).toString()}`
}

export function getCurrentOIDCIdentity() {
  return apiRequest<OIDCIdentityStatus>('/api/v1/me/oidc-identity')
}

export function startCurrentOIDCLink() {
  return apiRequest<OIDCAuthorization>('/api/v1/me/oidc-identity/link', { method: 'POST' })
}

export function unlinkCurrentOIDCIdentity() {
  return apiRequest<void>('/api/v1/me/oidc-identity', { method: 'DELETE' })
}

const OIDC_ERROR_MESSAGES: Record<string, string> = {
  invalid_request: 'The single sign-on attempt expired or was already used. Start again.',
  provider_error: 'The identity provider response could not be verified.',
  provider_unavailable: 'The identity provider is unavailable. Try again later.',
  access_denied: 'The identity provider did not authorize this sign-in.',
  not_linked: 'No Grom account is linked to this identity. Sign in with your password and link it from your profile, or ask an administrator.',
  email_unverified: 'The identity provider did not confirm this email address. Sign in with your password and link the account from your profile.',
  account_disabled: 'This Grom account is disabled.',
  already_linked: 'This identity is already linked to another Grom account.',
  session_mismatch: 'Your session changed before linking finished. Sign in again and retry.',
  rate_limited: 'Too many sign-in attempts. Wait a moment and try again.',
}

export function oidcErrorMessage(code: unknown) {
  if (typeof code !== 'string' || code === '') return ''
  // Own keys only: the code comes from the URL, and inherited names such as
  // "constructor" must fall back to the generic message.
  return Object.hasOwn(OIDC_ERROR_MESSAGES, code) ? OIDC_ERROR_MESSAGES[code]! : 'Single sign-on failed. Try again.'
}
