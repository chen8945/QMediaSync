import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { DOMWrapper, flushPromises, mount } from '@vue/test-utils'
import { ElMessage } from 'element-plus'
import { defineComponent, h } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory, createRouter } from 'vue-router'
import BrandLogoMark from '@/components/common/BrandLogoMark.vue'
import { useAppearance, useSafeThemeActions } from '@/composables/useAppearance'
import {
  APPEARANCE_STORAGE_KEY,
  CUSTOM_CSS_STORAGE_KEY,
  MAX_CUSTOM_CSS_BYTES,
  USER_CUSTOM_CSS_STYLE_ID,
  ensureCustomCssOrder,
  initAppearance,
  resetAppearanceForTests,
  setAppearanceRoute,
  validateCustomCss,
  type AppearanceConfig,
  type AppearanceStorageAdapter,
} from '@/theme/appearance'
import { BUILTIN_ACCENTS, BUILTIN_THEMES, resolveContrastingInk } from '@/theme/registry'
import { reloadTaskToastPrefs } from '@/utils/taskToastPrefs'
import AppAppearanceSettings from '@/views/settings/tabs/AppAppearanceSettings.vue'

interface MockMediaQueryController {
  setMatches: (next: boolean) => void
}

const installMatchMedia = (initialDark = false): MockMediaQueryController => {
  let matches = initialDark
  const listeners = new Set<(event: MediaQueryListEvent) => void>()

  const mql = {
    get matches() {
      return matches
    },
    media: '(prefers-color-scheme: dark)',
    onchange: null,
    addEventListener: (_type: string, listener: (event: MediaQueryListEvent) => void) => {
      listeners.add(listener)
    },
    removeEventListener: (_type: string, listener: (event: MediaQueryListEvent) => void) => {
      listeners.delete(listener)
    },
    addListener: (listener: (event: MediaQueryListEvent) => void) => {
      listeners.add(listener)
    },
    removeListener: (listener: (event: MediaQueryListEvent) => void) => {
      listeners.delete(listener)
    },
    dispatchEvent: () => true,
  } as unknown as MediaQueryList

  vi.stubGlobal(
    'matchMedia',
    vi.fn(() => mql),
  )

  return {
    setMatches(next: boolean) {
      matches = next
      for (const listener of listeners) {
        listener({ matches: next, media: mql.media } as MediaQueryListEvent)
      }
    },
  }
}

const setLocationUrl = (url: string) => {
  window.history.replaceState(null, '', url)
}

