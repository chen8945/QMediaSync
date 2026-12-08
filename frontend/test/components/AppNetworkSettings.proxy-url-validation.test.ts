// @vitest-environment happy-dom
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElMessage } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import AppNetworkSettings from '@/views/settings/tabs/AppNetworkSettings.vue'
import type { NetworkSettings } from '@/api/proxySettings'
import {
  PROXY_CREDENTIALS_MASKED_HINT,
  PROXY_SCHEMES,
  PROXY_SCHEME_HINT,
  PROXY_URL_HELP,
  PROXY_URL_MESSAGES,
  PROXY_URL_PLACEHOLDER,
} from '@/constants/validation'
import { httpKey } from '@/http/client'

const messageError = vi.spyOn(ElMessage, 'error').mockImplementation(() => undefined as never)
enableAutoUnmount(afterEach)

const makeNetworkData = (
  outboundProxyUrl = '',
  credentialsMasked = false,
  githubMirrorUrl = '',
): NetworkSettings => ({
  outbound_proxy_url: outboundProxyUrl,
  http_proxy: outboundProxyUrl,
  credentials_masked: credentialsMasked,
  github_mirror_url: githubMirrorUrl,
  builtin_github_mirror_url: 'https://builtin.example.com',
  active_github_channel: {
    mode: githubMirrorUrl ? 'custom_mirror' : outboundProxyUrl ? 'proxy' : 'direct',
    label: githubMirrorUrl ? '自定义加速镜像' : outboundProxyUrl ? '系统出站代理' : 'GitHub 直连',
    mirror_url: githubMirrorUrl,
    proxy_configured: Boolean(outboundProxyUrl),
  },
})

const createHTTP = (outboundProxyUrl = '', credentialsMasked = false, githubMirrorUrl = '') => {
  const initial = makeNetworkData(outboundProxyUrl, credentialsMasked, githubMirrorUrl)
  return {
    get: vi.fn().mockResolvedValue({
      data: { status: 200, data: initial },
      status: 200,
    }),
    post: vi.fn().mockImplementation(async (url: string, payload: Record<string, unknown>) => {
      if (url.endsWith('/setting/network/test')) {
        return {
          status: 200,
          data: { status: 200, message: '网络连接测试成功', data: {} },
        }
      }
      return {
        status: 200,
        data: {
          status: 200,
          message: '网络设置已更新',
          data: makeNetworkData(
            String(payload.outbound_proxy_url ?? ''),
            Boolean(payload.preserve_proxy_credentials),
            String(payload.github_mirror_url ?? ''),
          ),
        },
      }
    }),
  }
}

const mountNetworkSettings = async (
  outboundProxyUrl = '',
  credentialsMasked = false,
  githubMirrorUrl = '',
) => {
  const http = createHTTP(outboundProxyUrl, credentialsMasked, githubMirrorUrl)
  const wrapper = mount(AppNetworkSettings, {
    attachTo: document.body,
    global: {
      provide: { [httpKey]: http },
      stubs: {
        PageHeader: true,
      },
    },
  })
  await flushPromises()

  const proxyInput = () => wrapper.get('input[aria-label="出站代理地址"]')
  const mirrorInput = () => wrapper.get('input[aria-label="GitHub 加速镜像地址"]')
  const findButton = (label: string) => {
    const button = wrapper.findAll('button').find((candidate) => candidate.text().trim() === label)
    expect(button, `${label} 按钮应存在`).toBeDefined()
    return button!
  }

  const saveProxyUrl = async (raw: string): Promise<string | null> => {
    messageError.mockClear()
    http.post.mockClear()
    await proxyInput().setValue(raw)
    await findButton('保存').trigger('click')
    await flushPromises()

    expect(messageError).not.toHaveBeenCalled()
    if (!wrapper.find('.el-form-item.is-error').exists()) {
      return null
    }
    await vi.waitFor(() => {
      expect(wrapper.find('.el-form-item__error').exists()).toBe(true)
    })
    return wrapper.get('.el-form-item__error').text().trim()
  }

  const saveMirrorUrl = async (raw: string): Promise<string | null> => {
    messageError.mockClear()
    http.post.mockClear()
    await mirrorInput().setValue(raw)
    await findButton('保存').trigger('click')
    await flushPromises()

    expect(messageError).not.toHaveBeenCalled()
    if (!wrapper.find('.el-form-item.is-error').exists()) {
      return null
    }
    await vi.waitFor(() => {
      expect(wrapper.find('.el-form-item__error').exists()).toBe(true)
    })
    return wrapper.get('.el-form-item__error').text().trim()
  }

  return { wrapper, http, proxyInput, mirrorInput, findButton, saveProxyUrl, saveMirrorUrl }
}

