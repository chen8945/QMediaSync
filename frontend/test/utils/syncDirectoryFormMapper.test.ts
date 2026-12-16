import { describe, expect, it } from 'vitest'
import type { SyncPath } from '@/api/syncPaths'
import {
  buildSaveSyncPathPayload,
  calculateSyncDirectoryStrmPath,
  createDefaultSyncDirectoryFormState,
  mapSyncPathFieldError,
  normalizeSyncDirectoryFormForDirty,
  syncPathToFormState,
} from '@/utils/syncDirectoryFormMapper'

const makeSyncPath = (overrides: Partial<SyncPath> = {}): SyncPath => ({
  id: 12,
  source_type: '115',
  account_id: 3,
  account_name: '115 主账号',
  base_cid: ' cid-123 ',
  local_path: ' /strm/root ',
  remote_path: '/Media /Movies ',
  root_local_path: 'Media/Movies',
  root_path_parts: [
    { file_id: '1', file_name: 'Media ' },
    { file_id: '2', file_name: 'Movies ' },
  ],
  enable_cron: false,
  custom_config: true,
  local_proxy: 0,
  strm_base_url: ' https://strm.example.com ',
  cron: ' 0 */6 * * * ',
  min_video_size_bytes: 2_500_000,
  video_ext_arr: ['.mkv', '.mp4'],
  meta_ext_arr: ['.nfo'],
  exclude_name_arr: ['sample'],
  exclude_name_regex_arr: ['^tmp_'],
  upload_meta: 1,
  download_meta: 1,
  delete_dir: 0,
  add_path: 2,
  check_meta_mtime: 1,
  created_at: 0,
  updated_at: 0,
  last_sync_at: 0,
  directory_upload_enabled: false,
  is_running: 0,
  ...overrides,
})

describe('syncDirectoryFormMapper', () => {
  it('往返保留远端目录首尾空格、无损精确字节基线且隔离数组与 root_path_parts 引用', () => {
    const directory = makeSyncPath()
    const backfill = syncPathToFormState(directory)

    expect(backfill.selectedDirPath).toBe('/Media /Movies ')
    expect(backfill.selectedRootLocalPath).toBe('Media/Movies')
    expect(backfill.form.enable_cron).toBe(false)
    expect(backfill.minVideoSizeBaseline.rawBytes).toBe(2_500_000)
    expect(backfill.minVideoSizeBaseline.edited).toBe(false)

    // 修改表单数组与 root_path_parts 不应污染输入 DTO
    backfill.form.video_ext.push('.avi')
    backfill.form.root_path_parts![0]!.file_name = 'Mutated'
    expect(directory.video_ext_arr).toEqual(['.mkv', '.mp4'])
    expect(directory.root_path_parts![0]!.file_name).toBe('Media ')

    const payload = buildSaveSyncPathPayload(backfill.form, {
      selectedDirPath: backfill.selectedDirPath,
      minVideoSizeBaseline: backfill.minVideoSizeBaseline,
    })

    expect(payload).toEqual({
      sync_path: {
        source_type: '115',
        account_id: 3,
        base_cid: 'cid-123',
        local_path: '/strm/root',
        remote_path: '/Media /Movies ',
        root_path_parts: [
          { file_id: '1', file_name: 'Mutated' },
          { file_id: '2', file_name: 'Movies ' },
        ],
        enable_cron: false,
        custom_config: true,
        setting: {
          local_proxy: 0,
          strm_base_url: 'https://strm.example.com',
          cron: '0 */6 * * *',
          min_video_size_bytes: 2_500_000,
          video_ext_arr: ['.mkv', '.mp4', '.avi'],
          meta_ext_arr: ['.nfo'],
          exclude_name_arr: ['sample'],
          exclude_name_regex_arr: ['^tmp_'],
          upload_meta: 1,
          download_meta: 1,
          delete_dir: 0,
          add_path: 2,
          check_meta_mtime: 1,
        },
      },
      directory_upload: null,
    })
  })

  it('正确处理 -1 继承语义、编辑后 MiB 换算及脏检查远端空格边界', () => {
    const inherit = syncPathToFormState(
      makeSyncPath({ min_video_size_bytes: -1, root_path_parts: undefined }),
    )
    expect(inherit.form.min_video_size_mib).toBe(-1)

    const inheritPayload = buildSaveSyncPathPayload(inherit.form, {
      selectedDirPath: inherit.selectedDirPath,
      minVideoSizeBaseline: inherit.minVideoSizeBaseline,
    })
    expect(inheritPayload.sync_path.setting.min_video_size_bytes).toBe(-1)
    expect('root_path_parts' in inheritPayload.sync_path).toBe(false)

    inherit.minVideoSizeBaseline.edited = true
    inherit.form.min_video_size_mib = 5
    const editedPayload = buildSaveSyncPathPayload(inherit.form, {
      selectedDirPath: inherit.selectedDirPath,
      minVideoSizeBaseline: inherit.minVideoSizeBaseline,
    })
    expect(editedPayload.sync_path.setting.min_video_size_bytes).toBe(5 * 1024 * 1024)

    const base = createDefaultSyncDirectoryFormState()
    const snapA = normalizeSyncDirectoryFormForDirty({ ...base, remote_path: '/alist/media' })
    const snapB = normalizeSyncDirectoryFormForDirty({ ...base, remote_path: '/alist/media ' })
    expect(snapA.remote_path).not.toBe(snapB.remote_path)
  })

  it('按来源与操作系统计算 STRM 路径预览并映射后端字段错误', () => {
    expect(
      calculateSyncDirectoryStrmPath({
        sourceType: 'local',
        localPath: '/local/strm',
        remotePath: '/src/media',
      }),
    ).toBe('/local/strm')
    expect(
      calculateSyncDirectoryStrmPath({
        sourceType: '115',
        localPath: '/strm',
        remotePath: '/原始/目录',
        rootLocalPath: 'converted/dir',
        isWindows: false,
      }),
    ).toBe('/strm/converted/dir')
    expect(
      calculateSyncDirectoryStrmPath({
        sourceType: '115',
        localPath: '/strm',
        remotePath: '',
        rootLocalPath: 'converted/dir',
      }),
    ).toBe('')
    expect(
      calculateSyncDirectoryStrmPath({
        sourceType: 'openlist',
        localPath: 'D:\\strm',
        remotePath: '/alist/media',
        isWindows: true,
      }),
    ).toBe('D:\\strm\\alist\\media')

    expect(mapSyncPathFieldError('exclude_name_regex_arr[0]', '首条无效')).toEqual({
      key: 'exclude_name_regex',
      message: '第 1 条：首条无效',
    })
    expect(mapSyncPathFieldError('exclude_name_regex_arr[1]', '无效正则')).toEqual({
      key: 'exclude_name_regex',
      message: '第 2 条：无效正则',
    })
    expect(mapSyncPathFieldError('exclude_name_regex_arr', '不能为空')).toEqual({
      key: 'exclude_name_regex',
      message: '不能为空',
    })
    expect(mapSyncPathFieldError('remote_path', '目录越界')).toEqual({
      key: 'base_cid',
      message: '目录越界',
    })
    expect(mapSyncPathFieldError('min_video_size_bytes', '不能小于 -1')).toEqual({
      key: 'min_video_size_mib',
      message: '不能小于 -1',
    })
    expect(mapSyncPathFieldError('unknown_field', 'ignored')).toBeNull()
    expect(mapSyncPathFieldError('toString', 'ignored')).toBeNull()
  })
})
