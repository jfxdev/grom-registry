<script setup lang="ts">
import { APIError } from '@/shared/api/client'
import type { APITokenAccess, ServiceAccount } from '@/shared/api/models'
import { Badge } from '@/shared/components/ui/badge'
import { Button } from '@/shared/components/ui/button'
import { Calendar } from '@/shared/components/ui/calendar'
import { Dialog } from '@/shared/components/ui/dialog'
import { Input } from '@/shared/components/ui/input'
import { PaginationControls } from '@/shared/components/ui/pagination'
import { writeClipboardText } from '@/shared/lib/clipboard'
import { pageItems, useCursorPagination } from '@/shared/lib/pagination'
import type { DateValue } from '@internationalized/date'
import { getLocalTimeZone, today } from '@internationalized/date'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { Check, Copy, KeyRound, Plus, ShieldAlert, Trash2, X } from '@lucide/vue'
import { computed, onUnmounted, ref } from 'vue'
import {
  createServiceAccountToken,
  listServiceAccountTokens,
  revokeServiceAccountToken,
  serviceAccountKeys,
} from '../api/serviceAccounts'

const props = defineProps<{ account: ServiceAccount }>()
const queryClient = useQueryClient()
const pagination = useCursorPagination()
const keys = useQuery({
  queryKey: computed(() => [...serviceAccountKeys.tokens(props.account.id), pagination.cursor.value]),
  queryFn: () => listServiceAccountTokens(props.account.id, pagination.cursor.value),
})
const keyDialogOpen = ref(false)
const keyDialogTrigger = ref<globalThis.HTMLElement | null>(null)
const name = ref('')
const access = ref<APITokenAccess>('registry')
const lifecycleConfig = ref(false)
const expiresAt = ref<DateValue>()
const error = ref('')
const revealedSecret = ref('')
const copied = ref(false)
const copyError = ref('')
const currentTime = ref(Date.now())
const currentTimeTimer = window.setInterval(() => { currentTime.value = Date.now() }, 60_000)
const activeKeyCount = computed(() => keys.data.value?.activeCount ?? 0)
const maxActiveKeyCount = computed(() => keys.data.value?.maxActiveCount ?? 1)
const canCreateKey = computed(() => activeKeyCount.value < maxActiveKeyCount.value)
const calendarPlaceholder = today(getLocalTimeZone())

onUnmounted(() => window.clearInterval(currentTimeTimer))

const create = useMutation({
  mutationFn: () => createServiceAccountToken(props.account.id, {
    name: name.value,
    access: access.value,
    ...(lifecycleConfig.value ? { lifecycleConfig: true } : {}),
    expiresAt: expiresAt.value ? new Date(expiresAt.value.year, expiresAt.value.month - 1, expiresAt.value.day, 23, 59, 59, 999).toISOString() : null,
  }),
  onSuccess: async (created) => {
    revealedSecret.value = created.secret
    closeKeyDialog()
    await queryClient.invalidateQueries({ queryKey: serviceAccountKeys.tokens(props.account.id) })
  },
  onError: (caught) => {
    error.value = caught instanceof APIError ? caught.message : 'Could not create the access key'
  },
})

function openKeyDialog(event: globalThis.MouseEvent) {
  keyDialogTrigger.value = event.currentTarget instanceof globalThis.HTMLElement ? event.currentTarget : null
  keyDialogOpen.value = true
}

function closeKeyDialog() {
  keyDialogOpen.value = false
  name.value = ''
  access.value = 'registry'
  lifecycleConfig.value = false
  expiresAt.value = undefined
  error.value = ''
}

const revoke = useMutation({
  mutationFn: (tokenId: string) => revokeServiceAccountToken(props.account.id, tokenId),
  onSuccess: () => queryClient.invalidateQueries({ queryKey: serviceAccountKeys.tokens(props.account.id) }),
})

async function copySecret() {
  copyError.value = ''
  const result = await writeClipboardText(revealedSecret.value)
  if (result === 'unavailable') {
    copyError.value = 'Copy is unavailable. Select the key and copy it manually.'
    return
  }
  if (result === 'failed') {
    copied.value = false
    copyError.value = 'Copy failed. Select the key and copy it manually.'
    return
  }
  copied.value = true
  window.setTimeout(() => {
    copied.value = false
  }, 1800)
}

function closeSecret() {
  revealedSecret.value = ''
  copied.value = false
  copyError.value = ''
}
</script>

