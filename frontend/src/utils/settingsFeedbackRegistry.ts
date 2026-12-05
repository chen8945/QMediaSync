const activeClosers = new Set<() => void>()

/** 注册设置通知的全局清理回调，供路由等首屏模块在不引入 Element Plus 通知分包的情况下同步清理。 */
export function registerSettingsFeedbackCloser(close: () => void): () => void {
  activeClosers.add(close)
  return () => {
    activeClosers.delete(close)
  }
}

/** 调用所有已注册的设置通知清理回调。 */
export function closeRegisteredSettingsNotifications(): void {
  for (const close of [...activeClosers]) {
    try {
      close()
    } catch {
      // 通知实例可能已提前卸载或关闭，忽略重复关闭异常。
    }
  }
}
