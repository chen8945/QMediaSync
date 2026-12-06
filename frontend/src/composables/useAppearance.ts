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
    themePreference: readonly(state.themePreference),
    resolvedTheme: state.resolvedTheme,
    isDark: state.isDark,
    safeModeActive: readonly(state.safeModeActive),
    customCss: readonly(state.customCss),
    customCssEnabled: readonly(state.customCssEnabled),
    setTheme,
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

export function useSafeThemeActions() {
  const state = getAppearanceState()
  const router = inject(routerKey, null)
  const route = inject(routeLocationKey, null)

  const syncRouterSafeThemeQuery = () => {
    if (!router || !route || route.query.safe_theme === undefined) return
    const nextQuery = { ...route.query }
    delete nextQuery.safe_theme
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
