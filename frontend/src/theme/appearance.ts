import { computed, ref } from 'vue'
import { formatFileSize } from '@/utils/fileSizeUtils'
import {
  BUILTIN_ACCENTS,
  BUILTIN_THEMES,
  DEFAULT_ACCENT_PREFERENCE,
  DEFAULT_DARK_THEME_ID,
  DEFAULT_LIGHT_THEME_ID,
  DEFAULT_THEME_PREFERENCE,
  getThemeDefinition,
  isBuiltinThemeId,
  isDarkThemeId,
  isLightThemeId,
  isValidAccentPreference,
  isValidThemePreference,
  resolveThemeDefinition,
  type AccentPreference,
  type DarkThemeId,
  type LightThemeId,
  type ThemeDefinition,
  type ThemePreference,
} from './registry'

export const APPEARANCE_STORAGE_KEY = 'qms:appearance:v1'
export const CUSTOM_CSS_STORAGE_KEY = 'qms:appearance:custom-css:v1'
export const USER_CUSTOM_CSS_STYLE_ID = 'qms-user-custom-css'
export const MAX_CUSTOM_CSS_BYTES = 131072

export interface AppearanceConfig {
  version: 1
  theme: ThemePreference
  accent: AccentPreference
  lightTheme: LightThemeId
  darkTheme: DarkThemeId
  customCss: string
  customCssEnabled: boolean
}

export interface AppearanceStorageAdapter {
  load(): Promise<AppearanceConfig | null> | AppearanceConfig | null
  save(config: AppearanceConfig): Promise<void> | void
}

export interface CustomCssValidationResult {
  ok: boolean
  bytes: number
  error: string | null
  warnings: string[]
}

export interface ApplyCustomCssOptions {
  enable?: boolean
}

