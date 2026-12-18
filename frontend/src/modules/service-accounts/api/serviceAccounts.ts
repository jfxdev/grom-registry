import { apiRequest } from '@/shared/api/client'
import type { APITokenPage, CreateServiceAccountTokenRequest, CreatedToken, ServiceAccount, ServiceAccountPage, ServiceAccountStatus } from '@/shared/api/models'

export const serviceAccountKeys = {
  all: ['service-accounts'] as const,
	list: (query = '', status: ServiceAccountStatus = 'active', cursor = '') =>
    ['service-accounts', query, status, cursor] as const,
  tokens: (serviceAccountId: string) => ['service-accounts', serviceAccountId, 'tokens'] as const,
}

export const listServiceAccounts = (query = '', status: ServiceAccountStatus = 'active', cursor = '') => {
  const params = new URLSearchParams({ status })
  if (query) params.set('q', query)
  if (cursor) params.set('cursor', cursor)
  return apiRequest<ServiceAccountPage>(`/api/v1/service-accounts?${params}`)
}
export const createServiceAccount = (input: { name: string; username: string; description: string }) =>
  apiRequest<ServiceAccount>('/api/v1/service-accounts', { method: 'POST', body: JSON.stringify(input) })
export const disableServiceAccount = (id: string) =>
  apiRequest<void>(`/api/v1/service-accounts/${id}`, { method: 'DELETE' })
export const listServiceAccountTokens = (serviceAccountId: string, cursor = '') =>
  apiRequest<APITokenPage>(`/api/v1/service-accounts/${serviceAccountId}/tokens${cursor ? `?cursor=${encodeURIComponent(cursor)}` : ''}`)
export const createServiceAccountToken = (serviceAccountId: string, input: CreateServiceAccountTokenRequest) =>
  apiRequest<CreatedToken>(`/api/v1/service-accounts/${serviceAccountId}/tokens`, {
    method: 'POST',
    body: JSON.stringify(input),
  })
export const revokeServiceAccountToken = (serviceAccountId: string, tokenId: string) =>
  apiRequest<void>(`/api/v1/service-accounts/${serviceAccountId}/tokens/${tokenId}`, { method: 'DELETE' })
