import { inject, readonly } from 'vue'
import { routeLocationKey, routerKey } from 'vue-router'
import {
  applyCustomCss,
  clearCustomCssAndExitSafeMode,
  exitSafeMode,
  exportCustomCss,
  getAppearanceState,
  importCustomCss,
  resetCustomCss,
  setAccent,
  setAppearanceRoute,
  setCustomCssEnabled,
  setTheme,
  toggleDark,
} from '@/theme/appearance'

export { setAppearanceRoute } from '@/theme/appearance'

export function useAppearance() {
  const state = getAppearanceState()

  return {
    themes: state.themes,
    accents: state.accents,
    themePreference: readonly(state.themePreference),
    accentPreference: readonly(state.accentPreference),
    lightThemeId: readonly(state.lightThemeId),
    darkThemeId: readonly(state.darkThemeId),
    preferredLightTheme: state.preferredLightTheme,
    preferredDarkTheme: state.preferredDarkTheme,
    resolvedTheme: state.resolvedTheme,
    isDark: state.isDark,
    safeModeActive: readonly(state.safeModeActive),
    customCss: readonly(state.customCss),
    customCssEnabled: readonly(state.customCssEnabled),
    setTheme,
    setAccent,
    toggleDark,
    applyCustomCss,
    setCustomCssEnabled,
    resetCustomCss,
    clearCustomCssAndExitSafeMode,
    exitSafeMode,
    exportCustomCss,
    importCustomCss,
    setAppearanceRoute,
  }
}

const stripSafeThemeFromRedirect = (redirect: string): string => {
  const hashIndex = redirect.indexOf('#')
  const queryIndex = redirect.indexOf('?')
  if (queryIndex < 0 || (hashIndex >= 0 && queryIndex > hashIndex)) {
    return redirect
  }
  const pathPart = redirect.slice(0, queryIndex)
  const queryPart =
    hashIndex < 0 ? redirect.slice(queryIndex + 1) : redirect.slice(queryIndex + 1, hashIndex)
  const hashPart = hashIndex < 0 ? '' : redirect.slice(hashIndex)
  const params = new URLSearchParams(queryPart)
  if (!params.has('safe_theme')) {
    return redirect
  }
  params.delete('safe_theme')
  const serialized = params.toString()
  return serialized ? `${pathPart}?${serialized}${hashPart}` : `${pathPart}${hashPart}`
}

export function useSafeThemeActions() {
  const state = getAppearanceState()
  const router = inject(routerKey, null)
  const route = inject(routeLocationKey, null)

  const syncRouterSafeThemeQuery = () => {
    if (!router || !route) return
    const nextQuery = { ...route.query }
    let changed = false
    if (nextQuery.safe_theme !== undefined) {
      delete nextQuery.safe_theme
      changed = true
    }
    if (route.name === 'login' && typeof nextQuery.redirect === 'string') {
      const nextRedirect = stripSafeThemeFromRedirect(nextQuery.redirect)
      if (nextRedirect !== nextQuery.redirect) {
        nextQuery.redirect = nextRedirect
        changed = true
      }
    }
    if (!changed) return
    void router
      .replace({
        path: route.path,
        query: nextQuery,
        hash: route.hash,
      })
      .catch(() => undefined)
  }

  return {
    safeModeActive: readonly(state.safeModeActive),
    clearCustomCssAndExitSafeMode: () => {
      clearCustomCssAndExitSafeMode()
      syncRouterSafeThemeQuery()
    },
    exitSafeMode: () => {
      exitSafeMode()
      syncRouterSafeThemeQuery()
    },
  }
}
