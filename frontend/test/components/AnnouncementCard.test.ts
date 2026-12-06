// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'

const { sanitizeMock } = vi.hoisted(() => ({
  sanitizeMock: vi.fn((dirty: string) => dirty.replace(/<script[\s\S]*?<\/script>/gi, '')),
}))

vi.mock('dompurify', () => ({
  default: {
    sanitize: sanitizeMock,
  },
}))

import AnnouncementCard from '@/components/dashboard/AnnouncementCard.vue'
import { httpKey } from '@/http/client'

enableAutoUnmount(afterEach)

const mountAnnouncementCard = async (content: string) => {
  const get = vi.fn().mockResolvedValue({
    status: 200,
    data: {
      status: 200,
      data: [
        {
          id: 1,
          title: '系统通知',
          time: '2026-12-05',
          content,
        },
      ],
    },
  })

  const wrapper = mount(AnnouncementCard, {
    global: {
      provide: { [httpKey]: { get } },
      directives: { loading: () => undefined },
    },
  })

  await flushPromises()
  await vi.waitFor(() => {
    expect(wrapper.get('.content-text').text().length).toBeGreaterThan(0)
  })
  return wrapper
}

describe('AnnouncementCard', () => {
  afterEach(() => {
    sanitizeMock.mockClear()
    vi.restoreAllMocks()
  })

  it('先经 DOMPurify 清洗，再规范化内联黑字、白底与超大字号，并保留警示语义类', async () => {
    const html = [
      '<p style="color: #000000; background-color: #ffffff; font-size: 28px; line-height: 2.4;">普通公告正文</p>',
      '<span style="color: rgb(255, 0, 0); font-size: 32px; font-weight: bold;">请控制并发数量</span>',
      '<span style="color: orange; font-size: 24px;">维护提醒</span>',
      '<font color="black" size="6">旧标签黑字</font>',
      '<font color="#d92d20" size="5">旧标签红字</font>',
      '<script>window.__announcementXss = true</script>',
    ].join('')

    const wrapper = await mountAnnouncementCard(html)
    const contentEl = wrapper.get('.content-text')

    expect(sanitizeMock).toHaveBeenCalledWith(html)
    expect(contentEl.find('script').exists()).toBe(false)

    const paragraph = contentEl.get('p')
    expect(paragraph.text()).toBe('普通公告正文')
    expect(paragraph.attributes('style')).toBeUndefined()

    const spans = contentEl.findAll('span')
    expect(spans).toHaveLength(2)

    const dangerSpan = spans[0]!
    expect(dangerSpan.text()).toBe('请控制并发数量')
    expect(dangerSpan.classes()).toContain('qms-announcement-danger')
    expect(dangerSpan.attributes('style') || '').not.toContain('font-size')
    expect(dangerSpan.attributes('style') || '').not.toContain('color')
    expect(dangerSpan.attributes('style') || '').toContain('font-weight')

    const warningSpan = spans[1]!
    expect(warningSpan.text()).toBe('维护提醒')
    expect(warningSpan.classes()).toContain('qms-announcement-warning')
    expect(warningSpan.attributes('style')).toBeUndefined()

    const fonts = contentEl.findAll('font')
    expect(fonts).toHaveLength(2)
    expect(fonts[0]!.attributes('color')).toBeUndefined()
    expect(fonts[0]!.attributes('size')).toBeUndefined()
    expect(fonts[0]!.classes()).not.toContain('qms-announcement-danger')
    expect(fonts[1]!.attributes('color')).toBeUndefined()
    expect(fonts[1]!.attributes('size')).toBeUndefined()
    expect(fonts[1]!.classes()).toContain('qms-announcement-danger')
  })

  it('常见橙/琥珀色 Hex 与 RGB 归一化为 warning，红系警示色仍归为 danger', async () => {
    const html = [
      '<span style="color: #ffa500;">标准橙</span>',
      '<span style="color: #e6a23c;">Element 琥珀</span>',
      '<span style="color: #ff9900;">亮橙</span>',
      '<span style="color: #f97316;">Tailwind 橙</span>',
      '<span style="color: rgb(255, 165, 0);">RGB 橙</span>',
      '<span style="color: #ff4d4f;">柔红警示</span>',
      '<span style="color: #f56c6c;">Element 红</span>',
    ].join('')

    const wrapper = await mountAnnouncementCard(html)
    const spans = wrapper.get('.content-text').findAll('span')
    expect(spans).toHaveLength(7)

    for (let i = 0; i < 5; i += 1) {
      expect(spans[i]!.classes()).toContain('qms-announcement-warning')
      expect(spans[i]!.classes()).not.toContain('qms-announcement-danger')
    }
    for (let i = 5; i < 7; i += 1) {
      expect(spans[i]!.classes()).toContain('qms-announcement-danger')
      expect(spans[i]!.classes()).not.toContain('qms-announcement-warning')
    }
  })
})
