import type { InjectionKey, Ref } from 'vue'
import type { QueueStats } from '@/api/dashboard'

export const consoleQueueStatsKey: InjectionKey<Ref<QueueStats | null>> =
  Symbol('consoleQueueStats')
