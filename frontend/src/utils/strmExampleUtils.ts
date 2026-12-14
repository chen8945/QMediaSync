// STRM 直连示例 URL 与可补建上传的附属元数据目录列表，供全局 STRM 设置与同步目录表单共用。

export const STRM_AUXILIARY_META_DIRS = [
  'extrafanart',
  'exfanarts',
  'extrafanarts',
  'extras',
  'specials',
  'shorts',
  'scenes',
  'featurettes',
  'behind the scenes',
  'trailers',
  'interviews',
  'subs',
] as const

export function buildStrmExampleUrl(strmBaseUrl: string, addPath: number): string {
  const trimmed = strmBaseUrl.trim()
  if (!trimmed) {
    return ''
  }
  const baseUrl = trimmed.replace(/\/$/, '')
  let example = `${baseUrl}/115/url/video.mp4?pickcode=d6tkyd62bmngxx5bg&userid=5323423`
  if (addPath === 1) {
    example += '&path=Media%2F电影%2F华语电影%2F让子弹飞%2F让子弹飞.mp4'
  } else if (addPath === 2) {
    example += '&path=让子弹飞.mp4'
  }
  return example
}