beforeEach(() => {
  messageError.mockClear()
})

afterEach(() => {
  document.body.innerHTML = ''
})

describe('AppNetworkSettings 出站代理地址校验', () => {
  it('漏写协议时提示格式问题，而不是误报缺少主机名', async () => {
    const { saveProxyUrl } = await mountNetworkSettings()

    expect(await saveProxyUrl('proxy.example.com:8080')).toBe(PROXY_URL_MESSAGES.format)
    expect(await saveProxyUrl('localhost:1080')).toBe(PROXY_URL_MESSAGES.format)
  })

  it('拒绝含制表符等控制字符的地址，不把它当合法端口放过去', async () => {
    const { saveProxyUrl, http } = await mountNetworkSettings()

    expect(await saveProxyUrl('socks5://127.0.0.1:10\t80')).toBe(PROXY_URL_MESSAGES.whitespace)
    expect(await saveProxyUrl('socks5://127.0.0.1:10 80')).toBe(PROXY_URL_MESSAGES.whitespace)
    expect(http.post).not.toHaveBeenCalled()
  })

  it('端口越界给出端口专属提示，而不是笼统的格式错误', async () => {
    const { saveProxyUrl } = await mountNetworkSettings()

    expect(await saveProxyUrl('socks5://127.0.0.1:99999')).toBe(PROXY_URL_MESSAGES.port)
    expect(await saveProxyUrl('socks5://127.0.0.1:65536')).toBe(PROXY_URL_MESSAGES.port)
    expect(await saveProxyUrl('socks5://127.0.0.1:0')).toBe(PROXY_URL_MESSAGES.port)
    expect(await saveProxyUrl('socks5://127.0.0.1:65535')).toBeNull()
  })

  it('省略主机名的本机代理简写是合法的，与后端一致地放行', async () => {
    const { saveProxyUrl, http } = await mountNetworkSettings()

    expect(await saveProxyUrl('http://:1080')).toBeNull()
    expect(http.post).toHaveBeenCalled()
    expect(await saveProxyUrl('socks5://:7890')).toBeNull()
    expect(await saveProxyUrl('http://:99999')).toBe(PROXY_URL_MESSAGES.port)
  })

  it('只有协议或没有拨号目标的地址按格式错误拒绝', async () => {
    const { saveProxyUrl } = await mountNetworkSettings()

    expect(await saveProxyUrl('socks5://')).toBe(PROXY_URL_MESSAGES.format)
    expect(await saveProxyUrl('socks5://user:pass@')).toBe(PROXY_URL_MESSAGES.format)
  })

  it('白名单内的协议全部放行，白名单外的协议给出协议提示', async () => {
    const { saveProxyUrl } = await mountNetworkSettings()

    for (const scheme of PROXY_SCHEMES) {
      expect(await saveProxyUrl(`${scheme}://127.0.0.1:1080`), `${scheme} 应放行`).toBeNull()
    }
    for (const scheme of ['socks4', 'socks4a', 'ftp']) {
      expect(await saveProxyUrl(`${scheme}://127.0.0.1:1080`)).toBe(PROXY_URL_MESSAGES.scheme)
    }
  })

  it('留空表示清除代理，不做协议校验；测试空代理或空镜像时内联提示', async () => {
    const { wrapper, proxyInput, findButton, saveProxyUrl, http } = await mountNetworkSettings()

    expect(await saveProxyUrl('   ')).toBeNull()
    expect(http.post).toHaveBeenCalled()

    http.post.mockClear()
    await proxyInput().setValue('   ')
    await findButton('测试代理').trigger('click')
    await flushPromises()
    expect(http.post).not.toHaveBeenCalled()
    await vi.waitFor(() =>
      expect(wrapper.get('.el-form-item__error').text().trim()).toBe('请输入代理服务器地址'),
    )

    await findButton('测试镜像').trigger('click')
    await flushPromises()
    expect(http.post).not.toHaveBeenCalled()
    await vi.waitFor(() => expect(wrapper.text()).toContain('请输入 GitHub 更新加速镜像地址'))
  })
})

