import { describe, expect, it } from 'vitest'

import {
  countMounts,
  countRunningTasks,
  countTodayCompleted,
  isStatsCapped,
} from '@/utils/consoleStats'

describe('控制台统计口径', () => {
  it('今日完成只统计今天结束的记录并忽略未完成记录', () => {
    const startOfToday = 1_700_000_000

    expect(
      countTodayCompleted(
        [
          { finish_at: startOfToday },
          { finish_at: startOfToday + 10 },
          { finish_at: startOfToday - 1 },
          { finish_at: null },
        ],
        startOfToday,
      ),
    ).toBe(2)
  })

  it('运行中合并同步任务与上下行处理中数量', () => {
    expect(countRunningTasks([{ status: 1 }, { status: 2 }, { status: 0 }], 2, 3)).toBe(6)
  })

  it('挂载源合并云账号与本地同步目录', () => {
    expect(countMounts(4, 2)).toBe(6)
  })

  it('只有达到翻页上限时才标记为下限', () => {
    expect(isStatsCapped(20, 20)).toBe(true)
    expect(isStatsCapped(19, 20)).toBe(false)
  })
})
