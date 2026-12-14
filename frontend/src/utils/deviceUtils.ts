import { MOBILE_BREAKPOINT_PX } from '@/constants/layout'

type DeviceTypeListener = (isMobile: boolean) => void

interface DeviceTypeEntry {
  callback: DeviceTypeListener
  lastIsMobile: boolean
}

const deviceTypeEntries = new Set<DeviceTypeEntry>()
let resizeListening = false

/**
 * 检测是否为移动端设备
 * @returns {boolean} 如果是移动端设备返回 true，否则返回 false
 */
export function isMobile(): boolean {
  if (typeof window !== 'undefined') {
    return window.innerWidth <= MOBILE_BREAKPOINT_PX
  }
  return false
}

const handleWindowResize = () => {
  const newIsMobile = isMobile()
  for (const entry of [...deviceTypeEntries]) {
    if (newIsMobile !== entry.lastIsMobile) {
      entry.lastIsMobile = newIsMobile
      entry.callback(newIsMobile)
    }
  }
}

/**
 * 监听窗口大小变化，更新是否为移动端设备的状态
 * 多个调用方共享同一个引用计数单例 resize 监听器，首个订阅挂载、最后一个退订卸载。
 * @param callback 回调函数，当设备类型发生变化时调用
 * @returns 清除监听器的函数
 */
export function onDeviceTypeChange(callback: DeviceTypeListener): () => void {
  if (typeof window === 'undefined') {
    return () => undefined
  }

  const entry: DeviceTypeEntry = {
    callback,
    lastIsMobile: isMobile(),
  }

  if (!resizeListening) {
    window.addEventListener('resize', handleWindowResize)
    resizeListening = true
  }

  deviceTypeEntries.add(entry)

  let active = true
  // 返回清除监听器的函数
  return () => {
    if (!active) {
      return
    }
    active = false
    deviceTypeEntries.delete(entry)
    if (deviceTypeEntries.size === 0 && resizeListening) {
      window.removeEventListener('resize', handleWindowResize)
      resizeListening = false
    }
  }
}
