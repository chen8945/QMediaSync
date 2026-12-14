const REVOKE_OBJECT_URL_DELAY_MS = 100

/**
 * 触发浏览器下载指定 Blob，并在短延迟后释放 Object URL，避免部分浏览器取消正在启动的下载。
 */
export function triggerBlobDownload(blob: Blob, filename: string): boolean {
  if (
    typeof document === 'undefined' ||
    typeof URL === 'undefined' ||
    typeof URL.createObjectURL !== 'function'
  ) {
    return false
  }

  const objectUrl = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = objectUrl
  link.download = filename
  link.style.display = 'none'

  try {
    document.body.appendChild(link)
    link.click()
  } finally {
    link.remove()
    if (typeof URL.revokeObjectURL === 'function') {
      setTimeout(() => {
        URL.revokeObjectURL(objectUrl)
      }, REVOKE_OBJECT_URL_DELAY_MS)
    }
  }

  return true
}

/**
 * 将文本内容封装为 Blob 并触发浏览器下载。
 */
export function triggerTextDownload(
  content: string,
  filename: string,
  mimeType = 'text/plain;charset=utf-8',
): boolean {
  const blob = new Blob([content], { type: mimeType })
  return triggerBlobDownload(blob, filename)
}
