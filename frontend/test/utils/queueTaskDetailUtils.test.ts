import { describe, expect, it } from 'vitest'

import {
  buildDownloadTaskDetailGroups,
  buildUploadTaskDetailGroups,
  getDownloadQueueLocationSummary,
  getQueuePathDirectory,
  getQueueRemotePathSummary,
  getUploadIncrementalHint,
  getUploadQueueLocationSummary,
  getUploadTransportDetailSummary,
  type DownloadQueueTaskDetailInput,
  type UploadQueueTaskDetailInput,
} from '@/utils/queueTaskDetailUtils'

const getFields = (groups: ReturnType<typeof buildDownloadTaskDetailGroups>) =>
  groups.flatMap((group) => group.fields)

const getGroup = (groups: ReturnType<typeof buildDownloadTaskDetailGroups>, key: string) => {
  const group = groups.find((candidate) => candidate.key === key)
  if (!group) {
    throw new Error(`未找到 ${key} 分组`)
  }
  return group
}

const createDownloadTask = (
  overrides: Partial<DownloadQueueTaskDetailInput> = {},
): DownloadQueueTaskDetailInput => ({
  id: 'download-task',
  source: 'strm_sync',
  source_type: '115',
  status: 2,
  ...overrides,
})

const createUploadTask = (
  overrides: Partial<UploadQueueTaskDetailInput> = {},
): UploadQueueTaskDetailInput => ({
  id: 'upload-task',
  source: 'strm_sync',
  source_type: '115',
  status: 2,
  ...overrides,
})