describe('外观与主题引擎 (appearance)', () => {
  beforeEach(() => {
    localStorage.clear()
    setLocationUrl('/')
    resetAppearanceForTests()
    installMatchMedia(false)
  })

  afterEach(() => {
    resetAppearanceForTests()
    localStorage.clear()
    setLocationUrl('/')
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('支持 6 套内置主题、日夜配对记忆、独立强调色及 data-theme/data-accent/colorScheme 同步', () => {
    initAppearance()
    const {
      setTheme,
      setAccent,
      toggleDark,
      resolvedTheme,
      isDark,
      lightThemeId,
      darkThemeId,
      accentPreference,
    } = useAppearance()

    expect(BUILTIN_THEMES.map((item) => item.id)).toEqual([
      'light',
      'dark',
      'starlight',
      'obsidian-emerald',
      'studio-paper',
      'cinema-amber',
    ])
    expect(BUILTIN_ACCENTS.map((item) => item.id)).toEqual([
      'theme',
      'blue',
      'emerald',
      'amber',
      'rose',
      'graphite',
    ])
    expect(document.documentElement.getAttribute('data-theme')).toBe('light')
    expect(document.documentElement.hasAttribute('data-accent')).toBe(false)
    expect(document.documentElement.classList.contains('dark')).toBe(false)
    expect(document.documentElement.style.colorScheme).toBe('light')

    // 分别选中特色浅色与深色后，日夜配对记忆生效
    setTheme('starlight')
    expect(resolvedTheme.value.id).toBe('starlight')
    expect(lightThemeId.value).toBe('starlight')
    expect(isDark.value).toBe(false)

    setTheme('cinema-amber')
    expect(resolvedTheme.value.id).toBe('cinema-amber')
    expect(darkThemeId.value).toBe('cinema-amber')
    expect(isDark.value).toBe(true)
    expect(document.documentElement.getAttribute('data-theme')).toBe('cinema-amber')
    expect(document.documentElement.classList.contains('dark')).toBe(true)

    // toggleDark 在记忆的日夜配对（星光暖瓷 <-> 暗房琥珀）间切换
    toggleDark()
    expect(document.documentElement.getAttribute('data-theme')).toBe('starlight')
    expect(document.documentElement.classList.contains('dark')).toBe(false)

    toggleDark()
    expect(document.documentElement.getAttribute('data-theme')).toBe('cinema-amber')
    expect(document.documentElement.classList.contains('dark')).toBe(true)

    // 独立强调色与跟随主题切换
    setAccent('emerald')
    expect(accentPreference.value).toBe('emerald')
    expect(document.documentElement.getAttribute('data-accent')).toBe('emerald')

    setAccent('theme')
    expect(document.documentElement.hasAttribute('data-accent')).toBe(false)

    const persisted = JSON.parse(localStorage.getItem(APPEARANCE_STORAGE_KEY) || '{}')
    expect(persisted.theme).toBe('cinema-amber')
    expect(persisted.lightTheme).toBe('starlight')
    expect(persisted.darkTheme).toBe('cinema-amber')
    expect(persisted.accent).toBe('theme')
  })

  it('支持 system 跟随系统深浅色并在系统偏好变更时自动切换至记忆的日夜配对主题', () => {
    const media = installMatchMedia(true)
    initAppearance()
    const { setTheme, themePreference, resolvedTheme, isDark } = useAppearance()

    setTheme('studio-paper')
    setTheme('obsidian-emerald')
    setTheme('system')
    expect(themePreference.value).toBe('system')
    expect(resolvedTheme.value.id).toBe('obsidian-emerald')
    expect(isDark.value).toBe(true)
    expect(document.documentElement.getAttribute('data-theme')).toBe('obsidian-emerald')
    expect(document.documentElement.classList.contains('dark')).toBe(true)

    media.setMatches(false)
    expect(resolvedTheme.value.id).toBe('studio-paper')
    expect(isDark.value).toBe(false)
    expect(document.documentElement.getAttribute('data-theme')).toBe('studio-paper')
    expect(document.documentElement.classList.contains('dark')).toBe(false)
  })

  it('全部 6 套内置主题与 6 档强调色组合均满足 WCAG AA 正文、实心按钮、焦点环与勾选图标对比度契约', () => {
    const readVars = (filePath: string, blockSelector?: RegExp): Record<string, string> => {
      const css = readFileSync(resolve(process.cwd(), filePath), 'utf8')
      const source = blockSelector ? (css.match(blockSelector)?.[1] ?? '') : css
      const vars: Record<string, string> = {}
      for (const match of source.matchAll(/(--qms-[a-z0-9-]+)\s*:\s*([^;]+);/gi)) {
        vars[match[1]!] = match[2]!.trim()
      }
      return vars
    }

    const resolveVar = (vars: Record<string, string>, name: string): string => {
      let current = vars[name] ?? ''
      let guard = 0
      while (current.startsWith('var(') && guard < 5) {
        const inner = current.match(/^var\((--[a-z0-9-]+)/i)?.[1]
        if (!inner || !vars[inner]) break
        current = vars[inner]!
        guard += 1
      }
      return current
    }

    const hexToLuminance = (hex: string): number => {
      const clean = hex.trim().replace('#', '')
      const r = parseInt(clean.slice(0, 2), 16) / 255
      const g = parseInt(clean.slice(2, 4), 16) / 255
      const b = parseInt(clean.slice(4, 6), 16) / 255
      const toLinear = (c: number) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
      return 0.2126 * toLinear(r) + 0.7152 * toLinear(g) + 0.0722 * toLinear(b)
    }

    const contrastRatio = (fg: string, bg: string): number => {
      const l1 = hexToLuminance(fg)
      const l2 = hexToLuminance(bg)
      return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05)
    }

    const baseVars = readVars('src/assets/tokens.css', /:root\s*\{([\s\S]*?)\n\}/)
    const accentsCss = readFileSync(resolve(process.cwd(), 'src/assets/themes/accents.css'), 'utf8')

    for (const theme of BUILTIN_THEMES) {
      const themeVars =
        theme.id === 'light'
          ? { ...baseVars }
          : { ...baseVars, ...readVars(`src/assets/themes/${theme.id}.css`) }
      const surface = resolveVar(themeVars, '--qms-bg-surface')
      const canvas = resolveVar(themeVars, '--qms-bg-canvas')
      const elevated = resolveVar(themeVars, '--qms-bg-elevated')

      for (const textToken of [
        '--qms-text-primary',
        '--qms-text-regular',
        '--qms-text-secondary',
      ]) {
        const fg = resolveVar(themeVars, textToken)
        expect(
          contrastRatio(fg, surface),
          `${theme.id} ${textToken} on surface`,
        ).toBeGreaterThanOrEqual(4.5)
        expect(
          contrastRatio(fg, canvas),
          `${theme.id} ${textToken} on canvas`,
        ).toBeGreaterThanOrEqual(4.5)
      }

      for (const accent of BUILTIN_ACCENTS) {
        const merged = { ...themeVars }
        if (accent.id !== 'theme') {
          const schemeRe =
            theme.colorScheme === 'dark'
              ? new RegExp(
                  `html\\[data-accent='${accent.id}'\\]:where\\(\\.dark\\)\\s*\\{([\\s\\S]*?)\\}`,
                )
              : new RegExp(
                  `html\\[data-accent='${accent.id}'\\]:where\\(:not\\(\\.dark\\)\\)\\s*\\{([\\s\\S]*?)\\}`,
                )
          const block = accentsCss.match(schemeRe)?.[1] ?? ''
          for (const match of block.matchAll(/(--qms-[a-z0-9-]+)\s*:\s*([^;]+);/gi)) {
            merged[match[1]!] = match[2]!.trim()
          }
          expect(block, `${theme.id} + ${accent.id} icon-bg`).toContain('--qms-icon-bg:')
          expect(block, `${theme.id} + ${accent.id} logo-q-b`).toContain('--qms-logo-q-b:')
        }

        const brand = resolveVar(merged, '--qms-brand')
        const brandSolid = resolveVar(merged, '--qms-brand-solid')
        const onBrand = resolveVar(merged, '--qms-on-brand')
        expect(
          contrastRatio(brand, surface),
          `${theme.id} + ${accent.id} brand on surface`,
        ).toBeGreaterThanOrEqual(4.5)
        expect(
          contrastRatio(brand, elevated),
          `${theme.id} + ${accent.id} focus ring on elevated`,
        ).toBeGreaterThanOrEqual(3)
        expect(
          contrastRatio(onBrand, brandSolid),
          `${theme.id} + ${accent.id} on-brand on brand-solid`,
        ).toBeGreaterThanOrEqual(4.5)

        const swatchHex =
          accent.id === 'theme'
            ? theme.preview.brand
            : theme.colorScheme === 'dark'
              ? accent.darkColor
              : accent.lightColor
        const checkInk = resolveContrastingInk(swatchHex)
        expect(
          contrastRatio(checkInk, swatchHex),
          `${theme.id} + ${accent.id} check ink on swatch`,
        ).toBeGreaterThanOrEqual(4.5)
      }
    }
  })

  it('支持自定义 AppearanceStorageAdapter 异步加载与保存', async () => {
    const savedConfigs: AppearanceConfig[] = []
    const adapter: AppearanceStorageAdapter = {
      load: async () => ({
        version: 1,
        theme: 'starlight',
        accent: 'amber',
        lightTheme: 'starlight',
        darkTheme: 'cinema-amber',
        customCss: '.qms-card { border-radius: 14px; }',
        customCssEnabled: true,
      }),
      save: async (config) => {
        savedConfigs.push(config)
      },
    }

    initAppearance(adapter)
    await Promise.resolve()
    await Promise.resolve()

    expect(document.documentElement.getAttribute('data-theme')).toBe('starlight')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)?.textContent).toBe(
      '.qms-card { border-radius: 14px; }',
    )

    const { setTheme } = useAppearance()
    setTheme('dark')
    expect(savedConfigs).toHaveLength(1)
    expect(savedConfigs[0]?.theme).toBe('dark')
  })

  it('自定义 CSS 严格通过 textContent 纯文本注入，免疫 HTML/script 逃逸', () => {
    initAppearance()
    const { applyCustomCss } = useAppearance()
    const payload = '.qms-card { color: red; } </style><script>window.__qmsXss = 1</script>'
    const scriptsBefore = document.querySelectorAll('script').length

    const result = applyCustomCss(payload)
    expect(result.ok).toBe(true)

    const styleEl = document.getElementById(USER_CUSTOM_CSS_STYLE_ID)
    expect(styleEl).not.toBeNull()
    expect(styleEl?.textContent).toBe(payload)
    expect(styleEl?.children.length).toBe(0)
    expect(document.querySelectorAll('script').length).toBe(scriptsBefore)
    expect(document.head.lastElementChild).toBe(styleEl)
  })

  it('强制拦截超过 128 KB 的样式与 @import，且对外部 url、大体积 data: 资源和高开销规则输出温和警告', () => {
    initAppearance()
    const { applyCustomCss } = useAppearance()

    expect(MAX_CUSTOM_CSS_BYTES).toBe(131072)
    expect(validateCustomCss('a'.repeat(MAX_CUSTOM_CSS_BYTES)).ok).toBe(true)

    const tooLargeAscii = applyCustomCss('a'.repeat(MAX_CUSTOM_CSS_BYTES + 1))
    expect(tooLargeAscii.ok).toBe(false)
    expect(tooLargeAscii.error).toContain('超出 128 KB 上限')
    expect(tooLargeAscii.error).toContain('当前 128.1 KB')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()

    // 超大体积自动进位展示为 MB 而非上千 KB
    const tooLargeMb = validateCustomCss('a'.repeat(2 * 1024 * 1024))
    expect(tooLargeMb.ok).toBe(false)
    expect(tooLargeMb.error).toContain('2 MB')

    // 多字节 UTF-8 按字节数校验
    const tooLargeUtf8 = validateCustomCss('中'.repeat(44000))
    expect(tooLargeUtf8.ok).toBe(false)

    const blockedImport = applyCustomCss('@IMPORT url("https://evil.example/a.css");')
    expect(blockedImport.ok).toBe(false)
    expect(blockedImport.error).toContain('@import')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()

    const warned = applyCustomCss(`
      .qms-card {
        background-image: url("https://example.com/bg.png");
        backdrop-filter: blur(8px);
      }
      * { transition: all 0.3s; }
    `)
    expect(warned.ok).toBe(true)
    expect(warned.warnings).toHaveLength(3)
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).not.toBeNull()

    // 大体积内联 data: 资源给出温和提示但不拦截
    const dataWarned = validateCustomCss(
      `.bg { background: url("data:image/png;base64,${'A'.repeat(2500)}"); }`,
    )
    expect(dataWarned.ok).toBe(true)
    expect(dataWarned.warnings.some((w) => w.includes('data:'))).toBe(true)
  })

  it('登录页与首次初始化未就绪路由强制物理移除自定义 CSS，离开登录页后恢复', () => {
    initAppearance()
    const { applyCustomCss, setTheme } = useAppearance()

    setTheme('dark')
    applyCustomCss('.qms-shell { display: none !important; }')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).not.toBeNull()

    // 登录页物理隔离：保留内置暗色主题，物理移除自定义样式节点
    setAppearanceRoute('login')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()
    expect(document.documentElement.getAttribute('data-theme')).toBe('dark')

    // 首次初始化未定路由同样隔离
    setAppearanceRoute(null)
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()
    setAppearanceRoute(undefined)
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()

    // 进入业务路由后自动恢复
    setAppearanceRoute('home')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)?.textContent).toBe(
      '.qms-shell { display: none !important; }',
    )
  })

  it('localStorage 访问抛 SecurityError 时静默降级内存态，不阻断启动与主题切换', () => {
    const originalDescriptor = Object.getOwnPropertyDescriptor(window, 'localStorage')
    Object.defineProperty(window, 'localStorage', {
      configurable: true,
      get() {
        throw new DOMException('Blocked', 'SecurityError')
      },
    })

    try {
      expect(() => initAppearance()).not.toThrow()
      const { setTheme, resolvedTheme, isDark } = useAppearance()
      expect(resolvedTheme.value.id).toBe('light')
      expect(document.documentElement.getAttribute('data-theme')).toBe('light')

      expect(() => setTheme('dark')).not.toThrow()
      expect(resolvedTheme.value.id).toBe('dark')
      expect(isDark.value).toBe(true)
      expect(document.documentElement.getAttribute('data-theme')).toBe('dark')
    } finally {
      if (originalDescriptor) {
        Object.defineProperty(window, 'localStorage', originalDescriptor)
      }
    }
  })

  it('直接从 #/login 启动时首次初始化即物理跳过自定义 CSS', () => {
    localStorage.setItem(
      APPEARANCE_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        theme: 'light',
        customCssEnabled: true,
      }),
    )
    localStorage.setItem(CUSTOM_CSS_STORAGE_KEY, '* { display: none !important; }')
    setLocationUrl('/#/login')

    initAppearance()
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()
  })

  it('兼容 window.location.search 格式的 ?safe_theme=1 逃生模式与退出恢复', () => {
    localStorage.setItem(
      APPEARANCE_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        theme: 'dark',
        customCssEnabled: true,
      }),
    )
    localStorage.setItem(CUSTOM_CSS_STORAGE_KEY, '.qms-card { --qms-brand: #5856d6; }')
    setLocationUrl('/?safe_theme=1')

    initAppearance()
    const { safeModeActive, exitSafeMode } = useAppearance()

    expect(safeModeActive.value).toBe(true)
    expect(document.documentElement.getAttribute('data-safe-theme')).toBe('1')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()

    exitSafeMode()
    expect(safeModeActive.value).toBe(false)
    expect(document.documentElement.hasAttribute('data-safe-theme')).toBe(false)
    expect(window.location.search).toBe('')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)?.textContent).toBe(
      '.qms-card { --qms-brand: #5856d6; }',
    )
  })

  it('兼容 Hash 路由格式 /#/settings/appearance?tab=1&safe_theme=1 逃生并支持清空恢复', () => {
    localStorage.setItem(
      APPEARANCE_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        theme: 'cinema-amber',
        customCssEnabled: true,
      }),
    )
    localStorage.setItem(CUSTOM_CSS_STORAGE_KEY, '* { visibility: hidden !important; }')
    setLocationUrl('/#/settings/appearance?tab=1&safe_theme=1')

    initAppearance()
    const { safeModeActive, customCss, customCssEnabled, clearCustomCssAndExitSafeMode } =
      useAppearance()

    expect(safeModeActive.value).toBe(true)
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()

    clearCustomCssAndExitSafeMode()
    expect(safeModeActive.value).toBe(false)
    expect(customCss.value).toBe('')
    expect(customCssEnabled.value).toBe(false)
    expect(window.location.hash).toBe('#/settings/appearance?tab=1')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()

    const saved = JSON.parse(localStorage.getItem(APPEARANCE_STORAGE_KEY) || '{}')
    expect(saved.customCss).toBeUndefined()
    expect(saved.customCssEnabled).toBe(false)
    expect(localStorage.getItem(CUSTOM_CSS_STORAGE_KEY)).toBeNull()
  })

  it('兼容带二级 #fragment 的 Hash URL（?safe_theme=1#jellyfin）并完整保留片段', () => {
    localStorage.setItem(
      APPEARANCE_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        theme: 'dark',
        customCssEnabled: true,
      }),
    )
    localStorage.setItem(CUSTOM_CSS_STORAGE_KEY, 'html[data-theme] { --qms-brand: #5856d6; }')
    setLocationUrl('/#/settings/media-library?safe_theme=1#jellyfin')

    initAppearance()
    const { safeModeActive, exitSafeMode } = useAppearance()
    expect(safeModeActive.value).toBe(true)
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()

    exitSafeMode()
    expect(safeModeActive.value).toBe(false)
    expect(window.location.hash).toBe('#/settings/media-library#jellyfin')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)?.textContent).toBe(
      'html[data-theme] { --qms-brand: #5856d6; }',
    )

    // 同时包含其他 query 参数与 #fragment 时仅移除 safe_theme
    setLocationUrl('/#/settings/media-library?tab=1&safe_theme=true#fnos')
    initAppearance()
    expect(useAppearance().safeModeActive.value).toBe(true)
    useAppearance().exitSafeMode()
    expect(window.location.hash).toBe('#/settings/media-library?tab=1#fnos')
  })

  it('index.html 首绘前内联脚本在受限存储或损坏 JSON 下仍写入默认主题与带 #fragment 的安全模式标记', () => {
    const html = readFileSync(resolve(process.cwd(), 'index.html'), 'utf8')
    const inlineScript = html.match(/<script>([\s\S]*?)<\/script>/)?.[1]
    expect(inlineScript).toBeTruthy()

    const originalLocalStorage = Object.getOwnPropertyDescriptor(window, 'localStorage')
    try {
      // 场景 1：localStorage 抛 SecurityError，且 Hash URL 带二级 #fragment
      Object.defineProperty(window, 'localStorage', {
        configurable: true,
        get() {
          throw new DOMException('Blocked', 'SecurityError')
        },
      })
      setLocationUrl('/#/settings/media-library?safe_theme=1#jellyfin')
      document.documentElement.removeAttribute('data-theme')
      document.documentElement.removeAttribute('data-safe-theme')

      new Function(inlineScript!)()

      expect(document.documentElement.getAttribute('data-theme')).toBe('light')
      expect(document.documentElement.getAttribute('data-safe-theme')).toBe('1')
    } finally {
      if (originalLocalStorage) {
        Object.defineProperty(window, 'localStorage', originalLocalStorage)
      }
    }

    // 场景 2：localStorage 含损坏 JSON 时仍正常设置默认主题与安全模式标记
    localStorage.setItem(APPEARANCE_STORAGE_KEY, '{invalid-json')
    setLocationUrl('/#/settings/media-library?safe_theme=true#fnos')
    document.documentElement.removeAttribute('data-theme')
    document.documentElement.removeAttribute('data-safe-theme')

    new Function(inlineScript!)()

    expect(document.documentElement.getAttribute('data-theme')).toBe('light')
    expect(document.documentElement.getAttribute('data-safe-theme')).toBe('1')

    // 场景 3：正常保存的 system 配对与独立强调色在首绘前同步写入 DOM
    localStorage.setItem(
      APPEARANCE_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        theme: 'system',
        accent: 'amber',
        lightTheme: 'studio-paper',
        darkTheme: 'cinema-amber',
      }),
    )
    setLocationUrl('/')
    installMatchMedia(true)
    document.documentElement.removeAttribute('data-theme')
    document.documentElement.removeAttribute('data-accent')

    new Function(inlineScript!)()

    expect(document.documentElement.getAttribute('data-theme')).toBe('cinema-amber')
    expect(document.documentElement.getAttribute('data-accent')).toBe('amber')
    expect(document.documentElement.classList.contains('dark')).toBe(true)

    // 场景 4：原型链键名（如 toString）不会被首绘脚本误判为有效主题或强调色
    localStorage.setItem(
      APPEARANCE_STORAGE_KEY,
      JSON.stringify({
        version: 1,
        theme: 'toString',
        accent: 'toString',
      }),
    )
    document.documentElement.removeAttribute('data-theme')
    document.documentElement.removeAttribute('data-accent')
    document.documentElement.classList.remove('dark')

    new Function(inlineScript!)()

    expect(document.documentElement.getAttribute('data-theme')).toBe('light')
    expect(document.documentElement.hasAttribute('data-accent')).toBe(false)
    expect(document.documentElement.classList.contains('dark')).toBe(false)
  })

  it('独立开关可在不丢失文本的前提下启停自定义样式', () => {
    initAppearance()
    const { applyCustomCss, setCustomCssEnabled, customCss, customCssEnabled } = useAppearance()

    applyCustomCss('.qms-card { border-radius: 14px; }')
    expect(customCssEnabled.value).toBe(true)
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).not.toBeNull()

    setCustomCssEnabled(false)
    expect(customCssEnabled.value).toBe(false)
    expect(customCss.value).toBe('.qms-card { border-radius: 14px; }')
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()

    setCustomCssEnabled(true)
    expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)?.textContent).toBe(
      '.qms-card { border-radius: 14px; }',
    )
  })

  it('ensureCustomCssOrder 在懒加载样式表追加后将自定义 CSS 重新置底', () => {
    initAppearance()
    const { applyCustomCss } = useAppearance()
    applyCustomCss('.qms-card { border-radius: 14px; }')
    const styleEl = document.getElementById(USER_CUSTOM_CSS_STYLE_ID)
    expect(styleEl).not.toBeNull()

    const lazyLink = document.createElement('link')
    lazyLink.rel = 'stylesheet'
    document.head.appendChild(lazyLink)
    try {
      expect(document.head.lastElementChild).toBe(lazyLink)
      ensureCustomCssOrder()
      expect(document.head.lastElementChild).toBe(styleEl)
    } finally {
      lazyLink.remove()
    }
  })

  it('在 /login 页退出或清空安全模式时一并剥离 redirect 中的 safe_theme 参数并保留其他查询与片段', async () => {
    setLocationUrl('/#/settings/media-library?tab=1&safe_theme=1#jellyfin')
    initAppearance()
    expect(useAppearance().safeModeActive.value).toBe(true)

    let actions!: ReturnType<typeof useSafeThemeActions>
    const LoginStub = defineComponent({
      setup() {
        actions = useSafeThemeActions()
        return () => h('div', 'login')
      },
    })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/login', name: 'login', component: LoginStub },
        {
          path: '/settings/media-library',
          name: 'settings-media',
          component: { template: '<div />' },
        },
      ],
    })
    await router.push({
      name: 'login',
      query: { redirect: '/settings/media-library?tab=1&safe_theme=1#jellyfin' },
    })
    await router.isReady()

    const wrapper = mount(LoginStub, { global: { plugins: [router] } })

    // 仅 redirect 携带 safe_theme（顶层无 safe_theme）时仍应剥离，保留 tab=1 与 #jellyfin
    actions.exitSafeMode()
    await flushPromises()
    expect(actions.safeModeActive.value).toBe(false)
    expect(router.currentRoute.value.query).toEqual({
      redirect: '/settings/media-library?tab=1#jellyfin',
    })

    // 顶层 safe_theme 与 redirect 内 safe_theme 共存时应一并清理
    await router.replace({
      name: 'login',
      query: {
        safe_theme: '1',
        redirect: '/settings/appearance?safe_theme=true',
      },
    })
    actions.clearCustomCssAndExitSafeMode()
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({
      redirect: '/settings/appearance',
    })

    wrapper.unmount()
  })

  it('主配置 JSON 损坏时保留独立自定义 CSS 键，且 CSS 写入配额失败时不撕裂主配置标记', () => {
    localStorage.setItem(APPEARANCE_STORAGE_KEY, '{broken-json')
    localStorage.setItem(CUSTOM_CSS_STORAGE_KEY, '.qms-card { padding: 8px; }')

    initAppearance()
    const { customCss, applyCustomCss } = useAppearance()
    expect(customCss.value).toBe('.qms-card { padding: 8px; }')

    // 模拟写入自定义 CSS 键抛 QuotaExceededError：主配置不应被提前写入 customCssEnabled: true
    localStorage.clear()
    resetAppearanceForTests()
    initAppearance()
    const originalSetItem = localStorage.setItem.bind(localStorage)
    const setItemSpy = vi
      .spyOn(localStorage, 'setItem')
      .mockImplementation((key: string, value: string) => {
        if (key === CUSTOM_CSS_STORAGE_KEY) {
          throw new DOMException('Quota exceeded', 'QuotaExceededError')
        }
        return originalSetItem(key, value)
      })
    try {
      applyCustomCss('.qms-card { color: red; }')
      expect(localStorage.getItem(CUSTOM_CSS_STORAGE_KEY)).toBeNull()
      expect(localStorage.getItem(APPEARANCE_STORAGE_KEY)).toBeNull()
    } finally {
      setItemSpy.mockRestore()
    }
  })

  it('setTheme 仅在传入点击坐标且未开启减弱动效时触发 View Transitions，无坐标或减弱动效直写 DOM', async () => {
    let reduceMotion = false
    const matchMediaMock = vi.fn((query: string) => ({
      matches: query.includes('prefers-reduced-motion') ? reduceMotion : false,
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      addListener: vi.fn(),
      removeListener: vi.fn(),
      dispatchEvent: () => true,
    }))
    vi.stubGlobal('matchMedia', matchMediaMock)

    const skipTransition = vi.fn()
    const startViewTransition = vi.fn((cb: () => void) => {
      cb()
      return {
        ready: Promise.resolve(),
        updateCallbackDone: Promise.resolve(),
        finished: Promise.resolve(),
        skipTransition,
      }
    })
    Object.defineProperty(document, 'startViewTransition', {
      configurable: true,
      writable: true,
      value: startViewTransition,
    })

    const unhandledRejections: unknown[] = []
    const onUnhandledRejection = (reason: unknown) => {
      unhandledRejections.push(reason)
    }
    process.on('unhandledRejection', onUnhandledRejection)

    try {
      initAppearance()
      // 初始化与无坐标切换不触发空 startViewTransition 抓屏
      expect(startViewTransition).not.toHaveBeenCalled()

      const { setTheme } = useAppearance()
      setTheme('dark')
      expect(startViewTransition).not.toHaveBeenCalled()
      expect(document.documentElement.getAttribute('data-theme')).toBe('dark')

      // 传入点击坐标时走 View Transitions，并在抓屏前挂载 qms-theme-switching、结束后释放
      let switchingDuringCallback = false
      startViewTransition.mockImplementationOnce((cb: () => void) => {
        switchingDuringCallback = document.documentElement.classList.contains('qms-theme-switching')
        cb()
        return {
          ready: Promise.resolve(),
          updateCallbackDone: Promise.resolve(),
          finished: Promise.resolve(),
          skipTransition,
        }
      })
      setTheme('starlight', { x: 120, y: 80 })
      expect(startViewTransition).toHaveBeenCalledTimes(1)
      expect(switchingDuringCallback).toBe(true)
      expect(document.documentElement.getAttribute('data-theme')).toBe('starlight')
      await flushPromises()
      expect(document.documentElement.classList.contains('qms-theme-switching')).toBe(false)

      // prefers-reduced-motion: reduce 时跳过 startViewTransition
      reduceMotion = true
      setTheme('dark', { x: 120, y: 80 })
      expect(startViewTransition).toHaveBeenCalledTimes(1)
      expect(document.documentElement.getAttribute('data-theme')).toBe('dark')

      // ready / updateCallbackDone / finished 被浏览器中止拒绝时不产生未处理 Promise 拒绝
      reduceMotion = false
      startViewTransition.mockImplementationOnce((cb: () => void) => {
        cb()
        return {
          ready: Promise.reject(new DOMException('Transition skipped', 'AbortError')),
          updateCallbackDone: Promise.reject(new DOMException('Callback aborted', 'AbortError')),
          finished: Promise.reject(new DOMException('Transition aborted', 'AbortError')),
          skipTransition,
        }
      })
      setTheme('light', { x: 100, y: 100 })
      await flushPromises()
      expect(document.documentElement.getAttribute('data-theme')).toBe('light')
      expect(unhandledRejections).toHaveLength(0)

      // 连续快速触发主题切换或切换强调色时跳过前一次未完成的 ViewTransition 避免竞态，且 setAccent 直接瞬切不占用全屏过渡
      const { setAccent } = useAppearance()
      skipTransition.mockClear()
      setTheme('studio-paper', { x: 80, y: 60 })
      setTheme('obsidian-emerald', { x: 100, y: 100 })
      expect(skipTransition).toHaveBeenCalledTimes(1)
      expect(document.documentElement.getAttribute('data-theme')).toBe('obsidian-emerald')

      const vtCallsBeforeAccent = startViewTransition.mock.calls.length
      setAccent('emerald')
      expect(skipTransition).toHaveBeenCalledTimes(2)
      expect(startViewTransition).toHaveBeenCalledTimes(vtCallsBeforeAccent)
      expect(document.documentElement.getAttribute('data-accent')).toBe('emerald')
      setAccent('amber')
      expect(startViewTransition).toHaveBeenCalledTimes(vtCallsBeforeAccent)
      expect(document.documentElement.getAttribute('data-accent')).toBe('amber')

      // startViewTransition 抛错时安全回退直写 DOM
      startViewTransition.mockImplementationOnce(() => {
        throw new Error('unsupported')
      })
      setTheme('cinema-amber', { x: 100, y: 100 })
      expect(document.documentElement.getAttribute('data-theme')).toBe('cinema-amber')
    } finally {
      process.off('unhandledRejection', onUnhandledRejection)
      delete (document as unknown as Record<string, unknown>).startViewTransition
    }
  })
})

