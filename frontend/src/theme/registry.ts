export type ColorScheme = 'light' | 'dark'

export type LightThemeId = 'light' | 'starlight' | 'studio-paper'
export type DarkThemeId = 'dark' | 'obsidian-emerald' | 'cinema-amber'
export type BuiltinThemeId = LightThemeId | DarkThemeId
export type ThemePreference = 'system' | BuiltinThemeId

export type AccentId = 'blue' | 'emerald' | 'amber' | 'rose' | 'graphite'
export type AccentPreference = 'theme' | AccentId

interface ThemePreviewPalette {
  canvas: string
  surface: string
  border: string
  brand: string
  ink: string
}

export interface ThemeDefinition {
  id: BuiltinThemeId
  label: string
  badge: string
  description: string
  traits: string
  bannerShape: string
  sampleFont: 'sans' | 'serif' | 'mono'
  colorScheme: ColorScheme
  /** [画布, 卡片, 品牌色, 辅色]，供预览色卡与缩略窗使用 */
  swatches: [string, string, string, string]
  preview: ThemePreviewPalette
}

export interface AccentDefinition {
  id: AccentPreference
  label: string
  /** 浅色与深色基底下的代表展示色 */
  lightColor: string
  darkColor: string
}

export const DEFAULT_LIGHT_THEME_ID: LightThemeId = 'light'
export const DEFAULT_DARK_THEME_ID: DarkThemeId = 'dark'
export const DEFAULT_THEME_PREFERENCE: ThemePreference = 'light'
export const DEFAULT_ACCENT_PREFERENCE: AccentPreference = 'theme'

export const BUILTIN_THEMES: readonly ThemeDefinition[] = [
  {
    id: 'light',
    label: '晴空浅色',
    badge: '默认',
    description: '冷白通透配经典苹果蓝，日常清晰耐看',
    traits: '20px 柔角 · 轻蓝柔光 · 无衬线',
    bannerShape: '14px',
    sampleFont: 'sans',
    colorScheme: 'light',
    swatches: ['#f5f5f7', '#ffffff', '#005ec2', '#086c7a'],
    preview: {
      canvas: '#f5f5f7',
      surface: '#ffffff',
      border: 'rgba(0, 0, 0, 0.08)',
      brand: '#005ec2',
      ink: '#1d1d1f',
    },
  },
  {
    id: 'dark',
    label: '午夜深邃',
    badge: '暗黑',
    description: '中性纯炭暗色配亮蓝，夜间查看不刺眼',
    traits: '18px 圆角 · 实心导航 · 顶边亮线',
    bannerShape: '12px',
    sampleFont: 'sans',
    colorScheme: 'dark',
    swatches: ['#0f0f11', '#1c1c1e', '#52a6ff', '#64d2ff'],
    preview: {
      canvas: '#0f0f11',
      surface: '#1c1c1e',
      border: 'rgba(255, 255, 255, 0.1)',
      brand: '#52a6ff',
      ink: '#f5f5f7',
    },
  },
  {
    id: 'starlight',
    label: '星光暖瓷',
    badge: '护眼',
    description: '深暖沙侧栏配暖纸瓷白与松石绿，久看柔和',
    traits: '22px/6px 非对称圆角 · 衬线大字 · 宣纸纹',
    bannerShape: '16px 4px',
    sampleFont: 'serif',
    colorScheme: 'light',
    swatches: ['#f4efe6', '#fcfaf5', '#0f685c', '#d9822b'],
    preview: {
      canvas: '#f4efe6',
      surface: '#fcfaf5',
      border: 'rgba(62, 50, 34, 0.14)',
      brand: '#0f685c',
      ink: '#1e1a15',
    },
  },
  {
    id: 'obsidian-emerald',
    label: '墨玉森绿',
    badge: '深绿',
    description: '深林墨玉底配清透翡翠绿，层次分明不发蓝',
    traits: '10px 精密角 · 工程网格底 · 等宽仪表数字',
    bannerShape: '8px',
    sampleFont: 'mono',
    colorScheme: 'dark',
    swatches: ['#0a110f', '#14211d', '#34d399', '#2dd4bf'],
    preview: {
      canvas: '#0a110f',
      surface: '#14211d',
      border: 'rgba(167, 243, 208, 0.16)',
      brand: '#34d399',
      ink: '#eef7f3',
    },
  },
  {
    id: 'studio-paper',
    label: '素笺石墨',
    badge: '极简',
    description: '无色偏纸灰底配深石墨单色，专注数据与日志',
    traits: '4px 瑞士直角 · 1.5px 细黑框 · 零阴影',
    bannerShape: '3px',
    sampleFont: 'sans',
    colorScheme: 'light',
    swatches: ['#f3f2f0', '#ffffff', '#27272a', '#0f685c'],
    preview: {
      canvas: '#f3f2f0',
      surface: '#ffffff',
      border: 'rgba(24, 24, 27, 0.14)',
      brand: '#27272a',
      ink: '#18181b',
    },
  },
  {
    id: 'cinema-amber',
    label: '暗房琥珀',
    badge: '影院',
    description: '深焙暖炭底配琥珀金与暖灰浮层，契合影音暗房',
    traits: '12px 切角 · 暖金细框 · 标题衬线/指标等宽',
    bannerShape: '8px',
    sampleFont: 'mono',
    colorScheme: 'dark',
    swatches: ['#0e0c0a', '#1c1714', '#f0a83e', '#d97706'],
    preview: {
      canvas: '#0e0c0a',
      surface: '#1c1714',
      border: 'rgba(255, 226, 189, 0.15)',
      brand: '#f0a83e',
      ink: '#f6f1ea',
    },
  },
] as const

