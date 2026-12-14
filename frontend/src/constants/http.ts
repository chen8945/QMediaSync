const normalizeServerURL = (value: string | undefined, fallback: string): string => {
  const normalized = value?.trim()
  if (!normalized || normalized === 'undefined' || normalized === 'null') {
    return fallback
  }
  return normalized.replace(/\/+$/, '')
}

const DEFAULT_SERVER_URL = '/api'
const SERVER_URL = normalizeServerURL(import.meta.env.VITE_SERVER_URL, DEFAULT_SERVER_URL)

export const FETCH_ALL_PAGE_SIZE = 9999

export const HTTP_TIMEOUT_MS = {
  quick: 5_000,
  default: 10_000,
  medium: 20_000,
  slow: 30_000,
  batch: 60_000,
  long: 600_000,
} as const

export { SERVER_URL, normalizeServerURL }
