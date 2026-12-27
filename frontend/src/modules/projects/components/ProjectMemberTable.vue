<script setup lang="ts">
import { APIError } from '@/shared/api/client'
import type { Membership, PrincipalKind } from '@/shared/api/models'
import { Badge } from '@/shared/components/ui/badge'
import { ActionButton, DeleteButton } from '@/shared/components/ui/button'
import { PaginationControls } from '@/shared/components/ui/pagination'
import { PrincipalTypeBadge } from '@/shared/components/ui/principal-type-badge'
import { useCursorPagination } from '@/shared/lib/pagination'
import { useQuery } from '@tanstack/vue-query'
import { Pencil } from '@lucide/vue'
import { computed, watch } from 'vue'
import { listMembers, projectKeys } from '../api/projects'

// Users and service accounts are paged independently: a shared page would hide
// one kind behind the other.
const props = defineProps<{
  slug: string
  kind: PrincipalKind
  label: string
  search: string
}>()

defineEmits<{ edit: [member: Membership]; remove: [member: Membership] }>()

const pagination = useCursorPagination()
// Cursors are bound to the project and search, so drop them before the query
// can observe the new values.
watch(() => [props.slug, props.search], () => pagination.reset(), { flush: 'sync' })

const members = useQuery({
  queryKey: computed(() => [...projectKeys.members(props.slug), props.kind, props.search, pagination.cursor.value]),
  queryFn: () => listMembers(props.slug, props.kind, pagination.cursor.value, props.search),
})
const items = computed(() => members.data.value?.items ?? [])
const noun = computed(() => props.label.toLowerCase())
const errorMessage = computed(() =>
  members.error.value instanceof APIError ? members.error.value.message : `Could not load ${noun.value}. Please try again.`,
)

// Removing the last member of a page leaves it empty; step back to the
// previous one instead of stranding the reader there.
watch(() => members.data.value, (page) => {
  if (page && !page.items.length) pagination.previous()
})
</script>

<template>
  <section class="member-table-group" :aria-labelledby="`member-group-${kind}`">
    <div class="member-table-group-heading">
      <h4 :id="`member-group-${kind}`">{{ label }}</h4>
      <span v-if="members.data.value">{{ members.data.value.total }} {{ search ? 'matching' : 'total' }}</span>
    </div>
    <p v-if="members.isError.value" class="error-text" role="alert">{{ errorMessage }}</p>
    <p v-if="members.isPending.value" class="member-table-note">Loading {{ noun }}…</p>
    <p v-else-if="members.data.value && !items.length" class="member-table-note">
      {{ search ? `No ${noun} match this search.` : `No ${noun} are assigned to this project.` }}
    </p>
    <div v-else-if="items.length" class="member-table">
      <div class="member-table-head" aria-hidden="true">
        <span>Member</span><span>Type</span><span>Role</span><span>Assigned</span><span>Actions</span>
      </div>
      <div v-for="member in items" :key="member.principalId" class="member-row">
        <div class="member-identity"><p class="text-sm font-semibold">{{ member.principalName }}</p><p class="mt-1 text-xs text-muted-foreground">{{ member.principalDetail }}</p></div>
        <PrincipalTypeBadge class="member-type" :kind="member.principalKind" :icon-only="true" />
        <span class="member-role flex flex-wrap items-center gap-1"><Badge>{{ member.role }}</Badge><Badge v-if="member.source === 'oidc_group'" tone="neutral" title="Granted by an identity provider group mapping. Changing the role here makes it a manual grant.">SSO group</Badge></span>
        <p class="member-assigned text-xs text-muted-foreground">{{ new Date(member.createdAt).toLocaleDateString() }}</p>
        <div class="member-actions flex gap-1">
          <ActionButton variant="cyan" size="icon" :aria-label="`Change role for ${member.principalName}`" @click="$emit('edit', member)"><Pencil :size="15" /></ActionButton>
          <DeleteButton size="icon" :aria-label="`Remove ${member.principalKind === 'service_account' ? 'service account' : 'user'} member`" @click="$emit('remove', member)" />
        </div>
      </div>
    </div>
    <PaginationControls
      v-if="pagination.hasPrevious.value || members.data.value?.nextCursor"
      :aria-label="`${label} pagination`"
      :page="pagination.page.value"
      :has-previous="pagination.hasPrevious.value"
      :has-next="Boolean(members.data.value?.nextCursor)"
      :disabled="members.isFetching.value"
      @previous="pagination.previous()"
      @next="pagination.next(members.data.value?.nextCursor)"
    />
  </section>
</template>

<style scoped>
.member-table {
  overflow: hidden;
  border: 1px solid var(--border);
  border-radius: 0.7rem;
  background: var(--surface);
}

.member-table-group {
  display: grid;
  gap: 0.45rem;
}

.member-table-group-heading {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 0.75rem;
}

.member-table-group-heading h4 {
  margin: 0;
  font-size: 0.82rem;
}

.member-table-group-heading span {
  color: var(--muted-foreground);
  font-size: 0.72rem;
}

.member-table-head,
.member-row {
  display: grid;
  grid-template-columns: minmax(10rem, 1.25fr) minmax(7.75rem, 0.8fr) minmax(4.5rem, auto) minmax(6.5rem, 0.7fr) auto;
  align-items: center;
  gap: 0.8rem;
  padding: 0.75rem 1rem;
}

.member-table-head {
  border-bottom: 1px solid var(--border);
  color: var(--muted-foreground);
  font-size: 0.68rem;
  font-weight: 700;
  letter-spacing: 0.08em;
  text-transform: uppercase;
}

.member-row + .member-row {
  border-top: 1px solid var(--border);
}

.member-role,
.member-type {
  justify-self: start;
}

.member-actions {
  justify-self: end;
}

.member-table-note {
  border: 1px dashed var(--border);
  border-radius: 0.7rem;
  padding: 1rem;
  color: var(--muted-foreground);
  font-size: 0.85rem;
}

@media (max-width: 700px) {
  .member-table-head {
    display: none;
  }

  .member-row {
    grid-template-columns: minmax(0, 1fr) auto auto auto;
    gap: 0.55rem;
    padding: 0.7rem 0.85rem;
  }

  .member-identity {
    min-width: 0;
  }

  .member-identity p:first-child {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .member-identity p:last-child {
    display: none;
  }

  .member-type {
    display: inline-flex;
    grid-column: 2;
    grid-row: 1;
  }

  .member-role {
    grid-column: 3;
    grid-row: 1;
  }

  .member-assigned {
    display: none;
  }

  .member-actions {
    grid-column: 4;
    grid-row: 1;
    justify-self: end;
  }
}
</style>