<template>
  <section class="keys-panel" :aria-label="`Access keys for ${account.name}`">
    <div class="keys-header">
      <div>
        <h3 class="text-sm font-semibold">Access keys</h3>
        <p class="mt-1 text-xs text-muted-foreground">Use <strong>{{ account.username }}</strong> and a Registry key to sign in with Docker, ORAS, Helm or other OCI clients. Every key is also an MCP bearer credential; Metadata-only keys work only there. The Lifecycle configuration grant adds retention configuration over MCP to either kind.</p>
      </div>
      <Button size="sm" :disabled="!canCreateKey" @click="openKeyDialog($event)"><Plus :size="15" /> New key</Button>
    </div>

    <div v-if="revealedSecret" class="secret-reveal">
      <div class="reveal-copy">
        <ShieldAlert :size="18" />
        <div>
          <p class="text-sm font-semibold">Copy this key now</p>
          <p class="mt-1 text-xs text-muted-foreground">For security, it cannot be displayed again.</p>
        </div>
        <Button variant="ghost" size="icon" aria-label="Close revealed key" @click="closeSecret"><X :size="16" /></Button>
      </div>
      <div class="secret-value">
        <code>{{ revealedSecret }}</code>
        <Button size="sm" @click="copySecret">
          <Check v-if="copied" :size="15" />
          <Copy v-else :size="15" />
          {{ copied ? 'Copied' : 'Copy' }}
        </Button>
      </div>
      <p v-if="copyError" class="error-text" role="alert">{{ copyError }}</p>
    </div>

    <div v-if="keys.isLoading.value" class="keys-empty">Loading keys…</div>
    <div v-else-if="!pageItems(keys.data.value).length" class="keys-empty">
      <KeyRound :size="18" />
      <span>No keys linked to this service account.</span>
    </div>
    <div v-else class="key-list">
      <div v-for="token in pageItems(keys.data.value)" :key="token.id" class="key-row">
        <div>
          <p class="text-sm font-medium">{{ token.name }}</p>
          <p class="mt-1 font-mono text-xs text-muted-foreground">grm_{{ token.publicId }}_••••••••</p>
        </div>
        <div class="key-meta">
          <Badge>{{ token.access === 'metadata' ? 'Metadata only' : 'Registry' }}</Badge>
          <Badge v-if="token.lifecycleConfig">+ Lifecycle configuration</Badge>
          <Badge :tone="token.revokedAt || (token.expiresAt && new Date(token.expiresAt).getTime() <= currentTime) ? undefined : 'success'">
            {{ token.revokedAt ? 'Revoked' : token.expiresAt && new Date(token.expiresAt).getTime() <= currentTime ? 'Expired' : 'Active' }}
          </Badge>
          <span v-if="token.expiresAt" class="text-xs text-muted-foreground">Expires {{ new Date(token.expiresAt).toLocaleString() }}</span>
          <span class="text-xs text-muted-foreground">Last used {{ token.lastUsedAt ? new Date(token.lastUsedAt).toLocaleString() : 'never' }}</span>
          <Button
            v-if="!token.revokedAt"
            variant="ghost"
            size="icon"
            aria-label="Revoke access key"
            @click="revoke.mutate(token.id)"
          >
            <Trash2 :size="15" />
          </Button>
        </div>
      </div>
    </div>
    <PaginationControls
      :page="pagination.page.value"
      :has-previous="pagination.hasPrevious.value"
      :has-next="Boolean(keys.data.value?.nextCursor)"
      :disabled="keys.isFetching.value"
      @previous="pagination.previous()"
      @next="pagination.next(keys.data.value?.nextCursor)"
    />

    <Dialog
      v-if="keyDialogOpen"
      labelled-by="create-access-key-title"
      :restore-focus="keyDialogTrigger"
      @close="closeKeyDialog"
    >
      <form class="modal form-stack" aria-labelledby="create-access-key-title" @submit.prevent="create.mutate()">
        <div class="flex items-start justify-between gap-4">
          <div>
            <p class="eyebrow">Service account</p>
            <h2 id="create-access-key-title" class="text-lg font-semibold">Create access key</h2>
            <p class="mt-1 text-sm text-muted-foreground">The complete key is shown only once after creation.</p>
          </div>
          <Button variant="ghost" size="icon" type="button" aria-label="Close create access key" @click="closeKeyDialog"><X :size="18" /></Button>
        </div>
        <label class="field-label">
          Key name
          <Input v-model="name" required autofocus placeholder="Production pipeline" />
        </label>
        <fieldset class="field-label key-access-field">
          <legend>Access</legend>
          <label class="key-access-option">
            <input v-model="access" type="radio" name="key-access" value="registry" />
            <span>
              <span class="text-sm font-medium">Registry</span>
              <span class="block text-xs text-muted-foreground">Pull and push within the account's project roles, and read metadata over MCP.</span>
            </span>
          </label>
          <label class="key-access-option">
            <input v-model="access" type="radio" name="key-access" value="metadata" />
            <span>
              <span class="text-sm font-medium">Metadata only</span>
              <span class="block text-xs text-muted-foreground">Read projects, tags and digests over MCP. The registry refuses this key, so it can never pull or push.</span>
            </span>
          </label>
          <span class="key-access-addon text-xs text-muted-foreground">Optional grant</span>
          <label class="key-access-option">
            <input v-model="lifecycleConfig" type="checkbox" name="key-lifecycle-config" />
            <span>
              <span class="text-sm font-medium">Lifecycle configuration</span>
              <span class="block text-xs text-muted-foreground">Also configure retention over MCP in projects where the account is an Admin. Combines with Registry or Metadata only and never changes registry permissions.</span>
            </span>
          </label>
          <span class="text-xs text-muted-foreground">Access cannot be changed after the key is created.</span>
        </fieldset>
        <div class="field-label key-expiration-field">
          <span>Expiration <span class="text-muted-foreground">(optional)</span></span>
          <Calendar v-model="expiresAt" :default-placeholder="calendarPlaceholder" :min-value="calendarPlaceholder" />
          <Button v-if="expiresAt" type="button" variant="ghost" size="sm" class="justify-self-start" @click="expiresAt = undefined">Clear expiration</Button>
        </div>
        <p v-if="error" class="error-text" role="alert">{{ error }}</p>
        <div class="flex justify-end gap-2">
          <Button type="button" variant="ghost" @click="closeKeyDialog">Cancel</Button>
          <Button type="submit" :disabled="create.isPending.value">Create key</Button>
        </div>
      </form>
    </Dialog>
  </section>
