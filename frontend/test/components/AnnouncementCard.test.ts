// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'

const { hooks, addHookMock, sanitizeMock } = vi.hoisted(() => {
  const registeredHooks: Array<(node: Element) => void> = []
  const addHook = vi.fn((entryPoint: string, fn: (node: Element) => void) => {
    if (entryPoint === 'afterSanitizeAttributes') {
      registeredHooks.push(fn)
    }
  })
  // happy-dom 与 DOMPurify 3.5 存在 DOMParser 兼容问题，这里模拟清洗并执行已注册的 afterSanitizeAttributes hook。
  const sanitize = vi.fn((dirty: string) => {
    const cleaned = dirty
      .replace(/<script[\s\S]*?<\/script>/gi, '')
      .replace(/\shref\s*=\s*"javascript:[^"]*"/gi, '')
    const template = document.createElement('template')
    template.innerHTML = cleaned
    for (const el of Array.from(template.content.querySelectorAll('*'))) {
      for (const hook of registeredHooks) {
        hook(el)
      }
    }
    return template.innerHTML
  })
  return { hooks: registeredHooks, addHookMock: addHook, sanitizeMock: sanitize }
})

vi.mock('dompurify', () => ({
  default: {
    addHook: addHookMock,
    sanitize: sanitizeMock,
  },
}))

import AnnouncementCard from '@/components/dashboard/AnnouncementCard.vue'
import type { Announcement } from '@/api/dashboard'
import { httpKey } from '@/http/client'

enableAutoUnmount(afterEach)

const mountAnnouncementCard = async (announcements: Announcement[]) => {
  const get = vi.fn().mockResolvedValue({
    status: 200,
    data: {
      status: 200,
      data: announcements,
    },
  })

  const wrapper = mount(AnnouncementCard, {
    global: {
      provide: { [httpKey]: { get } },
      directives: { loading: () => undefined },
    },
  })

  await flushPromises()
  if (announcements.length > 0) {
    await vi.waitFor(() => {
      expect(wrapper.findAll('.content-text').some((el) => el.text().length > 0)).toBe(true)
    })
  }
  return wrapper
}

describe('AnnouncementCard', () => {
  afterEach(() => {
    sanitizeMock.mockClear()
    vi.restoreAllMocks()
  })

  it('原生渲染 Markdown、经 DOMPurify 清洗 XSS 并通过 hook 为外链补齐安全属性', async () => {
    const markdown = [
      '支持 **加粗**、`inline-code`、[项目文档](https://github.com/chen8945/QMediaSync/wiki) 与 <a href="//example.com/notice">协议相对外链</a>',
      '',
      '- 第一项',
      '- 第二项',
      '',
      '<script>window.__announcementXss = true</script>',
      '<a href="javascript:alert(1)">危险链接</a>',
    ].join('\n')

    const wrapper = await mountAnnouncementCard([
      {
        id: 1,
        title: '系统通知',
        time: '2026-12-30',
        content: markdown,
      },
    ])

    const contentEl = wrapper.get('.content-text')
    expect(hooks.length).toBeGreaterThan(0)
    expect(sanitizeMock).toHaveBeenCalledTimes(1)
    expect(contentEl.classes()).toContain('qms-prose')
    expect(contentEl.get('strong').text()).toBe('加粗')
    expect(contentEl.get('code').text()).toBe('inline-code')
    expect(contentEl.findAll('li').map((el) => el.text())).toEqual(['第一项', '第二项'])
    expect(contentEl.find('script').exists()).toBe(false)

    const links = contentEl.findAll('a')
    expect(links[0]!.attributes('href')).toBe('https://github.com/chen8945/QMediaSync/wiki')
    expect(links[0]!.attributes('target')).toBe('_blank')
    expect(links[0]!.attributes('rel')).toBe('noopener noreferrer')
    expect(links[1]!.attributes('href')).toBe('//example.com/notice')
    expect(links[1]!.attributes('target')).toBe('_blank')
    expect(links[1]!.attributes('rel')).toBe('noopener noreferrer')
    expect(links[2]?.attributes('href')).toBeUndefined()
  })

  it('置顶公告优先排在前面，并按 level 展示提醒与重要语义标识', async () => {
    const wrapper = await mountAnnouncementCard([
      { id: 1, title: '普通公告', time: '2026-12-28', content: '普通内容', level: 'info' },
      {
        id: 2,
        title: '停服维护',
        time: '2026-12-29',
        content: '重要内容',
        level: 'danger',
        pinned: true,
      },
      { id: 3, title: '限流提醒', time: '2026-12-30', content: '提醒内容', level: 'warning' },
    ])

    const rows = wrapper.findAll('.announcement-item')
    expect(rows).toHaveLength(3)
    expect(rows.map((row) => row.get('.announcement-title').text())).toEqual([
      '停服维护',
      '普通公告',
      '限流提醒',
    ])

    expect(rows[0]!.classes()).toContain('announcement-item--danger')
    expect(rows[0]!.text()).toContain('置顶')
    expect(rows[0]!.text()).toContain('重要')

    expect(rows[1]!.classes()).not.toContain('announcement-item--warning')
    expect(rows[1]!.classes()).not.toContain('announcement-item--danger')

    expect(rows[2]!.classes()).toContain('announcement-item--warning')
    expect(rows[2]!.text()).toContain('提醒')
  })
})
