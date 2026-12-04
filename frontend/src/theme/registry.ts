export type ColorScheme = 'light' | 'dark'

export type BuiltinThemeId = 'light' | 'dark' | 'starlight' | 'midnight-titanium'

export interface ThemePreviewPalette {
  canvas: string
  sidebar: string
  surface: string
  brand: string
  ink: string
}

export interface ThemeDefinition {
  id: BuiltinThemeId
  label: string
  badge: string
  description: string
  colorScheme: ColorScheme
  /** [画布, 卡片, 品牌色]，供预览色卡与缩略窗使用 */
  swatches: [string, string, string]
  preview: ThemePreviewPalette
}

export type ThemePreference = 'system' | BuiltinThemeId

export const DEFAULT_LIGHT_THEME_ID: BuiltinThemeId = 'light'
export const DEFAULT_DARK_THEME_ID: BuiltinThemeId = 'dark'
export const DEFAULT_THEME_PREFERENCE: ThemePreference = 'light'

export const BUILTIN_THEMES: readonly ThemeDefinition[] = [
  {
    id: 'light',
    label: '晴空浅色',
    badge: '默认',
    description: '明亮通透，适合日常与白天使用',
    colorScheme: 'light',
    swatches: ['#f5f5f7', '#ffffff', '#007aff'],
    preview: {
      canvas: '#f5f5f7',
      sidebar: '#efeff4',
      surface: '#ffffff',
      brand: '#007aff',
      ink: '#1d1d1f',
    },
  },
  {
    id: 'dark',
    label: '午夜深邃',
    badge: '暗黑',
    description: '深炭暗色，夜间查看不刺眼',
    colorScheme: 'dark',
    swatches: ['#0f0f11', '#1c1c1e', '#0a84ff'],
    preview: {
      canvas: '#0f0f11',
      sidebar: '#161618',
      surface: '#1c1c1e',
      brand: '#0a84ff',
      ink: '#f5f5f7',
    },
  },
  {
    id: 'starlight',
    label: '星光暖瓷',
    badge: '护眼',
    description: '柔和暖白配松石绿，长时间阅读更舒适',
    colorScheme: 'light',
    swatches: ['#f5f3ee', '#fdfcfa', '#147a6c'],
    preview: {
      canvas: '#f5f3ee',
      sidebar: '#edeae2',
      surface: '#fdfcfa',
      brand: '#147a6c',
      ink: '#1f1c18',
    },
  },
  {
    id: 'midnight-titanium',
    label: '钛蓝深海',
    badge: '暗蓝',
    description: '深海蓝黑配清亮天蓝，质感沉稳',
    colorScheme: 'dark',
    swatches: ['#0b111b', '#151f2f', '#38bdf8'],
    preview: {
      canvas: '#0b111b',
      sidebar: '#101724',
      surface: '#151f2f',
      brand: '#38bdf8',
      ink: '#f1f5f9',
    },
  },
] as const

const THEME_MAP = new Map<string, ThemeDefinition>(BUILTIN_THEMES.map((theme) => [theme.id, theme]))

export function isBuiltinThemeId(value: unknown): value is BuiltinThemeId {
  return typeof value === 'string' && THEME_MAP.has(value)
}

export function isValidThemePreference(value: unknown): value is ThemePreference {
  return value === 'system' || isBuiltinThemeId(value)
}

export function getThemeDefinition(id: string | null | undefined): ThemeDefinition | undefined {
  if (!id) return undefined
  return THEME_MAP.get(id)
}

export function resolveThemeDefinition(
  preference: ThemePreference,
  prefersDark: boolean,
): ThemeDefinition {
  if (preference === 'system') {
    const targetId = prefersDark ? DEFAULT_DARK_THEME_ID : DEFAULT_LIGHT_THEME_ID
    return THEME_MAP.get(targetId)!
  }
  return THEME_MAP.get(preference) ?? THEME_MAP.get(DEFAULT_LIGHT_THEME_ID)!
}
