import { readonly } from 'vue'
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