describe('BrandLogoMark 与 AppAppearanceSettings 组件', () => {
  beforeEach(() => {
    localStorage.clear()
    setLocationUrl('/')
    resetAppearanceForTests()
    installMatchMedia(false)
    initAppearance()
  })

  afterEach(() => {
    resetAppearanceForTests()
    localStorage.clear()
    setLocationUrl('/')
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  it('BrandLogoMark 渲染无高斯模糊纯矢量 3B SVG 且多实例渐变 ID 互不冲突', () => {
    const first = mount(BrandLogoMark)
    const second = mount(BrandLogoMark, { props: { size: 52, radius: 13 } })

    expect(first.find('filter').exists()).toBe(false)
    expect(first.attributes('style')).toContain('width: 36px')
    expect(first.attributes('style')).toContain('border-radius: 10px')
    expect(second.attributes('style')).toContain('width: 52px')
    expect(second.attributes('style')).toContain('border-radius: 13px')

    const firstIds = first.findAll('linearGradient').map((node) => node.attributes('id'))
    const secondIds = second.findAll('linearGradient').map((node) => node.attributes('id'))
    expect(firstIds).toHaveLength(2)
    expect(secondIds).toHaveLength(2)
    expect(new Set([...firstIds, ...secondIds]).size).toBe(4)
  })

  it('AppAppearanceSettings 支持选择主题、显式应用自定义 CSS 与拦截非法输入', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/settings/appearance',
          name: 'settings-appearance',
          component: AppAppearanceSettings,
          meta: {
            title: '外观与主题',
            requiresAuth: true,
            page: {
              title: '外观与主题',
              description: '切换界面配色，或按需微调样式',
              icon: 'Setting',
              variant: 'settings',
            },
          },
        },
      ],
    })
    await router.push('/settings/appearance')
    await router.isReady()
    setAppearanceRoute('settings-appearance')

    const wrapper = mount(AppAppearanceSettings, {
      attachTo: document.body,
      global: { plugins: [router] },
    })

    try {
      expect(wrapper.text()).not.toContain('仅保存在当前浏览器')
      expect(wrapper.text()).toContain('启用或暂停已应用的自定义样式，方便随时对比效果')
      expect(wrapper.findAll('[data-theme-option]')).toHaveLength(6)
      expect(wrapper.findAll('[data-accent-option]')).toHaveLength(6)
      expect(wrapper.find('[data-theme-option="light"] .theme-card-check').exists()).toBe(true)
      expect(wrapper.find('[data-theme-option="starlight"] .theme-card-check').exists()).toBe(false)

      await wrapper.get('[data-accent-option="amber"]').trigger('click')
      expect(document.documentElement.getAttribute('data-accent')).toBe('amber')
      await wrapper.get('[data-accent-option="theme"]').trigger('click')
      expect(document.documentElement.hasAttribute('data-accent')).toBe(false)

      // 切换至星光暖瓷：传入点击坐标触发 View Transitions
      const startViewTransition = vi.fn((cb: () => void) => {
        cb()
        return {
          ready: Promise.resolve(),
          updateCallbackDone: Promise.resolve(),
          finished: Promise.resolve(),
        }
      })
      Object.defineProperty(document, 'startViewTransition', {
        configurable: true,
        writable: true,
        value: startViewTransition,
      })
      try {
        await wrapper.get('[data-theme-option="starlight"]').trigger('click', {
          clientX: 180,
          clientY: 220,
        })
        expect(startViewTransition).toHaveBeenCalledTimes(1)
        expect(document.documentElement.getAttribute('data-theme')).toBe('starlight')
        expect(wrapper.find('[data-theme-option="starlight"] .theme-card-check').exists()).toBe(
          true,
        )
      } finally {
        delete (document as unknown as Record<string, unknown>).startViewTransition
      }

      // 初始草稿为空时复制样式按钮禁用，输入草稿后可用并出现未应用更改保护条
      const copyBtn = () =>
        wrapper
          .findAll('button')
          .find((btn) => btn.text().trim() === '复制样式' || btn.text().trim() === '已复制')!
      expect(wrapper.find('.custom-css-actions.qms-action-bar').exists()).toBe(true)
      expect(copyBtn().attributes('disabled')).toBeDefined()
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

      // 输入草稿期间不实时注入（显式应用护栏），且原生编辑器关闭自动大写/纠错/补全
      const textarea = wrapper.get('textarea')
      expect(textarea.attributes('autocapitalize')).toBe('off')
      expect(textarea.attributes('autocorrect')).toBe('off')
      expect(textarea.attributes('autocomplete')).toBe('off')
      const draftSnippet = '.qms-shell { --qms-brand: #5856d6; }'
      await textarea.setValue(draftSnippet)
      expect(wrapper.get('.editor-bytes').text()).toContain(`${draftSnippet.length} B / 128 KB`)
      expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
      expect(copyBtn().attributes('disabled')).toBeUndefined()

      // 一键复制自定义 CSS
      const writeText = vi.fn().mockResolvedValue(undefined)
      Object.defineProperty(navigator, 'clipboard', {
        configurable: true,
        value: { writeText },
      })
      await copyBtn().trigger('click')
      await Promise.resolve()
      expect(writeText).toHaveBeenCalledWith(draftSnippet)

      // 点击「应用样式」后生效并清除脏状态
      const applyBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '应用样式')
      expect(applyBtn).toBeDefined()
      await applyBtn!.trigger('click')
      expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)?.textContent).toBe(draftSnippet)
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

      // 修改草稿后可通过保护条「放弃更改」回滚到已应用样式
      await textarea.setValue('.qms-card { opacity: 0.5; }')
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(true)
      const discardBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '放弃更改')!
      await discardBtn.trigger('click')
      expect((textarea.element as HTMLTextAreaElement).value).toBe(draftSnippet)
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)

      // 尝试提交 @import：拒绝覆盖既有样式并展示错误提示
      await textarea.setValue('@import "https://evil.example/x.css";')
      await applyBtn!.trigger('click')
      expect(wrapper.text()).toContain('@import')
      expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)?.textContent).toBe(draftSnippet)

      // 点击「恢复默认」先弹出就地确认，取消不清空，确认后才清空并移除节点
      const resetBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '恢复默认')
      expect(resetBtn).toBeDefined()
      await resetBtn!.trigger('click')
      await flushPromises()
      const visiblePopovers = () =>
        new DOMWrapper(document.body)
          .findAll('.qms-inline-confirm')
          .filter((popover) => popover.isVisible())
      await vi.waitFor(() => expect(visiblePopovers()).toHaveLength(1))
      expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)?.textContent).toBe(draftSnippet)

      const cancelResetBtn = visiblePopovers()[0]!
        .findAll('button')
        .find((btn) => btn.text().trim() === '取消')!
      await cancelResetBtn.trigger('click')
      await flushPromises()
      expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)?.textContent).toBe(draftSnippet)

      await resetBtn!.trigger('click')
      await flushPromises()
      await vi.waitFor(() => expect(visiblePopovers()).toHaveLength(1))
      const confirmResetBtn = visiblePopovers()[0]!
        .findAll('button')
        .find((btn) => btn.text().trim() === '恢复默认')!
      await confirmResetBtn.trigger('click')
      await flushPromises()
      expect(document.getElementById(USER_CUSTOM_CSS_STYLE_ID)).toBeNull()
      expect(wrapper.find('.qms-dirty-bar').exists()).toBe(false)
    } finally {
      wrapper.unmount()
      document.body.innerHTML = ''
    }
  })

  it('跟随系统外观时卡片徽章显示「跟随系统」，点击固定时轻量提示且校验报错/警告不重复弹 toast', async () => {
    const infoSpy = vi.spyOn(ElMessage, 'info').mockImplementation(() => ({ close: vi.fn() }))
    const errorSpy = vi.spyOn(ElMessage, 'error').mockImplementation(() => ({ close: vi.fn() }))
    const warningSpy = vi.spyOn(ElMessage, 'warning').mockImplementation(() => ({ close: vi.fn() }))
    const successSpy = vi.spyOn(ElMessage, 'success').mockImplementation(() => ({ close: vi.fn() }))

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/settings/appearance',
          name: 'settings-appearance',
          component: AppAppearanceSettings,
        },
      ],
    })
    await router.push('/settings/appearance')
    await router.isReady()
    setAppearanceRoute('settings-appearance')

    const { setTheme } = useAppearance()
    setTheme('system')

    const wrapper = mount(AppAppearanceSettings, {
      global: { plugins: [router] },
    })

    const lightCard = wrapper.get('[data-theme-option="light"]')
    expect(lightCard.text()).toContain('跟随系统')
    expect(lightCard.text()).not.toContain('使用中')

    await lightCard.trigger('click')
    expect(lightCard.text()).toContain('使用中')
    expect(lightCard.text()).not.toContain('跟随系统')
    expect(infoSpy).toHaveBeenCalledWith(expect.stringContaining('已关闭跟随系统'))

    const textarea = wrapper.get('textarea')
    const applyBtn = wrapper.findAll('button').find((btn) => btn.text().trim() === '应用样式')!

    // 校验失败只展示 SettingsFeedbackAlert，不重复弹 ElMessage.error
    await textarea.setValue('@import "https://evil.example/x.css";')
    await applyBtn.trigger('click')
    expect(wrapper.find('.el-alert--error').exists()).toBe(true)
    expect(errorSpy).not.toHaveBeenCalled()

    // 存在性能警告时只展示 SettingsFeedbackAlert，不重复弹 ElMessage.warning
    await textarea.setValue('.qms-card { backdrop-filter: blur(8px); }')
    await applyBtn.trigger('click')
    expect(wrapper.find('.el-alert--warning').exists()).toBe(true)
    expect(warningSpy).not.toHaveBeenCalled()
    expect(successSpy).not.toHaveBeenCalled()

    // 浏览器任务提示三个开关默认均为关闭，且支持就地切换
    const tabTitleSwitch = wrapper.get('[aria-label="标签页显示运行中任务（默认关）"]')
    const failureSwitch = wrapper.get('[aria-label="失败提示（默认关）"]')
    const successSwitch = wrapper.get('[aria-label="成功提示（默认关）"]')
    expect((tabTitleSwitch.element as HTMLInputElement).checked).toBe(false)
    expect((failureSwitch.element as HTMLInputElement).checked).toBe(false)
    expect((successSwitch.element as HTMLInputElement).checked).toBe(false)

    await tabTitleSwitch.trigger('click')
    expect((tabTitleSwitch.element as HTMLInputElement).checked).toBe(true)
    localStorage.clear()
    reloadTaskToastPrefs()
  })
})
