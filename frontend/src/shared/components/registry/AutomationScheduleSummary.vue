<script setup lang="ts">
import type { AutomationSchedule } from '@/shared/api/models'
import { Badge } from '@/shared/components/ui/badge'
import { computed } from 'vue'

const props = defineProps<{ schedule: AutomationSchedule; label: string; disabledHint?: string }>()

const windowLabel = computed(() => {
  const { start, durationMinutes, timezone } = props.schedule.window
  const hours = Math.floor(durationMinutes / 60)
  const minutes = durationMinutes % 60
  const duration = [hours ? `${hours}h` : '', minutes ? `${minutes}m` : ''].filter(Boolean).join(' ')
  return `Daily at ${start} (${timezone}) for ${duration}`
})

const statusLabels: Record<string, string> = {
  running: 'Running',
  completed: 'Completed',
  partially_completed: 'Partially completed',
  failed: 'Failed',
  skipped: 'Skipped',
  waiting: 'Waiting',
  interrupted: 'Interrupted',
}

function statusTone(status: string) {
  if (status === 'completed') return 'success'
  if (status === 'failed' || status === 'interrupted') return 'danger'
  if (status === 'skipped') return 'neutral'
  return 'warning'
}

const formatDate = (value: string | null | undefined) => (value ? new Date(value).toLocaleString() : '')
</script>

<template>
  <div class="automation-summary" :aria-label="label">
    <div class="flex flex-wrap items-center gap-2">
      <strong class="text-sm">{{ label }}</strong>
      <Badge :tone="schedule.enabled ? 'success' : 'neutral'">{{ schedule.enabled ? 'Scheduled' : 'Off' }}</Badge>
    </div>
    <p class="automation-detail">{{ windowLabel }}</p>
    <p v-if="schedule.nextRunAt" class="automation-detail">Next run {{ formatDate(schedule.nextRunAt) }}</p>
    <p v-else-if="disabledHint" class="automation-detail">{{ disabledHint }}</p>
    <div v-if="schedule.lastAttempt" class="automation-attempt">
      <div class="flex flex-wrap items-center gap-2">
        <span class="text-xs text-muted-foreground">Last scheduled attempt</span>
        <Badge :tone="statusTone(schedule.lastAttempt.status)">{{ statusLabels[schedule.lastAttempt.status] ?? schedule.lastAttempt.status }}</Badge>
        <span class="text-xs text-muted-foreground">{{ formatDate(schedule.lastAttempt.completedAt ?? schedule.lastAttempt.updatedAt) }}</span>
      </div>
      <p v-if="schedule.lastAttempt.message" class="automation-detail">{{ schedule.lastAttempt.message }}</p>
    </div>
  </div>
</template>

<style scoped>
.automation-summary{display:grid;gap:.3rem}.automation-detail{margin:0;color:var(--muted-foreground);font-size:.78rem}.automation-attempt{display:grid;gap:.25rem;margin-top:.35rem;padding-top:.5rem;border-top:1px solid var(--border)}
</style>