const ISOLATED_ROUTE_NAMES = new Set(['login', 'setup', 'init'])
const IMPORT_RULE_RE = /@import\b/i
const EXTERNAL_URL_RE = /url\(\s*['"]?\s*(?:https?:)?\/\//i
const LARGE_DATA_URI_RE = /url\(\s*['"]?\s*data:[^)'"]{2048}/i
const BACKDROP_FILTER_RE = /\bbackdrop-filter\s*:/i
const WILDCARD_TRANSITION_RE = /\*\s*\{[^}]*\btransition(?:-property|-duration)?\s*:/i

const createDefaultConfig = (): AppearanceConfig => ({
  version: 1,
  theme: DEFAULT_THEME_PREFERENCE,
  accent: DEFAULT_ACCENT_PREFERENCE,
  lightTheme: DEFAULT_LIGHT_THEME_ID,
  darkTheme: DEFAULT_DARK_THEME_ID,
  customCss: '',
  customCssEnabled: false,
})

const sharedTextEncoder = typeof TextEncoder !== 'undefined' ? new TextEncoder() : null

export const getCustomCssByteLength = (value: string): number => {
  if (sharedTextEncoder) {
    return sharedTextEncoder.encode(value).byteLength
  }
  return value.length
}

/** 格式化自定义 CSS 字节大小；超出 128 KB 上限时对 KB 档位向上进位，避免出现「超出 128 KB（当前 128 KB）」。 */
export const formatCustomCssByteSize = (bytes: number): string => {
  if (bytes > MAX_CUSTOM_CSS_BYTES && bytes < 1024 * 1024) {
    const kb = Math.ceil((bytes / 1024) * 10) / 10
    return kb >= 1024 ? '1 MB' : `${kb} KB`
  }
  return formatFileSize(bytes, { decimals: 1 })
}

const isPromiseLike = <T>(value: unknown): value is PromiseLike<T> =>
  typeof value === 'object' &&
  value !== null &&
  'then' in value &&
  typeof (value as PromiseLike<T>).then === 'function'

const sanitizeConfig = (raw: unknown): AppearanceConfig => {
  if (typeof raw !== 'object' || raw === null) {
    return createDefaultConfig()
  }
  const record = raw as Record<string, unknown>
  const theme = isValidThemePreference(record.theme) ? record.theme : DEFAULT_THEME_PREFERENCE
  const accent = isValidAccentPreference(record.accent) ? record.accent : DEFAULT_ACCENT_PREFERENCE
  let lightTheme: LightThemeId = isLightThemeId(record.lightTheme)
    ? record.lightTheme
    : DEFAULT_LIGHT_THEME_ID
  let darkTheme: DarkThemeId = isDarkThemeId(record.darkTheme)
    ? record.darkTheme
    : DEFAULT_DARK_THEME_ID
  if (isLightThemeId(theme)) {
    lightTheme = theme
  } else if (isDarkThemeId(theme)) {
    darkTheme = theme
  }
  return {
    version: 1,
    theme,
    accent,
    lightTheme,
    darkTheme,
    customCss: typeof record.customCss === 'string' ? record.customCss : '',
    customCssEnabled: Boolean(record.customCssEnabled),
  }
}

const safeGetLocalStorage = (): Storage | null => {
  if (typeof window === 'undefined') return null
  try {
    return window.localStorage ?? null
  } catch {
    return null
  }
}

const localStorageAppearanceAdapter: AppearanceStorageAdapter = {
  load(): AppearanceConfig | null {
    const storage = safeGetLocalStorage()
    if (!storage) return null
    let raw: string | null = null
    let rawCss: string | null = null
    try {
      raw = storage.getItem(APPEARANCE_STORAGE_KEY)
      rawCss = storage.getItem(CUSTOM_CSS_STORAGE_KEY)
    } catch {
      return null
    }
    if (!raw && rawCss === null) return null
    let parsed: Record<string, unknown> = {}
    if (raw) {
      try {
        const candidate = JSON.parse(raw) as unknown
        if (typeof candidate === 'object' && candidate !== null) {
          parsed = candidate as Record<string, unknown>
        }
      } catch {
        // 主配置 JSON 损坏时保留独立 CSS 键，其余偏好回退默认。
      }
    }
    return sanitizeConfig({
      ...parsed,
      customCss: rawCss ?? '',
    })
  },
  save(config: AppearanceConfig): void {
    const storage = safeGetLocalStorage()
    if (!storage) return
    try {
      if (config.customCss.length > 0) {
        storage.setItem(CUSTOM_CSS_STORAGE_KEY, config.customCss)
      } else {
        storage.removeItem(CUSTOM_CSS_STORAGE_KEY)
      }
      storage.setItem(
        APPEARANCE_STORAGE_KEY,
        JSON.stringify({
          version: 1,
          theme: config.theme,
          accent: config.accent,
          lightTheme: config.lightTheme,
          darkTheme: config.darkTheme,
          customCssEnabled: config.customCssEnabled,
        }),
      )
    } catch {
      // 隐私模式或存储配额已满时降级为仅内存态，不阻断交互。
    }
  },
}

const isSafeThemeFlag = (value: string | null): boolean => value === '1' || value === 'true'

const splitHashQuery = (
  hash: string,
): { hashPath: string; queryPart: string; fragmentPart: string } | null => {
  const queryIndex = hash.indexOf('?')
  if (queryIndex < 0) return null
  const hashPath = hash.slice(0, queryIndex)
  const afterQuery = hash.slice(queryIndex + 1)
  const fragmentIndex = afterQuery.indexOf('#')
  if (fragmentIndex < 0) {
    return { hashPath, queryPart: afterQuery, fragmentPart: '' }
  }
  return {
    hashPath,
    queryPart: afterQuery.slice(0, fragmentIndex),
    fragmentPart: afterQuery.slice(fragmentIndex),
  }
}

function hasSafeThemeParam(
  search: string = typeof window !== 'undefined' ? window.location.search : '',
  hash: string = typeof window !== 'undefined' ? window.location.hash : '',
): boolean {
  if (search) {
    const searchParams = new URLSearchParams(search.startsWith('?') ? search.slice(1) : search)
    if (isSafeThemeFlag(searchParams.get('safe_theme'))) {
      return true
    }
  }
  if (hash) {
    const parsedHash = splitHashQuery(hash)
    if (parsedHash) {
      const hashParams = new URLSearchParams(parsedHash.queryPart)
      if (isSafeThemeFlag(hashParams.get('safe_theme'))) {
        return true
      }
    }
  }
  return false
}

const isLoginLocation = (): boolean => {
  if (typeof window === 'undefined') return false
  const hashPath = (window.location.hash || '').replace(/^#/, '').split('?')[0] ?? ''
  if (hashPath === '/login' || hashPath.startsWith('/login/')) {
    return true
  }
  const pathname = window.location.pathname || ''
  return pathname === '/login' || pathname.startsWith('/login/')
}

const stripSafeThemeFromUrl = (): void => {
  if (typeof window === 'undefined' || !window.history?.replaceState) return
  try {
    const { pathname, search, hash } = window.location
    let nextSearch = search
    if (search) {
      const searchParams = new URLSearchParams(search.startsWith('?') ? search.slice(1) : search)
      if (searchParams.has('safe_theme')) {
        searchParams.delete('safe_theme')
        const serialized = searchParams.toString()
        nextSearch = serialized ? `?${serialized}` : ''
      }
    }

    let nextHash = hash
    if (hash) {
      const parsedHash = splitHashQuery(hash)
      if (parsedHash) {
        const hashParams = new URLSearchParams(parsedHash.queryPart)
        if (hashParams.has('safe_theme')) {
          hashParams.delete('safe_theme')
          const serialized = hashParams.toString()
          nextHash = serialized
            ? `${parsedHash.hashPath}?${serialized}${parsedHash.fragmentPart}`
            : `${parsedHash.hashPath}${parsedHash.fragmentPart}`
        }
      }
    }

    if (nextSearch !== search || nextHash !== hash) {
      window.history.replaceState(window.history.state, '', `${pathname}${nextSearch}${nextHash}`)
    }
  } catch {
    // 忽略不可修改历史记录的受限环境。
  }
}

export function validateCustomCss(css: string): CustomCssValidationResult {
  const bytes = getCustomCssByteLength(css)
  if (bytes > MAX_CUSTOM_CSS_BYTES) {
    return {
      ok: false,
      bytes,
      error: `自定义样式体积超出 ${formatFileSize(MAX_CUSTOM_CSS_BYTES, { decimals: 0 })} 上限（当前 ${formatCustomCssByteSize(bytes)}），请精简后再应用`,
      warnings: [],
    }
  }

  if (IMPORT_RULE_RE.test(css)) {
    return {
      ok: false,
      bytes,
      error: '为避免阻塞加载或触发外部请求，自定义样式不允许使用 @import',
      warnings: [],
    }
  }

  const warnings: string[] = []
  if (EXTERNAL_URL_RE.test(css)) {
    warnings.push('检测到外部链接 url()，内网环境下可能加载缓慢或产生外联请求')
  }
  if (LARGE_DATA_URI_RE.test(css)) {
    warnings.push('检测到大体积内联 data: 资源，可能增加页面样式解析与本地存储开销')
  }
  if (BACKDROP_FILTER_RE.test(css)) {
    warnings.push('检测到 backdrop-filter，在低配设备或核显上可能导致滚动掉帧')
  }
  if (WILDCARD_TRANSITION_RE.test(css)) {
    warnings.push('检测到通配符 transition 规则，可能增加页面重绘开销')
  }

  return {
    ok: true,
    bytes,
    error: null,
    warnings,
  }
}

const themePreference = ref<ThemePreference>(DEFAULT_THEME_PREFERENCE)
const accentPreference = ref<AccentPreference>(DEFAULT_ACCENT_PREFERENCE)
const lightThemeId = ref<LightThemeId>(DEFAULT_LIGHT_THEME_ID)
const darkThemeId = ref<DarkThemeId>(DEFAULT_DARK_THEME_ID)
const systemPrefersDark = ref(false)
const customCss = ref('')
const customCssEnabled = ref(false)
const safeModeActive = ref(false)
const routeIsolated = ref(false)

const resolvedTheme = computed<ThemeDefinition>(() =>
  resolveThemeDefinition(
    themePreference.value,
    systemPrefersDark.value,
    lightThemeId.value,
    darkThemeId.value,
  ),
)
const isDark = computed(() => resolvedTheme.value.colorScheme === 'dark')
const preferredLightTheme = computed<ThemeDefinition>(() => getThemeDefinition(lightThemeId.value))
const preferredDarkTheme = computed<ThemeDefinition>(() => getThemeDefinition(darkThemeId.value))

let storageAdapter: AppearanceStorageAdapter = localStorageAppearanceAdapter
let mediaQueryList: MediaQueryList | null = null
let mediaQueryListener: ((event: MediaQueryListEvent) => void) | null = null
let hashChangeListener: (() => void) | null = null
let themeSwitchRafId: number | null = null
let activeViewTransition: { skipTransition?: () => void } | null = null
let viewTransitionEpoch = 0
let initEpoch = 0

const cancelPendingThemeSwitchFrame = (): void => {
  if (themeSwitchRafId !== null && typeof cancelAnimationFrame === 'function') {
    cancelAnimationFrame(themeSwitchRafId)
  }
  themeSwitchRafId = null
  if (typeof document !== 'undefined') {
    document.documentElement.classList.remove('qms-theme-switching')
  }
}

const cancelActiveViewTransition = (): void => {
  viewTransitionEpoch += 1
  if (activeViewTransition) {
    try {
      activeViewTransition.skipTransition?.()
    } catch {
      // 忽略已结束或不可跳过的 ViewTransition。
    }
    activeViewTransition = null
  }
  if (typeof document !== 'undefined') {
    document.documentElement.classList.remove('qms-theme-switching')
  }
}

const getCurrentConfig = (): AppearanceConfig => ({
  version: 1,
  theme: themePreference.value,
  accent: accentPreference.value,
  lightTheme: lightThemeId.value,
  darkTheme: darkThemeId.value,
  customCss: customCss.value,
  customCssEnabled: customCssEnabled.value,
})

const persistConfig = (): void => {
  try {
    const result = storageAdapter.save(getCurrentConfig())
    if (isPromiseLike(result)) {
      void Promise.resolve(result).catch(() => undefined)
    }
  } catch {
    // 存储异常不影响内存与界面渲染。
  }
}

const applyThemeToDom = (): void => {
  if (typeof document === 'undefined') return
  const root = document.documentElement
  const current = resolvedTheme.value
  root.setAttribute('data-theme', current.id)
  if (accentPreference.value === 'theme') {
    root.removeAttribute('data-accent')
  } else {
    root.setAttribute('data-accent', accentPreference.value)
  }
  root.classList.toggle('dark', current.colorScheme === 'dark')
  root.style.colorScheme = current.colorScheme
  const metaThemeColor = document.querySelector('meta[name="theme-color"]')
  if (metaThemeColor) {
    metaThemeColor.setAttribute('content', current.preview.canvas)
  }
}

const removeCustomCssStyleEl = (): void => {
  if (typeof document === 'undefined') return
  const existing = document.getElementById(USER_CUSTOM_CSS_STYLE_ID)
  if (!existing) return
  existing.textContent = ''
  existing.remove()
}

const syncCustomCssToDom = (): void => {
  if (typeof document === 'undefined') return
  const root = document.documentElement
  if (safeModeActive.value) {
    root.setAttribute('data-safe-theme', '1')
  } else {
    root.removeAttribute('data-safe-theme')
  }
  const css = customCss.value
  const shouldApply =
    !safeModeActive.value &&
    !routeIsolated.value &&
    customCssEnabled.value &&
    css.trim().length > 0 &&
    validateCustomCss(css).ok

  if (!shouldApply) {
    removeCustomCssStyleEl()
    return
  }

  const existing = document.getElementById(USER_CUSTOM_CSS_STYLE_ID)
  const styleEl = existing instanceof HTMLStyleElement ? existing : document.createElement('style')
  styleEl.id = USER_CUSTOM_CSS_STYLE_ID
  // 护栏 1：严格使用 textContent 纯文本注入，免疫 HTML/script 逃逸。
  styleEl.textContent = css
  if (document.head && document.head.lastElementChild !== styleEl) {
    document.head.appendChild(styleEl)
  }
}

const syncDom = (): void => {
  applyThemeToDom()
  syncCustomCssToDom()
}

const detachListeners = (): void => {
  if (mediaQueryList && mediaQueryListener) {
    if (typeof mediaQueryList.removeEventListener === 'function') {
      mediaQueryList.removeEventListener('change', mediaQueryListener)
    } else if (typeof mediaQueryList.removeListener === 'function') {
      mediaQueryList.removeListener(mediaQueryListener)
    }
  }
  mediaQueryList = null
  mediaQueryListener = null

  if (typeof window !== 'undefined' && hashChangeListener) {
    window.removeEventListener('hashchange', hashChangeListener)
  }
  hashChangeListener = null
}

const applyHydratedConfig = (config: AppearanceConfig | null): void => {
  const normalized = sanitizeConfig(config)
  themePreference.value = normalized.theme
  accentPreference.value = normalized.accent
  lightThemeId.value = normalized.lightTheme
  darkThemeId.value = normalized.darkTheme
  customCss.value = normalized.customCss
  customCssEnabled.value = normalized.customCssEnabled
  syncDom()
}

export function initAppearance(adapter?: AppearanceStorageAdapter): void {
  detachListeners()
  cancelPendingThemeSwitchFrame()
  cancelActiveViewTransition()
  initEpoch += 1
  const currentEpoch = initEpoch
  storageAdapter = adapter ?? localStorageAppearanceAdapter

  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    mediaQueryList = window.matchMedia('(prefers-color-scheme: dark)')
    systemPrefersDark.value = Boolean(mediaQueryList.matches)
    mediaQueryListener = (event: MediaQueryListEvent) => {
      systemPrefersDark.value = Boolean(event.matches)
      if (themePreference.value === 'system') {
        applyThemeInstantWithoutFlicker()
      }
    }
    if (typeof mediaQueryList.addEventListener === 'function') {
      mediaQueryList.addEventListener('change', mediaQueryListener)
    } else if (typeof mediaQueryList.addListener === 'function') {
      mediaQueryList.addListener(mediaQueryListener)
    }
  } else {
    systemPrefersDark.value = false
  }

  safeModeActive.value = hasSafeThemeParam()
  routeIsolated.value = isLoginLocation()

  if (typeof window !== 'undefined') {
    hashChangeListener = () => {
      if (hasSafeThemeParam() && !safeModeActive.value) {
        safeModeActive.value = true
        syncCustomCssToDom()
      }
    }
    window.addEventListener('hashchange', hashChangeListener)
  }

  let loaded: AppearanceConfig | null | Promise<AppearanceConfig | null>
  try {
    loaded = storageAdapter.load()
  } catch {
    applyHydratedConfig(null)
    return
  }
  if (isPromiseLike<AppearanceConfig | null>(loaded)) {
    syncDom()
    void Promise.resolve(loaded)
      .then((asyncConfig) => {
        if (currentEpoch !== initEpoch) return
        applyHydratedConfig(asyncConfig)
      })
      .catch(() => undefined)
  } else {
    applyHydratedConfig(loaded)
  }
}

export function ensureCustomCssOrder(): void {
  if (typeof document === 'undefined' || !document.head) return
  const styleEl = document.getElementById(USER_CUSTOM_CSS_STYLE_ID)
  if (styleEl instanceof HTMLStyleElement && document.head.lastElementChild !== styleEl) {
    document.head.appendChild(styleEl)
  }
}

export function setAppearanceRoute(routeName: string | symbol | null | undefined): void {
  const normalized = typeof routeName === 'string' ? routeName.trim() : ''
  // 登录页与首次初始化/未就绪路由态强制物理隔离自定义 CSS。
  routeIsolated.value = !normalized || ISOLATED_ROUTE_NAMES.has(normalized)
  if (hasSafeThemeParam()) {
    safeModeActive.value = true
  }
  syncCustomCssToDom()
}

const prefersReducedMotion = (): boolean => {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
    return false
  }
  try {
    return Boolean(window.matchMedia('(prefers-reduced-motion: reduce)').matches)
  } catch {
    return false
  }
}

const applyThemeInstantWithoutFlicker = (): void => {
  if (typeof document === 'undefined') return
  cancelActiveViewTransition()
  cancelPendingThemeSwitchFrame()
  const root = document.documentElement
  root.classList.add('qms-theme-switching')
  applyThemeToDom()
  if (typeof requestAnimationFrame === 'function') {
    themeSwitchRafId = requestAnimationFrame(() => {
      themeSwitchRafId = null
      root.classList.remove('qms-theme-switching')
    })
  } else {
    root.classList.remove('qms-theme-switching')
  }
}

export interface ThemeTransitionOrigin {
  x: number
  y: number
}

export function resolveThemeTransitionOrigin(
  event?: MouseEvent,
): ThemeTransitionOrigin | undefined {
  if (!event) return undefined
  if (event.clientX || event.clientY) {
    return { x: event.clientX, y: event.clientY }
  }
  const el = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  if (el) {
    const rect = el.getBoundingClientRect()
    return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 }
  }
  return undefined
}

const applyThemeWithTransition = (origin?: ThemeTransitionOrigin): void => {
  if (typeof document === 'undefined' || prefersReducedMotion()) {
    cancelPendingThemeSwitchFrame()
    cancelActiveViewTransition()
    applyThemeToDom()
    return
  }
  const startViewTransition = document.startViewTransition
  if (!origin || typeof startViewTransition !== 'function') {
    cancelActiveViewTransition()
    applyThemeInstantWithoutFlicker()
    return
  }
  cancelPendingThemeSwitchFrame()
  cancelActiveViewTransition()
  const currentTransitionEpoch = viewTransitionEpoch
  const root = document.documentElement
  const releaseSwitchingGuard = () => {
    if (currentTransitionEpoch === viewTransitionEpoch) {
      activeViewTransition = null
      root.classList.remove('qms-theme-switching')
    }
  }
  // 抓屏前临时禁用组件零散过渡，防止半明半暗错位帧混入 View Transitions 新快照。
  root.classList.add('qms-theme-switching')
  try {
    const transition = startViewTransition.call(document, () => {
      applyThemeToDom()
    })
    if (transition) {
      activeViewTransition = transition as { skipTransition?: () => void }
      if (isPromiseLike(transition.ready)) {
        void Promise.resolve(transition.ready)
          .then(() => {
            if (
              currentTransitionEpoch !== viewTransitionEpoch ||
              !origin ||
              typeof window === 'undefined' ||
              typeof root.animate !== 'function'
            ) {
              return
            }
            const x = origin.x
            const y = origin.y
            const endRadius = Math.hypot(
              Math.max(x, window.innerWidth - x),
              Math.max(y, window.innerHeight - y),
            )
            root.animate(
              {
                clipPath: [
                  `circle(0px at ${x}px ${y}px)`,
                  `circle(${endRadius}px at ${x}px ${y}px)`,
                ],
              },
              {
                duration: 320,
                easing: 'cubic-bezier(0.22, 1, 0.36, 1)',
                pseudoElement: '::view-transition-new(root)',
              },
            )
          })
          .catch(() => undefined)
      }
      if (isPromiseLike(transition.updateCallbackDone)) {
        void Promise.resolve(transition.updateCallbackDone).catch(() => undefined)
      }
      if (isPromiseLike(transition.finished)) {
        void Promise.resolve(transition.finished)
          .catch(() => undefined)
          .finally(releaseSwitchingGuard)
      } else {
        releaseSwitchingGuard()
      }
    } else {
      releaseSwitchingGuard()
    }
  } catch {
    releaseSwitchingGuard()
    applyThemeInstantWithoutFlicker()
  }
}

export function setTheme(preference: ThemePreference, origin?: ThemeTransitionOrigin): void {
  initEpoch += 1
  const nextPref = isValidThemePreference(preference) ? preference : DEFAULT_THEME_PREFERENCE
  if (isBuiltinThemeId(nextPref)) {
    if (isLightThemeId(nextPref)) {
      lightThemeId.value = nextPref
    } else if (isDarkThemeId(nextPref)) {
      darkThemeId.value = nextPref
    }
  }
  themePreference.value = nextPref
  persistConfig()
  applyThemeWithTransition(origin)
}

export function setAccent(preference: AccentPreference): void {
  initEpoch += 1
  accentPreference.value = isValidAccentPreference(preference)
    ? preference
    : DEFAULT_ACCENT_PREFERENCE
  persistConfig()
  applyThemeInstantWithoutFlicker()
}

export function toggleDark(origin?: ThemeTransitionOrigin): void {
  setTheme(isDark.value ? lightThemeId.value : darkThemeId.value, origin)
}

export function applyCustomCss(
  css: string,
  options?: ApplyCustomCssOptions,
): CustomCssValidationResult {
  const result = validateCustomCss(css)
  if (!result.ok) {
    return result
  }
  initEpoch += 1
  customCss.value = css
  customCssEnabled.value = options?.enable !== undefined ? options.enable : css.trim().length > 0
  persistConfig()
  syncCustomCssToDom()
  return result
}

export function setCustomCssEnabled(enabled: boolean): void {
  initEpoch += 1
  customCssEnabled.value = Boolean(enabled)
  persistConfig()
  syncCustomCssToDom()
}

export function resetCustomCss(): void {
  initEpoch += 1
  customCss.value = ''
  customCssEnabled.value = false
  persistConfig()
  syncCustomCssToDom()
}

export function clearCustomCssAndExitSafeMode(): void {
  initEpoch += 1
  customCss.value = ''
  customCssEnabled.value = false
  safeModeActive.value = false
  stripSafeThemeFromUrl()
  persistConfig()
  syncCustomCssToDom()
}

export function exitSafeMode(): void {
  safeModeActive.value = false
  stripSafeThemeFromUrl()
  syncCustomCssToDom()
}

export function exportCustomCss(filename = 'qmediasync-custom.css'): boolean {
  if (typeof document === 'undefined' || !customCss.value.trim()) {
    return false
  }
  if (typeof URL === 'undefined' || typeof URL.createObjectURL !== 'function') {
    return false
  }
  const blob = new Blob([customCss.value], { type: 'text/css;charset=utf-8' })
  const objectUrl = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = objectUrl
  link.download = filename
  link.style.display = 'none'
  document.body.appendChild(link)
  link.click()
  link.remove()
  URL.revokeObjectURL(objectUrl)
  return true
}

export function importCustomCss(css: string): CustomCssValidationResult {
  return applyCustomCss(css, { enable: css.trim().length > 0 })
}

export function resetAppearanceForTests(): void {
  detachListeners()
  cancelActiveViewTransition()
  cancelPendingThemeSwitchFrame()
  initEpoch += 1
  storageAdapter = localStorageAppearanceAdapter
  themePreference.value = DEFAULT_THEME_PREFERENCE
  accentPreference.value = DEFAULT_ACCENT_PREFERENCE
  lightThemeId.value = DEFAULT_LIGHT_THEME_ID
  darkThemeId.value = DEFAULT_DARK_THEME_ID
  systemPrefersDark.value = false
  customCss.value = ''
  customCssEnabled.value = false
  safeModeActive.value = false
  routeIsolated.value = false
  removeCustomCssStyleEl()
  if (typeof document !== 'undefined') {
    const root = document.documentElement
    root.removeAttribute('data-theme')
    root.removeAttribute('data-accent')
    root.removeAttribute('data-safe-theme')
    root.classList.remove('dark')
    root.style.colorScheme = ''
  }
}

export function getAppearanceState() {
  return {
    themes: BUILTIN_THEMES,
    accents: BUILTIN_ACCENTS,
    themePreference,
    accentPreference,
    lightThemeId,
    darkThemeId,
    preferredLightTheme,
    preferredDarkTheme,
    resolvedTheme,
    isDark,
    safeModeActive,
    customCss,
    customCssEnabled,
  }
}
