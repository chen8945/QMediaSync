import { describe, expect, it } from 'vitest'
import {
  DirectoryRunState,
  getDirectoryRunStatusClass,
  getDirectoryRunStatusText,
  getDirectoryRunStatusTone,
  isDirectoryIdle,
  isDirectoryRunning,
  isDirectoryWaiting,
} from '@/utils/directoryRunStatusUtils'

describe('directoryRunStatusUtils', () => {
  it('DirectoryRunState 精确映射 0=空闲、1=等待中、2=运行中', () => {
    expect(DirectoryRunState).toEqual({
      Idle: 0,
      Waiting: 1,
      Running: 2,
    })
  })

  it('状态判断函数同时支持行对象与状态数值', () => {
    const idleRow = { is_running: DirectoryRunState.Idle }
    const waitingRow = { is_running: DirectoryRunState.Waiting }
    const runningRow = { is_running: DirectoryRunState.Running }
    const unknownRow = { is_running: 99 }

    expect(isDirectoryIdle(idleRow)).toBe(true)
    expect(isDirectoryIdle(0)).toBe(true)
    expect(isDirectoryIdle(waitingRow)).toBe(false)
    expect(isDirectoryIdle(runningRow)).toBe(false)
    expect(isDirectoryIdle(unknownRow)).toBe(false)

    expect(isDirectoryWaiting(waitingRow)).toBe(true)
    expect(isDirectoryWaiting(1)).toBe(true)
    expect(isDirectoryWaiting(idleRow)).toBe(false)
    expect(isDirectoryWaiting(runningRow)).toBe(false)

    expect(isDirectoryRunning(runningRow)).toBe(true)
    expect(isDirectoryRunning(2)).toBe(true)
    expect(isDirectoryRunning(idleRow)).toBe(false)
    expect(isDirectoryRunning(waitingRow)).toBe(false)
  })

  it('类名、色调与文案映射与现有约定一致', () => {
    expect(getDirectoryRunStatusClass({ is_running: 2 })).toBe('status-running')
    expect(getDirectoryRunStatusClass({ is_running: 1 })).toBe('status-waiting')
    expect(getDirectoryRunStatusClass({ is_running: 0 })).toBe('status-idle')

    expect(getDirectoryRunStatusTone({ is_running: 2 })).toBe('running')
    expect(getDirectoryRunStatusTone({ is_running: 1 })).toBe('waiting')
    expect(getDirectoryRunStatusTone({ is_running: 0 })).toBe('idle')

    expect(getDirectoryRunStatusText({ is_running: 2 })).toBe('运行中')
    expect(getDirectoryRunStatusText({ is_running: 1 })).toBe('等待中')
    expect(getDirectoryRunStatusText({ is_running: 0 })).toBe('空闲')
  })
})