describe('queueTaskDetailUtils', () => {
  it('下载与上传任务详情保留全部状态的文案和语义标签类型', () => {
    const downloadStatuses: Array<[number, string, string]> = [
      [0, '等待下载', 'warning'],
      [1, '正在下载', 'primary'],
      [2, '下载完成', 'success'],
      [3, '下载失败', 'danger'],
      [4, '已取消', 'info'],
    ]
    for (const [status, value, tagType] of downloadStatuses) {
      expect(getFields(buildDownloadTaskDetailGroups(createDownloadTask({ status })))).toEqual(
        expect.arrayContaining([expect.objectContaining({ key: 'status', value, tagType })]),
      )
    }

    const uploadStatuses: Array<[number, string, string]> = [
      [0, '等待上传', 'warning'],
      [1, '正在上传', 'primary'],
      [2, '上传完成', 'success'],
      [3, '上传失败', 'danger'],
      [4, '已取消', 'info'],
      [5, '等待完成处理', 'primary'],
      [6, '正在完成处理', 'primary'],
    ]
    for (const [status, value, tagType] of uploadStatuses) {
      expect(getFields(buildUploadTaskDetailGroups(createUploadTask({ status })))).toEqual(
        expect.arrayContaining([expect.objectContaining({ key: 'status', value, tagType })]),
      )
    }
  })

  it('仅在存在增量语义时返回上传结果提示，避免与状态胶囊重复', () => {
    expect(getUploadIncrementalHint({ upload_result: 'rapid_upload' })).toBe('秒传成功')
    expect(getUploadIncrementalHint({ upload_result: 'remote_exists' })).toBe('远端已存在')
    expect(getUploadIncrementalHint({ upload_result: 'skipped_after_rapid_wait' })).toBe('跳过上传')
    expect(getUploadIncrementalHint({ upload_phase: 'rapid_waiting' })).toBe('等待秒传')
    expect(getUploadIncrementalHint({ upload_phase: 'multipart_uploading' })).toBe('')
    expect(getUploadIncrementalHint({ upload_result: 'multipart_uploaded' })).toBe('')
  })

  // This test protects the queue summary contract shared by the upload and download pages.
  it('只以远端完整路径生成队列摘要，历史记录明确显示未知路径，并正确提取展示目录', () => {
    expect(getQueueRemotePathSummary('/remote/movie.mkv')).toBe('/remote/movie.mkv')
    expect(getQueueRemotePathSummary('')).toBe('远端路径未知（历史记录未保存）')
    expect(getQueueRemotePathSummary(undefined)).toBe('远端路径未知（历史记录未保存）')
    expect(getQueuePathDirectory('/data/anime/Show/ep01.nfo')).toBe('/data/anime/Show')
    expect(getQueuePathDirectory('/ep01.nfo')).toBe('/')
    expect(getQueuePathDirectory('D:\\Media\\Anime\\ep01.nfo')).toBe('D:\\Media\\Anime')
    expect(getQueuePathDirectory('D:\\ep01.nfo')).toBe('D:\\')
    expect(getQueuePathDirectory('/data/anime/')).toBe('/data/anime')
    expect(getQueuePathDirectory('远端路径未知（历史记录未保存）')).toBe(
      '远端路径未知（历史记录未保存）',
    )
  })

  it('本地复制下载仅显示本地目标，远端任务保留完整路径或历史未知提示', () => {
    expect(
      getDownloadQueueLocationSummary({
        source_type: 'local',
        local_full_path: '/library/movie.nfo',
      }),
    ).toBe('下载至 /library/movie.nfo')
    expect(getDownloadQueueLocationSummary({ source_type: 'local' })).toBe('')
    expect(
      getDownloadQueueLocationSummary({
        source_type: '115',
        local_full_path: '/library/movie.nfo',
      }),
    ).toBe('远端路径未知（历史记录未保存）\n下载至 /library/movie.nfo')
    expect(
      getDownloadQueueLocationSummary({
        source_type: 'emby_media',
        local_full_path: '/library/movie.nfo',
      }),
    ).toBe('')
  })

  it('本地复制上传明确标记本地目标，不作为远端路径展示', () => {
    expect(
      getUploadQueueLocationSummary({
        source_type: 'local',
        local_full_path: '/source/movie.nfo',
        remote_full_path: '/target/movie.nfo',
      }),
    ).toBe('/source/movie.nfo\n复制至 /target/movie.nfo')
    expect(
      getUploadQueueLocationSummary({
        source_type: '115',
        local_full_path: '/source/movie.mkv',
      }),
    ).toBe('/source/movie.mkv\n上传至 远端路径未知（历史记录未保存）')
  })

  it('按来源展示远端身份，并隐藏本地与 Emby 的执行定位', () => {
    const regularGroups = buildDownloadTaskDetailGroups(
      createDownloadTask({
        file_size: 1024,
        remote_file_id: 'file-id',
        remote_pick_code: 'pick-code',
        remote_path: '/remote',
        remote_full_path: '/remote/movie.mkv',
        remote_sha1: 'remote-sha1',
        local_full_path: '/library/movie.mkv',
        retry_count: 2,
        last_retry_time: 1_700_000_000_000,
        error: '下载失败',
        start_time: 1_700_000_001_000,
        end_time: 1_700_000_002_000,
      }),
    )
    const regularFields = getFields(regularGroups)

    expect(regularFields).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ label: '任务 ID', value: 'download-task' }),
        expect.objectContaining({ label: '来源', value: 'STRM 同步' }),
        expect.objectContaining({ label: '来源类型', value: '115 网盘' }),
        expect.objectContaining({ label: '状态', value: '下载完成' }),
        expect.objectContaining({ label: '文件大小', value: '1 KB' }),
        expect.objectContaining({ label: '远端文件 ID', value: 'file-id' }),
        expect.objectContaining({ label: 'PickCode', value: 'pick-code' }),
        expect.objectContaining({ label: '远端目录路径', value: '/remote', fullWidth: true }),
        expect.objectContaining({
          label: '远端完整路径',
          value: '/remote/movie.mkv',
          fullWidth: true,
        }),
        expect.objectContaining({ label: 'SHA1', value: 'remote-sha1' }),
        expect.objectContaining({
          label: '本地目标路径',
          value: '/library/movie.mkv',
          fullWidth: true,
        }),
        expect.objectContaining({ label: '失败原因', value: '下载失败', fullWidth: true }),
        expect.objectContaining({ label: '重试次数', value: '2 次' }),
        expect.objectContaining({ label: '最近重试时间' }),
        expect.objectContaining({ label: '耗时', value: '1 秒' }),
      ]),
    )

    expect(getGroup(regularGroups, 'summary')).toMatchObject({ label: '摘要指标', columns: 4 })
    expect(getGroup(regularGroups, 'summary').fields.map((field) => field.label)).toEqual(
      expect.arrayContaining(['任务 ID', '来源', '来源类型', '状态', '文件大小', '耗时']),
    )
    expect(getGroup(regularGroups, 'location')).toMatchObject({ label: '路径与标识', columns: 3 })
    expect(getGroup(regularGroups, 'transfer')).toMatchObject({
      label: '传输清理与错误',
      columns: 2,
    })

    const sizeOnlyGroups = buildDownloadTaskDetailGroups(createDownloadTask({ file_size: 1024 }))
    expect(getGroup(sizeOnlyGroups, 'summary').fields).toEqual(
      expect.arrayContaining([expect.objectContaining({ label: '文件大小', value: '1 KB' })]),
    )
    expect(sizeOnlyGroups.map((group) => group.key)).not.toContain('transfer')

    const subSecondFields = getFields(
      buildDownloadTaskDetailGroups(
        createDownloadTask({
          start_time: 1_700_000_001_000,
          end_time: 1_700_000_001_350,
        }),
      ),
    )
    expect(subSecondFields).toEqual(
      expect.arrayContaining([expect.objectContaining({ label: '耗时', value: '350 ms' })]),
    )

    const localFields = getFields(
      buildDownloadTaskDetailGroups(
        createDownloadTask({
          source: 'local_file',
          source_type: 'local',
          remote_file_id: '/source/movie.mkv',
        }),
      ),
    )
    for (const label of ['远端文件 ID', 'PickCode', '远端完整路径']) {
      expect(localFields.map((field) => field.label)).not.toContain(label)
    }

    const embyFields = getFields(
      buildDownloadTaskDetailGroups(
        createDownloadTask({
          source_type: 'emby_media',
          remote_file_id: 'https://emby.example/extract',
          remote_path: 'emby-item-123',
          local_full_path: '',
        }),
      ),
    )

    for (const label of ['提取地址', 'Emby 条目 ID', '远端文件 ID', 'PickCode']) {
      expect(embyFields.map((field) => field.label)).not.toContain(label)
    }
    expect(embyFields.map((field) => field.label)).not.toContain('本地目标路径')

    const openListFields = getFields(
      buildDownloadTaskDetailGroups(
        createDownloadTask({
          source_type: 'openlist',
          remote_file_id: 'openlist-object-id',
          remote_full_path: '/remote/openlist/movie.mkv',
          remote_sha1: 'openlist-sha1',
          remote_md5: 'openlist-md5',
        }),
      ),
    )
    expect(openListFields).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ label: '远端文件 ID', value: 'openlist-object-id' }),
        expect.objectContaining({ label: 'SHA1', value: 'openlist-sha1' }),
        expect.objectContaining({ label: 'MD5', value: 'openlist-md5' }),
      ]),
    )
  })

  it('按来源和阶段显示上传专属详情，不生成空值占位', () => {
    const groups = buildUploadTaskDetailGroups(
      createUploadTask({
        source: 'directory_monitor',
        status: 2,
        file_size: 2 * 1024,
        upload_phase: 'completed',
        upload_result: 'multipart_uploaded',
        remote_full_path: '/remote/movie.mkv',
        remote_path_id: '115-parent-id',
        remote_file_id: 'completed-file-id',
        remote_pick_code: 'pick-code',
        remote_sha1: 'remote-sha1',
        replaced_remote_file_id: 'old-file-id',
        relative_path: 'Season 1/movie.mkv',
        source_deleted_at: 1_700_000_000_000,
        resume_state: 'resumed_session',
        total_parts: 10,
        uploaded_parts: 10,
        source_cleanup_status: 'completed',
        source_cleanup_error: '旧清理错误',
        error: '上传后回调失败',
        start_time: 1_700_000_001_000,
        end_time: 1_700_000_002_000,
      }),
    )
    const fields = getFields(groups)

    expect(fields).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ label: '上传结果', value: '上传完成' }),
        expect.objectContaining({ label: '失败原因', value: '上传后回调失败', fullWidth: true }),
        expect.objectContaining({ label: '远端完整路径', value: '/remote/movie.mkv' }),
        expect.objectContaining({ label: '远端父目录 ID', value: '115-parent-id' }),
        expect.objectContaining({ label: '远端文件 ID', value: 'completed-file-id' }),
        expect.objectContaining({ label: 'PickCode', value: 'pick-code' }),
        expect.objectContaining({ label: 'SHA1', value: 'remote-sha1' }),
        expect.objectContaining({ label: '旧文件 ID', value: 'old-file-id' }),
        expect.objectContaining({ label: '断点续传', value: '已恢复上传' }),
        expect.objectContaining({ label: '分片进度', value: '10/10' }),
        expect.objectContaining({ label: '源文件清理', value: '清理成功' }),
        expect.objectContaining({ label: '清理失败原因', value: '旧清理错误' }),
        expect.objectContaining({ label: '相对监控根目录', value: 'Season 1/movie.mkv' }),
        expect.objectContaining({ label: '源文件删除时间' }),
        expect.objectContaining({ label: '耗时', value: '1 秒' }),
      ]),
    )

    expect(getGroup(groups, 'summary')).toMatchObject({ label: '摘要指标', columns: 4 })
    expect(getGroup(groups, 'location')).toMatchObject({ label: '路径与标识', columns: 3 })
    expect(getGroup(groups, 'transfer')).toMatchObject({ label: '传输清理与错误', columns: 3 })
    expect(
      getGroup(groups, 'transfer')
        .fields.slice(0, 3)
        .map((field) => field.label),
    ).toEqual(['断点续传', '源文件清理', '分片进度'])

    const internalFields = getFields(
      buildUploadTaskDetailGroups({
        ...createUploadTask(),
        account_id: 1,
        sync_path_id: 2,
        sync_file_id: 3,
        scrape_media_file_id: 4,
        local_mtime: 5,
        local_mtime_ns: 6,
        is_season_or_tvshow_file: true,
        source_fingerprint: 'v1:1:2',
      } as UploadQueueTaskDetailInput & Record<string, unknown>),
    )
    expect(
      internalFields.filter((field) =>
        [
          'account_id',
          'sync_path_id',
          'sync_file_id',
          'scrape_media_file_id',
          'local_mtime',
          'local_mtime_ns',
          'is_season_or_tvshow_file',
          'source_fingerprint',
        ].includes(field.key),
      ),
    ).toHaveLength(0)
  })

  it('仅在正确来源和秒传等待阶段显示受限字段', () => {
    const openListFields = getFields(
      buildUploadTaskDetailGroups(
        createUploadTask({
          source_type: 'openlist',
          remote_path_id: '/media',
          upload_phase: 'rapid_waiting',
          rapid_wait_attempts: 2,
          rapid_wait_until: 1_700_000_000_000,
        }),
      ),
    )
    expect(openListFields).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ label: '秒传等待尝试次数', value: '2 次' }),
        expect.objectContaining({ label: '秒传等待截止时间' }),
      ]),
    )
    expect(openListFields.map((field) => field.label)).not.toContain('PickCode')

    // 纯按次数模式（rapid_wait_until=0）：展示实时尝试次数但隐藏截止时间
    const attemptOnlyFields = getFields(
      buildUploadTaskDetailGroups(
        createUploadTask({
          source_type: '115',
          upload_phase: 'rapid_waiting',
          rapid_wait_attempts: 2,
          rapid_wait_until: 0,
        }),
      ),
    )
    expect(attemptOnlyFields).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ label: '秒传等待尝试次数', value: '2 次' }),
      ]),
    )
    expect(attemptOnlyFields.map((field) => field.label)).not.toContain('秒传等待截止时间')

    const otherFields = getFields(
      buildUploadTaskDetailGroups(
        createUploadTask({
          source_type: 'baidupan',
          upload_phase: 'multipart_uploading',
          rapid_wait_attempts: 3,
          rapid_wait_until: 1_700_000_000_000,
          upload_result: 'multipart_uploaded',
          status: 1,
        }),
      ),
    )
    expect(otherFields).toEqual(
      expect.arrayContaining([expect.objectContaining({ label: '上传进度', value: '0%' })]),
    )
    for (const label of ['秒传等待尝试次数', '秒传等待截止时间', '上传结果']) {
      expect(otherFields.map((field) => field.label)).not.toContain(label)
    }

    const baiduFields = getFields(
      buildUploadTaskDetailGroups(
        createUploadTask({
          source_type: 'baidupan',
          remote_sha1: 'not-a-baidu-sha1',
          remote_md5: 'remote-md5',
        }),
      ),
    )
    expect(baiduFields).toEqual(
      expect.arrayContaining([expect.objectContaining({ label: 'MD5', value: 'remote-md5' })]),
    )
    expect(baiduFields.map((field) => field.label)).not.toContain('SHA1')

    const localFields = getFields(
      buildUploadTaskDetailGroups(
        createUploadTask({
          source_type: 'local',
          remote_file_id: 'not-a-remote-id',
          replaced_remote_file_id: 'not-an-old-remote-id',
        }),
      ),
    )
    expect(localFields.map((field) => field.label)).not.toContain('远端文件 ID')
    expect(localFields.map((field) => field.label)).not.toContain('旧文件 ID')
  })

  it('上传传输 Tooltip 同时保留完整错误和已有附加信息', () => {
    const error =
      '调用 115 上传 API 失败：本地文件已变化，不能复用断点续传 session：本地文件修改时间不匹配'
    const summary = getUploadTransportDetailSummary(
      createUploadTask({
        source: 'directory_monitor',
        resume_state: 'new_session',
        total_parts: 3,
        uploaded_parts: 1,
        source_cleanup_status: 'failed',
        source_cleanup_error: 'permission denied',
        error,
      }),
    )

    expect(summary).toContain('断点续传：新上传')
    expect(summary).toContain('分片进度：1/3')
    expect(summary).toContain('源文件清理：清理失败')
    expect(summary).toContain('清理失败原因：permission denied')
    expect(summary).toContain(`失败原因：${error}`)
  })
})
