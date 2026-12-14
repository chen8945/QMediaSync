import { ref } from 'vue'
import { describe, expect, it } from 'vitest'
import { useStatusFilter, type StatusFilterDef } from '@/composables/useStatusFilter'

interface SampleRow {
  id: number
  running: boolean
  cron: boolean
}

type SampleStatus = 'all' | 'running' | 'idle' | 'cron'

const defs: readonly StatusFilterDef<SampleRow, SampleStatus>[] = [
  { value: 'all', label: '全部' },
  { value: 'running', label: '运行中', match: (item) => item.running },
  { value: 'idle', label: '空闲', match: (item) => !item.running },
  { value: 'cron', label: '定时', match: (item) => item.cron },
]

describe('useStatusFilter', () => {
  it('单次遍历正确计算 counts、options 与 filtered，并支持重叠匹配条件', () => {
    const items = ref<SampleRow[]>([
      { id: 1, running: true, cron: true },
      { id: 2, running: false, cron: true },
      { id: 3, running: false, cron: false },
    ])

    const { activeStatus, counts, options, filtered } = useStatusFilter(items, defs)

    expect(activeStatus.value).toBe('all')
    expect(counts.value).toEqual({
      all: 3,
      running: 1,
      idle: 2,
      cron: 2,
    })
    expect(options.value).toEqual([
      { label: '全部 (3)', value: 'all' },
      { label: '运行中 (1)', value: 'running' },
      { label: '空闲 (2)', value: 'idle' },
      { label: '定时 (2)', value: 'cron' },
    ])
    expect(filtered.value.map((row) => row.id)).toEqual([1, 2, 3])

    const initialOptions = options.value
    const initialCounts = counts.value

    activeStatus.value = 'cron'
    expect(filtered.value.map((row) => row.id)).toEqual([1, 2])
    expect(options.value).toBe(initialOptions)
    expect(counts.value).toBe(initialCounts)

    activeStatus.value = 'running'
    expect(filtered.value.map((row) => row.id)).toEqual([1])
    expect(options.value).toBe(initialOptions)
    expect(counts.value).toBe(initialCounts)
  })

  it('响应源列表变化并支持 initialStatus 与 getter 源', () => {
    const items = ref<SampleRow[]>([{ id: 1, running: false, cron: false }])
    const { activeStatus, counts, filtered } = useStatusFilter(() => items.value, defs, 'idle')

    expect(activeStatus.value).toBe('idle')
    expect(filtered.value.map((row) => row.id)).toEqual([1])

    items.value = [
      { id: 1, running: true, cron: false },
      { id: 2, running: false, cron: true },
    ]
    expect(counts.value.running).toBe(1)
    expect(counts.value.idle).toBe(1)
    expect(filtered.value.map((row) => row.id)).toEqual([2])
  })

  it('空列表与禁用项正确输出计数与选项', () => {
    const customDefs: readonly StatusFilterDef<SampleRow, 'all' | 'running'>[] = [
      { value: 'all', label: '全部' },
      { value: 'running', label: '运行中', match: (item) => item.running, disabled: true },
    ]

    const { counts, options, filtered } = useStatusFilter<SampleRow, 'all' | 'running'>(
      [],
      customDefs,
    )

    expect(counts.value).toEqual({ all: 0, running: 0 })
    expect(options.value).toEqual([
      { label: '全部 (0)', value: 'all' },
      { label: '运行中 (0)', value: 'running', disabled: true },
    ])
    expect(filtered.value).toEqual([])
  })
})
