// @vitest-environment happy-dom

import { shallowMount } from '@vue/test-utils'
import { nextTick, shallowRef } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import AppSyncTaskDetail from '@/views/sync/AppSyncTaskDetail.vue'
import type { SyncLedgerState, SyncTask, SyncTaskStatus } from '@/types/syncTaskStream'

const task = shallowRef<SyncTask>()
const loading = shallowRef(false)
const connectionState = shallowRef<'idle' | 'connecting' | 'connected' | 'reconnecting'>('idle')
const terminal = shallowRef(true)
const unsupported = shallowRef(false)
const errorMessage = shallowRef('')
const reconnect = vi.fn()
const baseTask: SyncTask = {
  id: 8,
  sync_path_id: 2,
  created_at: 10_000,
  updated_at: 20_000,
  finish_at: 20_000,
  status: 2,
  sub_status: 2,
  total: 6,
  new_strm: 2,
  new_meta: 0,
  new_upload: 0,
  net_file_start_at: 10_000,
  net_file_finish_at: 15_000,
  local_file_start_at: 15_000,
  local_file_finish_at: 20_000,
  local_path: '/strm',
  remote_path: '/cloud',
  fail_reason: '',
}
vi.mock('vue-router', () => ({
  useRoute: () => ({ params: { id: '8' } }),
  useRouter: () => ({}),
}))
vi.mock('@/composables/useLogFileActions', () => ({
  useLogFileActions: () => ({ downloadLogFile: vi.fn() }),
}))
vi.mock('@/composables/useSyncTaskStream', () => ({
  useSyncTaskStream: () => ({
    task,
    loading,
    connectionState,
    terminal,
    unsupported,
    errorMessage,
    logPath: shallowRef(''),
    resultErrorMessage: shallowRef(''),
    resultLoading: shallowRef(false),
    reloadResult: vi.fn(),
    reconnect,
  }),
}))

describe('同步任务失败范围展示', () => {
  it.each<[SyncTaskStatus, string]>([
    [4, '部分完成'],
    [5, '扫描不完整'],
    [6, '已取消'],
  ])('终态 %s 展示实际结果、失败范围和清理保护', (status, label) => {
    task.value = {
      ...baseTask,
      status,
      fail_reason: '目录读取失败',
      scan_result: {
        succeeded_files: 2,
        failed_files: 1,
        skipped_files: 3,
        failures: [{ kind: 'directory', path: '/cloud/locked', reason: '无权读取' }],
        cleanup_status: 'partial',
        cleanup_reason: '保留受影响的目录及后代',
      },
    }
    const wrapper = shallowMount(AppSyncTaskDetail, {
      global: { renderStubDefaultSlot: true, directives: { loading: () => {} } },
    })
    expect(wrapper.text()).toContain(label)
    expect(wrapper.text()).toContain('成功 2，失败 1，跳过 3')
    expect(wrapper.text()).toContain('仅清理完整范围')
    expect(wrapper.text()).toContain('保留受影响的目录及后代')
    expect(wrapper.findComponent({ name: 'SyncTaskFailures' }).props()).toMatchObject({
      syncId: 8,
      status,
    })
    expect(wrapper.text()).not.toContain('完成任务')
    wrapper.unmount()
  })

  it('历史记录没有结果明细时显示未记录', () => {
    task.value = { ...baseTask }
    const wrapper = shallowMount(AppSyncTaskDetail, {
      global: { renderStubDefaultSlot: true, directives: { loading: () => {} } },
    })
    expect(wrapper.text()).toContain('未记录')
    expect(wrapper.text()).not.toContain('成功 0，失败 0，跳过 0')
    wrapper.unmount()
  })
})