</template>

<style scoped>
.keys-panel {
  border-top: 1px solid var(--border);
  background: rgba(0, 0, 0, 0.18);
  padding: 1rem;
}

.keys-header,
.key-row,
.key-meta,
.reveal-copy,
.secret-value {
  display: flex;
  align-items: center;
}

.keys-header,
.key-row,
.secret-value {
  justify-content: space-between;
  gap: 1rem;
}

.secret-reveal {
  margin-top: 1rem;
  border: 1px solid var(--border);
  border-radius: 0.7rem;
  padding: 1rem;
}

.key-expiration-field { display: grid; gap: .55rem; }

.key-access-field {
  display: grid;
  gap: .55rem;
  border: 0;
  margin: 0;
  padding: 0;
}

.key-access-option {
  display: flex;
  align-items: flex-start;
  gap: .6rem;
  border: 1px solid var(--border);
  border-radius: .5rem;
  padding: .6rem .75rem;
  cursor: pointer;
}

.key-access-option:has(input:checked) {
  border-color: var(--accent);
}

.key-access-addon {
  margin-top: .25rem;
}

.key-access-option input {
  margin-top: .2rem;
  accent-color: var(--accent);
}

.secret-reveal {
  border-color: color-mix(in srgb, var(--warning) 38%, transparent);
  background: color-mix(in srgb, var(--warning) 7%, transparent);
}

.reveal-copy {
  gap: 0.65rem;
  color: #e3c17d;
}

.reveal-copy > :last-child {
  margin-left: auto;
}

.secret-value {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  margin-top: 0.8rem;
}

.secret-value code {
  display: block;
  min-width: 0;
  overflow-wrap: anywhere;
  border: 1px solid var(--border);
  border-radius: 0.5rem;
  background: rgba(0, 0, 0, 0.22);
  padding: 0.7rem 0.8rem;
  color: var(--accent);
  font-size: 0.75rem;
  line-height: 1.55;
  white-space: pre-wrap;
  word-break: break-word;
}

.key-list {
  margin-top: 0.75rem;
}

.key-row {
  min-height: 3.6rem;
  border-top: 1px solid var(--border);
}

.key-meta {
  gap: 0.7rem;
}

.keys-empty {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  min-height: 3.5rem;
  margin-top: 0.75rem;
  border-top: 1px solid var(--border);
  color: var(--muted-foreground);
  font-size: 0.8rem;
}

@media (max-width: 700px) {
  .keys-header,
  .key-row {
    align-items: stretch;
    flex-direction: column;
  }

  .secret-value {
    grid-template-columns: 1fr;
  }

  .secret-value :deep(.grom-button) {
    width: 100%;
    min-height: 3rem;
  }

  .key-meta {
    flex-wrap: wrap;
  }
}
</style>
