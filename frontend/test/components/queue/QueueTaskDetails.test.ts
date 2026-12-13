// @vitest-environment happy-dom
import { mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { describe, expect, it } from 'vitest'

import CopyTextButton from '@/components/common/CopyTextButton.vue'
import QueueTaskDetails from '@/components/queue/QueueTaskDetails.vue'

describe('QueueTaskDetails', () => {
  it('在整行字段前补齐当前行，避免长错误文本挤入剩余列', () => {
    const wrapper = mount(QueueTaskDetails, {
      props: {
        maxColumns: 5,
        groups: [
          {
            key: 'transfer',
            label: '传输信息',
            columns: 3,
            fields: [
              { key: 'size', label: '文件大小', value: '1 KiB' },
              { key: 'phase', label: '上传阶段', value: '上传失败' },
              { key: 'retry-count', label: '重试次数', value: '1 次' },
              { key: 'last-retry-time', label: '最近重试时间', value: '2026-07-26 12:00:00' },
              { key: 'error', label: '失败原因', value: '远端服务不可用', fullWidth: true },
            ],
          },
        ],
      },
      global: {
        stubs: {
          'el-descriptions': {
            props: ['column', 'direction'],
            template:
              '<div class="descriptions" :data-columns="column" :data-direction="direction"><slot /></div>',
          },
          'el-descriptions-item': {
            props: ['label', 'span'],
            template:
              '<div class="description-item" :data-label="label" :data-span="span"><div class="description-label"><slot name="label">{{ label }}</slot></div><div class="description-content"><slot /></div></div>',
          },
          'el-tag': { template: '<span><slot /></span>' },
        },
      },
    })

    expect(wrapper.get('.descriptions').attributes('data-columns')).toBe('3')
    expect(wrapper.get('.descriptions').attributes('data-direction')).toBe('vertical')
    expect(
      wrapper.findAll('.description-item').map((item) => item.attributes('data-span')),
    ).toEqual(['1', '1', '1', '3', '3'])

    wrapper.unmount()
  })

  it('将可复制字段的复制按钮紧邻字段标签渲染，不再放在值容器内', () => {
    const wrapper = mount(QueueTaskDetails, {
      props: {
        maxColumns: 4,
        groups: [
          {
            key: 'transfer',
            label: '传输信息',
            columns: 2,
            fields: [
              { key: 'size', label: '文件大小', value: '1 KiB' },
              { key: 'local-path', label: '本地路径', value: '-' },
              { key: 'remote-path', label: '远端路径', value: '/media/movie.mkv' },
              { key: 'error', label: '失败原因', value: '远端服务不可用', fullWidth: true },
            ],
          },
        ],
      },
      global: {
        plugins: [ElementPlus],
      },
    })

    const labels = wrapper.findAll('.el-descriptions__label')
    const contents = wrapper.findAll('.el-descriptions__content')

    expect(wrapper.find('.queue-task-detail-value-row').exists()).toBe(false)

    const sizeLabel = labels.find((cell) => cell.text().includes('文件大小'))!
    const localPathLabel = labels.find((cell) => cell.text().includes('本地路径'))!
    const remotePathLabel = labels.find((cell) => cell.text().includes('远端路径'))!
    const errorLabel = labels.find((cell) => cell.text().includes('失败原因'))!

    expect(sizeLabel.findComponent(CopyTextButton).exists()).toBe(false)
    expect(localPathLabel.findComponent(CopyTextButton).exists()).toBe(false)

    const remoteCopy = remotePathLabel.findComponent(CopyTextButton)
    expect(remoteCopy.exists()).toBe(true)
    expect(remoteCopy.props('iconOnly')).toBe(true)
    expect(remoteCopy.props('ariaLabel')).toBe('复制远端路径')
    expect(remoteCopy.props('text')).toBe('/media/movie.mkv')
    expect(remotePathLabel.find('.queue-task-detail-label').exists()).toBe(true)

    const errorCopy = errorLabel.findComponent(CopyTextButton)
    expect(errorCopy.exists()).toBe(true)
    expect(errorCopy.props('iconOnly')).toBe(true)
    expect(errorCopy.props('ariaLabel')).toBe('复制失败原因')
    expect(errorCopy.props('text')).toBe('远端服务不可用')

    for (const content of contents) {
      expect(content.findComponent(CopyTextButton).exists()).toBe(false)
    }

    wrapper.unmount()
  })
})
