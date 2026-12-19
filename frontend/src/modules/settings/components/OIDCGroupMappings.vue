<script setup lang="ts">
import { useSessionStore } from '@/modules/auth/store/session'
import { listProjects, projectKeys } from '@/modules/projects/api/projects'
import { createOIDCGroupMapping, deleteOIDCGroupMapping, getOIDCSettings, listOIDCGroupMappings, oidcKeys } from '@/modules/settings/api/settings'
import { APIError } from '@/shared/api/client'
import { oIDCGroupMappingTargetValues, projectRoleValues } from '@/shared/api/generated/schema'
import type { OIDCGroupMapping, OIDCGroupMappingTarget, Project, ProjectRole } from '@/shared/api/models'
import { Badge } from '@/shared/components/ui/badge'
import { Button, DeleteButton } from '@/shared/components/ui/button'
import { Card } from '@/shared/components/ui/card'
import { Input } from '@/shared/components/ui/input'
import { Select } from '@/shared/components/ui/select'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { Copy, Link2, Users } from '@lucide/vue'
import { computed, ref } from 'vue'

// The largest page the API serves, so the selector needs few requests.
const PROJECT_PAGE_SIZE = 100

const targetLabels: Record<OIDCGroupMappingTarget, string> = {
  administrator: 'Grom administrator',
  viewer: 'Grom viewer',
  project: 'Project role',
}
const targetOptions = oIDCGroupMappingTargetValues.map((value) => ({ value, label: targetLabels[value] }))
const roleOptions = projectRoleValues.map((value) => ({ value, label: value.charAt(0).toUpperCase() + value.slice(1) }))

const queryClient = useQueryClient()
const session = useSessionStore()
const settings = useQuery({ queryKey: oidcKeys.settings, queryFn: getOIDCSettings })
const enabled = computed(() => settings.data.value?.enabled === true)
const mappings = useQuery({ queryKey: oidcKeys.mappings, queryFn: listOIDCGroupMappings, enabled })

// Loads every project so any of them can be mapped; pagination ends when the
// server stops returning a cursor.
async function listMappableProjects() {
  const projects: Project[] = []
  const seenCursors = new Set<string>()
  let cursor = ''
  do {
    const result = await listProjects(cursor, PROJECT_PAGE_SIZE)
    projects.push(...result.items)
    cursor = result.nextCursor ?? ''
    if (seenCursors.has(cursor)) break
    seenCursors.add(cursor)
  } while (cursor)
  return projects
}
const projects = useQuery({ queryKey: ['oidc-mapping-projects'], queryFn: listMappableProjects, enabled })
const projectOptions = computed(() => [
  { value: '', label: 'Choose a project' },
  ...(projects.data.value ?? []).map((project) => ({ value: project.slug, label: `${project.name} (${project.slug})` })),
])

const group = ref('')
const target = ref<OIDCGroupMappingTarget>('project')
const project = ref('')
const role = ref<ProjectRole>('reader')
const formError = ref('')
const copied = ref(false)

// A mapping change can grant or revoke roles of any linked user, including
// the signed-in administrator, so the account and project views refresh too.
const refresh = () => Promise.all([
  queryClient.invalidateQueries({ queryKey: oidcKeys.mappings }),
  queryClient.invalidateQueries({ queryKey: oidcKeys.settings }),
  queryClient.invalidateQueries({ queryKey: projectKeys.all }),
  session.restore(),
])

const create = useMutation({
  mutationFn: () => createOIDCGroupMapping(target.value === 'project'
    ? { group: group.value.trim(), target: target.value, project: project.value, role: role.value }
    : { group: group.value.trim(), target: target.value }),
  onMutate: () => { formError.value = '' },
  onSuccess: () => { group.value = '' },
  onError: (caught) => {
    formError.value = caught instanceof APIError ? caught.message : 'Could not create the group mapping'
  },
  onSettled: () => void refresh(),
})

const remove = useMutation({
  mutationFn: deleteOIDCGroupMapping,
  onMutate: () => { formError.value = '' },
  onError: (caught) => {
    formError.value = caught instanceof APIError ? caught.message : 'Could not delete the group mapping'
  },
  onSettled: () => void refresh(),
})

function submit() {
  if (!group.value.trim()) {
    formError.value = 'Enter the group name sent by the identity provider'
    return
  }
  if (target.value === 'project' && !project.value) {
    formError.value = 'Choose the project this group grants access to'
    return
  }
  create.mutate()
}

function describeMapping(mapping: OIDCGroupMapping) {
  if (mapping.target !== 'project') return targetLabels[mapping.target]
  const projectName = mapping.project ? mapping.project.name : 'Deleted project'
  return `${mapping.role ?? ''} in ${projectName}`
}

async function copyRedirectURI() {
  if (!settings.data.value?.redirectUri) return
  await navigator.clipboard.writeText(settings.data.value.redirectUri)
  copied.value = true
}
</script>

