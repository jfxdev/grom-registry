import { apiRequest } from '@/shared/api/client'
import type { CreateOIDCGroupMappingRequest, GarbageCollection, GarbageCollectionOverview, InstallationDiagnostics, InstallationStatus, OIDCGroupMapping, OIDCSettings } from '@/shared/api/models'

export function getInstallationStatus() {
  return apiRequest<InstallationStatus>('/api/v1/settings/status')
}

export function getInstallationDiagnostics() {
  return apiRequest<InstallationDiagnostics>('/api/v1/settings/diagnostics')
}

export function runGarbageCollection() {
  return apiRequest<GarbageCollection>('/api/v1/garbage-collections', { method: 'POST' })
}

export function getGarbageCollectionOverview() {
  return apiRequest<GarbageCollectionOverview>('/api/v1/garbage-collections')
}

export const oidcKeys = {
  settings: ['oidc-settings'] as const,
  mappings: ['oidc-group-mappings'] as const,
}

export function getOIDCSettings() {
  return apiRequest<OIDCSettings>('/api/v1/settings/oidc')
}

export function listOIDCGroupMappings() {
  return apiRequest<OIDCGroupMapping[]>('/api/v1/settings/oidc/group-mappings')
}

export function createOIDCGroupMapping(input: CreateOIDCGroupMappingRequest) {
  return apiRequest<OIDCGroupMapping>('/api/v1/settings/oidc/group-mappings', { method: 'POST', body: JSON.stringify(input) })
}

export function deleteOIDCGroupMapping(mappingId: string) {
  return apiRequest<void>(`/api/v1/settings/oidc/group-mappings/${encodeURIComponent(mappingId)}`, { method: 'DELETE' })
}
