import { describe, expect, it } from 'vitest'
import { buildStrmExampleUrl, STRM_AUXILIARY_META_DIRS } from '@/utils/strmExampleUtils'

describe('strmExampleUtils', () => {
  it('导出 12 个可补建上传的附属元数据目录', () => {
    expect(STRM_AUXILIARY_META_DIRS).toHaveLength(12)
    expect(STRM_AUXILIARY_META_DIRS).toContain('extrafanart')
    expect(STRM_AUXILIARY_META_DIRS).toContain('behind the scenes')
    expect(STRM_AUXILIARY_META_DIRS).toContain('subs')
  })

  it('按 addPath 规则生成 STRM 示例直连地址并处理空白与尾斜杠', () => {
    expect(buildStrmExampleUrl('', 1)).toBe('')
    expect(buildStrmExampleUrl('   ', 2)).toBe('')
    expect(buildStrmExampleUrl('http://qms.local:12333/', 3)).toBe(
      'http://qms.local:12333/115/url/video.mp4?pickcode=d6tkyd62bmngxx5bg&userid=5323423',
    )
    expect(buildStrmExampleUrl('http://qms.local:12333', 1)).toBe(
      'http://qms.local:12333/115/url/video.mp4?pickcode=d6tkyd62bmngxx5bg&userid=5323423&path=Media%2F电影%2F华语电影%2F让子弹飞%2F让子弹飞.mp4',
    )
    expect(buildStrmExampleUrl('http://qms.local:12333/', 2)).toBe(
      'http://qms.local:12333/115/url/video.mp4?pickcode=d6tkyd62bmngxx5bg&userid=5323423&path=让子弹飞.mp4',
    )
    expect(buildStrmExampleUrl('http://qms.local:12333', -1)).toBe(
      'http://qms.local:12333/115/url/video.mp4?pickcode=d6tkyd62bmngxx5bg&userid=5323423',
    )
  })
})