describe('AppNetworkSettings GitHub 加速镜像地址校验', () => {
  it('放行前缀模式与 {url} 模板模式，拒绝凭据、片段、路径穿越与非法占位符', async () => {
    const { saveMirrorUrl } = await mountNetworkSettings()

    expect(await saveMirrorUrl('https://mirror.example.com')).toBeNull()
    expect(await saveMirrorUrl('https://mirror.example.com/{url}')).toBeNull()
    expect(await saveMirrorUrl('https://mirror.example.com/proxy?target={url}')).toBeNull()
    expect(await saveMirrorUrl('https://user:pass@mirror.example.com')).toContain('用户名或密码')
    expect(await saveMirrorUrl('https://mirror.example.com/#frag')).toContain('片段标识')
    expect(await saveMirrorUrl('https://mirror.example.com/{other}')).toContain('无效的占位符')
    expect(await saveMirrorUrl('https://mirror.example.com/?a=1')).toContain('查询参数')
    expect(await saveMirrorUrl('ftp://mirror.example.com')).toContain('只支持 http 或 https')
  })
})

describe('AppNetworkSettings 脱敏凭据意图', () => {
  const maskedProxy = 'socks5://xxxxx:xxxxx@10.0.0.5:1080'

  it('未编辑脱敏地址时自动请求保留当前凭据', async () => {
    const { findButton, http } = await mountNetworkSettings(maskedProxy, true)

    await findButton('保存').trigger('click')
    await flushPromises()

    expect(http.post).toHaveBeenCalledWith(
      expect.stringContaining('/setting/network'),
      {
        outbound_proxy_url: maskedProxy,
        preserve_proxy_credentials: true,
        github_mirror_url: '',
      },
      expect.any(Object),
    )
  })

  it('编辑后的 xxxxx 按真实凭据提交，而不是自动保留旧凭据', async () => {
    const { wrapper, proxyInput, findButton, http } = await mountNetworkSettings(maskedProxy, true)

    expect(wrapper.text()).toContain(PROXY_CREDENTIALS_MASKED_HINT)
    await proxyInput().setValue('')
    await proxyInput().setValue(maskedProxy)
    expect(wrapper.text()).not.toContain(PROXY_CREDENTIALS_MASKED_HINT)
    await findButton('保存').trigger('click')
    await flushPromises()

    expect(http.post).toHaveBeenCalledWith(
      expect.stringContaining('/setting/network'),
      {
        outbound_proxy_url: maskedProxy,
        preserve_proxy_credentials: false,
        github_mirror_url: '',
      },
      expect.any(Object),
    )
  })

  it('未编辑脱敏地址时测试请求也自动保留当前凭据', async () => {
    const { findButton, http } = await mountNetworkSettings(maskedProxy, true)

    await findButton('测试代理').trigger('click')
    await flushPromises()

    expect(http.post).toHaveBeenCalledWith(
      expect.stringContaining('/setting/network/test'),
      {
        target: 'proxy',
        outbound_proxy_url: maskedProxy,
        preserve_proxy_credentials: true,
      },
      expect.any(Object),
    )
  })
})

describe('代理协议白名单单一来源', () => {
  it('协议提示、表单帮助和占位符都覆盖白名单里的每个协议', () => {
    for (const scheme of PROXY_SCHEMES) {
      expect(PROXY_SCHEME_HINT).toContain(scheme)
      expect(PROXY_URL_HELP).toContain(scheme)
    }
    expect(PROXY_URL_MESSAGES.scheme).toBe(PROXY_SCHEME_HINT)
    expect(PROXY_URL_PLACEHOLDER).toContain(PROXY_SCHEMES[0])
  })

  it('渲染出的占位符和帮助文案来自常量', async () => {
    const { wrapper, proxyInput } = await mountNetworkSettings()

    expect(proxyInput().attributes('placeholder')).toBe(PROXY_URL_PLACEHOLDER)
    expect(wrapper.text()).toContain(PROXY_URL_HELP)
  })
})
