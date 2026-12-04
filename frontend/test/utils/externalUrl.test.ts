import { describe, expect, it } from 'vitest'
import { parseSafeExternalHttpUrl } from '@/utils/externalUrl'

describe('parseSafeExternalHttpUrl', () => {
  it.each([
    [
      'https://authorize.example/login?state=abc#done',
      'https://authorize.example/login?state=abc#done',
    ],
    ['  http://mirror.example.test/a.zip  ', 'http://mirror.example.test/a.zip'],
    ['HTTPS://EXAMPLE.TEST/OAuth', 'https://example.test/OAuth'],
  ])('放行合法 HTTP/HTTPS 外部地址：%s', (input, expected) => {
    expect(parseSafeExternalHttpUrl(input)).toBe(expected)
  })

  it.each([
    '',
    '   ',
    'javascript:alert(1)',
    '  JAVASCRIPT:alert(1)  ',
    'data:text/html,<script>alert(1)</script>',
    'file:///etc/passwd',
    'ftp://example.test/a.zip',
    '//evil.example.test/payload',
    '/relative/path',
    'not-a-valid-url',
  ])('拒绝空值、相对路径及非 HTTP/HTTPS 协议：%s', (input) => {
    expect(parseSafeExternalHttpUrl(input)).toBeNull()
  })
})