describe('同步任务后台结果与双耗时', () => {
  it('时间线、生成和总耗时使用毫秒，开始结束时间仍显示到秒', () => {
    task.value = {
      ...baseTask,
      net_file_duration_ms: 123,
      local_file_duration_ms: 0,
      generation_duration_ms: 1234,
      total_duration_ms: 61230,
      ledger_status: 'completed',
      ledger_finished_at: 72_000,
    }
    const wrapper = shallowMount(AppSyncTaskDetail, {
      global: { renderStubDefaultSlot: true, directives: { loading: () => {} } },
    })
    expect(wrapper.text()).toContain('耗时：123 ms')
    expect(wrapper.text()).toContain('耗时：<1 ms')
    const description = (name: string) =>
      wrapper
        .findAll('el-descriptions-item-stub')
        .find((item) => item.attributes('label') === name)!
        .text()
    expect(description('生成耗时')).toBe('1.23 秒')
    expect(description('总耗时')).toBe('1 分 1 秒')
    expect(description('开始时间')).toMatch(/\d{2}:\d{2}:\d{2}$/)
    expect(description('结束时间')).toMatch(/\d{2}:\d{2}:\d{2}$/)
    wrapper.unmount()
  })

  it.each<[SyncLedgerState, string, string]>([
    [{ ledger_status: 'pending' }, '等待后台更新记录', '统计中'],
    [{ ledger_status: 'running' }, '后台更新记录中', '统计中'],
    [{ ledger_status: 'completed', ledger_finished_at: 28_000 }, '记录更新完成', '18 秒'],
    [{ ledger_status: 'completed', ledger_finished_at: 18_000 }, '记录更新完成', '10 秒'],
    [
      { ledger_status: 'failed', ledger_finished_at: 28_000, ledger_error: '事务写入失败' },
      '记录更新失败',
      '18 秒',
    ],
    [{ ledger_status: 'interrupted', ledger_finished_at: 25_000 }, '记录更新中断', '15 秒'],
    [{ ledger_status: 'interrupted', ledger_finished_at: null }, '记录更新中断', '未完整统计'],
    [{ ledger_status: 'not_required' }, '无需更新记录', '10 秒'],
    [{ ledger_status: null }, '未记录', '未记录'],
    [{}, '未记录', '未记录'],
  ])('后台 %j 保留固定生成时间并显示实际总耗时', (ledger, label, total) => {
    task.value = { ...baseTask, ...ledger }
    const wrapper = shallowMount(AppSyncTaskDetail, {
      global: { renderStubDefaultSlot: true, directives: { loading: () => {} } },
    })
    const description = (name: string) =>
      wrapper
        .findAll('el-descriptions-item-stub')
        .find((item) => item.attributes('label') === name)!
        .text()
    expect(description('生成耗时')).toBe('10 秒')
    expect(description('文件记录更新')).toBe(label)
    expect(description('总耗时')).toBe(total)
    if (ledger.ledger_error) expect(description('文件记录更新原因')).toBe(ledger.ledger_error)
    wrapper.unmount()
  })

  it('后台更新响应刷新当前详情且不改变生成耗时', async () => {
    task.value = { ...baseTask, ledger_status: 'pending' }
    const wrapper = shallowMount(AppSyncTaskDetail, {
      global: { renderStubDefaultSlot: true, directives: { loading: () => {} } },
    })
    expect(wrapper.text()).toContain('等待后台更新记录')
    task.value = {
      ...baseTask,
      ledger_status: 'failed',
      ledger_finished_at: 28_000,
      ledger_error: '数据库不可用',
    }
    await nextTick()
    expect(wrapper.text()).toContain('记录更新失败')
    expect(wrapper.text()).toContain('数据库不可用')
    expect(wrapper.text()).toContain('10 秒')
    expect(wrapper.text()).toContain('18 秒')
    wrapper.unmount()
  })
})

describe('同步任务状态流错误重试', () => {
  it('非终态错误告警提供重试按钮并调用 reconnect，终态不展示无效重试', async () => {
    reconnect.mockReset()
    task.value = undefined
    loading.value = false
    connectionState.value = 'idle'
    terminal.value = false
    unsupported.value = true
    errorMessage.value = '服务器处理请求失败。如问题持续，请查看服务日志'

    const wrapper = shallowMount(AppSyncTaskDetail, {
      global: {
        renderStubDefaultSlot: true,
        directives: { loading: () => {} },
        stubs: {
          ElAlert: {
            props: ['title'],
            template: '<div class="el-alert-stub"><span>{{ title }}</span><slot /></div>',
          },
          ElButton: {
            template: '<button type="button"><slot /></button>',
          },
        },
      },
    })

    const alerts = wrapper.findAll('.el-alert-stub')
    expect(alerts).toHaveLength(2)
    expect(alerts[1]!.text()).toContain('服务器处理请求失败')
    const retryButton = alerts[1]!.findAll('button').find((btn) => btn.text().trim() === '重试')
    expect(retryButton).toBeDefined()
    await retryButton!.trigger('click')
    expect(reconnect).toHaveBeenCalledOnce()

    // 终态（例如任务已删除）不展示无法触发重连的按钮
    terminal.value = true
    unsupported.value = false
    errorMessage.value = '同步记录已删除'
    await nextTick()
    expect(wrapper.findAll('.el-alert-stub')).toHaveLength(1)
    expect(
      wrapper
        .get('.el-alert-stub')
        .findAll('button')
        .find((btn) => btn.text().trim() === '重试'),
    ).toBeUndefined()

    errorMessage.value = ''
    wrapper.unmount()
  })
})