<template>
  <section class="oidc-section" aria-labelledby="oidc-heading">
    <div class="section-heading"><div><p class="eyebrow">Identity provider</p><h2 id="oidc-heading">Single sign-on</h2></div></div>

    <p v-if="settings.isError.value" class="error-text" role="alert">Could not load single sign-on settings.</p>
    <p v-else-if="settings.isPending.value" class="text-sm text-muted-foreground">Loading single sign-on settings…</p>
    <Card v-else-if="!enabled" class="oidc-card">
      <Link2 :size="22" class="text-accent" />
      <div>
        <p class="status-label">OpenID Connect</p>
        <p class="status-value">Not configured</p>
        <p class="text-sm text-muted-foreground">Set GROM_OIDC_ISSUER_URL, GROM_OIDC_CLIENT_ID and, for a confidential client, GROM_OIDC_CLIENT_SECRET_FILE, then restart Grom to enable sign-in with a provider such as Pocket ID.</p>
      </div>
    </Card>
    <template v-else-if="settings.data.value">
      <Card class="oidc-card">
        <Link2 :size="22" class="text-accent" />
        <div class="oidc-body">
          <p class="status-label">OpenID Connect</p>
          <p class="status-value">{{ settings.data.value.displayName }}</p>
          <dl class="oidc-details">
            <div><dt>Issuer</dt><dd><code>{{ settings.data.value.issuer }}</code></dd></div>
            <div>
              <dt>Callback URL</dt>
              <dd class="flex flex-wrap items-center gap-2"><code>{{ settings.data.value.redirectUri }}</code><Button variant="ghost" size="sm" aria-label="Copy callback URL" @click="copyRedirectURI"><Copy :size="14" /> {{ copied ? 'Copied' : 'Copy' }}</Button></dd>
            </div>
            <div><dt>Scopes</dt><dd>{{ settings.data.value.scopes?.join(' ') }}</dd></div>
            <div><dt>Groups claim</dt><dd><code>{{ settings.data.value.groupsClaim }}</code></dd></div>
            <div><dt>Unknown users</dt><dd><Badge :tone="settings.data.value.autoCreateUsers ? 'warning' : 'neutral'">{{ settings.data.value.autoCreateUsers ? 'Created on first sign-in' : 'Refused' }}</Badge></dd></div>
            <div><dt>Linked users</dt><dd>{{ settings.data.value.linkedUsers }}</dd></div>
          </dl>
        </div>
      </Card>

      <Card class="oidc-card oidc-mappings">
        <Users :size="22" class="text-accent" />
        <div class="oidc-body">
          <p class="status-label">Group mappings</p>
          <p class="text-sm text-muted-foreground">Each sign-in applies the mappings that match the user's groups. A grant made by a mapping is revoked when the group or mapping goes away; roles assigned manually are never changed, and the last active administrator is never demoted.</p>

          <form class="mapping-form" @submit.prevent="submit">
            <label class="field-label">Group<Input v-model="group" maxlength="256" placeholder="grom-admins" /></label>
            <div class="field-label"><span>Grants</span><Select v-model="target" :options="targetOptions" ariaLabel="Mapping target" /></div>
            <template v-if="target === 'project'">
              <div class="field-label"><span>Project</span><Select v-model="project" :options="projectOptions" ariaLabel="Mapped project" :disabled="projects.isPending.value" /></div>
              <div class="field-label"><span>Role</span><Select v-model="role" :options="roleOptions" ariaLabel="Mapped project role" /></div>
            </template>
            <div class="mapping-submit"><Button type="submit" :loading="create.isPending.value">Add mapping</Button></div>
          </form>
          <p v-if="formError" class="error-text" role="alert">{{ formError }}</p>

          <p v-if="mappings.isError.value" class="error-text" role="alert">Could not load group mappings.</p>
          <p v-else-if="mappings.data.value?.length === 0" class="mt-3 text-sm text-muted-foreground">No group mappings yet. Users keep only the roles assigned to them manually.</p>
          <ul v-else-if="mappings.data.value" class="mapping-list" aria-label="Group mappings">
            <li v-for="mapping in mappings.data.value" :key="mapping.id">
              <code>{{ mapping.group }}</code>
              <span aria-hidden="true">→</span>
              <Badge :tone="mapping.target === 'administrator' ? 'warning' : mapping.target === 'project' && !mapping.project ? 'danger' : 'neutral'">{{ describeMapping(mapping) }}</Badge>
              <DeleteButton size="icon" class="mapping-delete" :aria-label="`Delete mapping for ${mapping.group}`" :disabled="remove.isPending.value" @click="remove.mutate(mapping.id)" />
            </li>
          </ul>
        </div>
      </Card>
    </template>
  </section>
</template>

<style scoped>
.oidc-section{margin-top:1.5rem;padding-top:1rem;border-top:1px solid var(--border)}.section-heading{margin-bottom:.8rem}.section-heading h2{margin:.1rem 0 0;font-size:1.15rem}.oidc-card{display:flex;gap:1rem;align-items:flex-start;padding:1.35rem}.oidc-card+.oidc-card{margin-top:1rem}.oidc-body{display:grid;gap:.35rem;min-width:0;flex:1}.status-label{margin:0;color:var(--muted-foreground);font-size:.875rem}.status-value{margin:.25rem 0 .7rem;font-size:1.15rem;font-weight:700}.oidc-details{display:grid;gap:.6rem;margin:0}.oidc-details>div{display:grid;grid-template-columns:9rem minmax(0,1fr);gap:1rem;align-items:center;border-top:1px solid var(--border);padding-top:.6rem}.oidc-details dt{color:var(--muted-foreground);font-size:.8rem}.oidc-details dd{margin:0;font-size:.85rem;min-width:0}.oidc-details code,.mapping-list code{overflow-wrap:anywhere;font-size:.8rem}.mapping-form{display:grid;grid-template-columns:repeat(auto-fit,minmax(11rem,1fr));gap:.8rem;align-items:end;margin-top:.9rem}.mapping-submit{grid-column:1/-1;display:flex;justify-content:flex-end}.mapping-list{display:grid;gap:.45rem;margin:1rem 0 0;padding:0;list-style:none}.mapping-list li{display:flex;flex-wrap:wrap;align-items:center;gap:.6rem;border-top:1px solid var(--border);padding-top:.55rem;font-size:.85rem}.mapping-delete{margin-left:auto}@media(max-width:640px){.oidc-details>div{grid-template-columns:1fr;gap:.2rem}}
</style>