export const BUILTIN_ACCENTS: readonly AccentDefinition[] = [
  {
    id: 'theme',
    label: '跟随主题',
    lightColor: 'transparent',
    darkColor: 'transparent',
  },
  {
    id: 'blue',
    label: '海湾蓝',
    lightColor: '#005ec2',
    darkColor: '#52a6ff',
  },
  {
    id: 'emerald',
    label: '翡翠绿',
    lightColor: '#136f47',
    darkColor: '#34d399',
  },
  {
    id: 'amber',
    label: '琥珀金',
    lightColor: '#9a5200',
    darkColor: '#f0a83e',
  },
  {
    id: 'rose',
    label: '绛玫红',
    lightColor: '#a62655',
    darkColor: '#f472b6',
  },
  {
    id: 'graphite',
    label: '石墨单色',
    lightColor: '#27272a',
    darkColor: '#e4e4e7',
  },
] as const

const THEME_MAP = new Map<string, ThemeDefinition>(BUILTIN_THEMES.map((theme) => [theme.id, theme]))
const ACCENT_MAP = new Map<string, AccentDefinition>(
  BUILTIN_ACCENTS.map((accent) => [accent.id, accent]),
)

export function isBuiltinThemeId(value: unknown): value is BuiltinThemeId {
  return typeof value === 'string' && THEME_MAP.has(value)
}

export function isLightThemeId(value: unknown): value is LightThemeId {
  return isBuiltinThemeId(value) && THEME_MAP.get(value)?.colorScheme === 'light'
}

export function isDarkThemeId(value: unknown): value is DarkThemeId {
  return isBuiltinThemeId(value) && THEME_MAP.get(value)?.colorScheme === 'dark'
}

export function isValidThemePreference(value: unknown): value is ThemePreference {
  return value === 'system' || isBuiltinThemeId(value)
}

export function isValidAccentPreference(value: unknown): value is AccentPreference {
  return typeof value === 'string' && ACCENT_MAP.has(value)
}

export function getThemeDefinition(id: BuiltinThemeId): ThemeDefinition {
  return THEME_MAP.get(id) ?? THEME_MAP.get(DEFAULT_LIGHT_THEME_ID)!
}

export function getAccentDefinition(id: AccentPreference): AccentDefinition {
  return ACCENT_MAP.get(id) ?? ACCENT_MAP.get(DEFAULT_ACCENT_PREFERENCE)!
}

export function resolveThemeDefinition(
  preference: ThemePreference,
  prefersDark: boolean,
  lightTheme: LightThemeId = DEFAULT_LIGHT_THEME_ID,
  darkTheme: DarkThemeId = DEFAULT_DARK_THEME_ID,
): ThemeDefinition {
  if (preference === 'system') {
    const targetId = prefersDark ? darkTheme : lightTheme
    return THEME_MAP.get(targetId) ?? THEME_MAP.get(DEFAULT_LIGHT_THEME_ID)!
  }
  return THEME_MAP.get(preference) ?? THEME_MAP.get(DEFAULT_LIGHT_THEME_ID)!
}

export function resolvePreviewBrandColor(theme: ThemeDefinition, accent: AccentPreference): string {
  if (accent === 'theme') {
    return theme.preview.brand
  }
  const def = getAccentDefinition(accent)
  return theme.colorScheme === 'dark' ? def.darkColor : def.lightColor
}

/** 按色块相对亮度返回高对比前景色（>= 4.5:1），用于强调色圆点勾选图标。 */
export function resolveContrastingInk(hexColor: string): '#111113' | '#ffffff' {
  const clean = hexColor.trim().replace('#', '')
  if (!/^[0-9a-f]{6}$/i.test(clean)) return '#ffffff'
  const toLinear = (c: number) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
  const r = toLinear(parseInt(clean.slice(0, 2), 16) / 255)
  const g = toLinear(parseInt(clean.slice(2, 4), 16) / 255)
  const b = toLinear(parseInt(clean.slice(4, 6), 16) / 255)
  const luminance = 0.2126 * r + 0.7152 * g + 0.0722 * b
  const contrastWithWhite = 1.05 / (luminance + 0.05)
  const contrastWithDark = (luminance + 0.05) / 0.054
  return contrastWithDark > contrastWithWhite ? '#111113' : '#ffffff'
}
