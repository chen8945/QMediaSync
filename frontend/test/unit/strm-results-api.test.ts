import axios from 'axios'
import { describe, expect, it, vi } from 'vitest'
import {
  cancelStrmTask,
  fetchStrmResults,
  fetchStrmTaskDetail,
  strmRefreshStatus,
  strmResultStatus,
} from '@/api/strmResults'

describe('STRM 后处理状态与任务 API', () => {
  it('区分跳过、完成、失败并保留未知状态', () => {
    expect(strmResultStatus('skipped')).toBe('已跳过')
    expect(strmResultStatus('completed')).toBe('已完成')
    expect(strmResultStatus('failed')).toBe('失败')
    expect(strmResultStatus('future')).toBe('未知状态（future）')
    expect(strmResultStatus('')).toContain('未记录')
    expect(strmRefreshStatus('not_requested')).toBe('未启用刷新')
    expect(strmRefreshStatus('submitted')).toBe('已提交刷新')
    expect(strmRefreshStatus('skipped')).toBe('已跳过')
    expect(strmRefreshStatus('retrying')).toBe('刷新重试中')
    expect(strmRefreshStatus('no_changes')).toBe('无变更')
    expect(strmRefreshStatus('pending')).toBe('待刷新')
    expect(strmRefreshStatus('')).toBe('未触发')
    expect(strmRefreshStatus('custom_future')).toBe('custom_future')
  })

  it('支持任务列表、详情（含子任务）与取消接口', async () => {
    const sampleTask = {
      id: 42,
      parent_task_id: 0,
      upload_task_id: 0,
      sync_path_id: 7,
      source: 'webhook',
      task_type: 'batch_files',
      source_type: '115',
      file_name: '',
      directory_path: '/movies',
      status: 'completed',
      error_message: '',
      changed_items: 2,
      new_meta_items: 1,
      refresh_status: 'submitted',
    }
    const adapter = vi.fn(async (config) => ({
      config,
      status: 200,
      statusText: 'OK',
      headers: {},
      data: {
        status: 200,
        message: config.url?.endsWith('/cancel') ? 'STRM 任务已取消' : '',
        data: config.url?.endsWith('/cancel')
          ? { task: sampleTask, cancelled_task_ids: [42], already_cancelled: false }
          : config.url?.endsWith('/42')
            ? { ...sampleTask, children: [] }
            : { items: [sampleTask], total: 1 },
      },
    }))
    const http = axios.create({ adapter })

    const list = await fetchStrmResults(http, {
      page: 1,
      page_size: 20,
      source_type: '115',
      status: 'completed',
    })
    expect(list.items[0]).toMatchObject({
      changed_items: 2,
      new_meta_items: 1,
      refresh_status: 'submitted',
      source_type: '115',
    })

    const detail = await fetchStrmTaskDetail(http, 42, { include_children: true })
    expect(detail.id).toBe(42)

    const cancel = await cancelStrmTask(http, 42)
    expect(cancel.data.cancelled_task_ids).toEqual([42])
    expect(cancel.message).toBe('STRM 任务已取消')

    expect(adapter.mock.calls.map(([c]) => [c.method, c.url, c.params])).toEqual([
      [
        'get',
        '/api/strm/tasks',
        { page: 1, page_size: 20, source_type: '115', status: 'completed' },
      ],
      ['get', '/api/strm/tasks/42', { include_children: true }],
      ['post', '/api/strm/tasks/42/cancel', undefined],
    ])
  })
})
