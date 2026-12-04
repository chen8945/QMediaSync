// 校验外部跳转或弹窗链接仅允许 http/https 协议，拒绝 javascript:/data: 等危险 URI。
export function parseSafeExternalHttpUrl(rawUrl: string): string | null {
  const trimmed = rawUrl.trim()
  if (!trimmed) return null
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      return null
    }
    return parsed.href
  } catch {
    return null
  }
}
