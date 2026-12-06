// @vitest-environment happy-dom
import { createPinia, disposePinia, setActivePinia } from 'pinia'
import axios, { AxiosError, type AxiosResponse } from 'axios'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useAuthStore } from '../../src/stores/auth'
import { installAuthResponseInterceptor } from '@/http/authInterceptor'
import { parseHttpError } from '@/http/errors'

describe('cookie-only auth store', () => {
  afterEach(() => vi.useRealTimers())
  beforeEach(() => {
    localStorage.clear()
    sessionStorage.clear()
    setActivePinia(createPinia())
  })

  it('登录状态不写入 Web Storage token', () => {
    const store = useAuthStore()

    store.login({
      user: { id: '1', username: 'admin', role: 'admin' },
      csrfToken: 'csrf-token',
      session: { session_id: 'sid', expires_at: 1 },
    })

    expect(store.isAuthenticated).toBe(true)
    expect(store.csrfToken).toBe('csrf-token')
    expect(localStorage.getItem('auth_token')).toBeNull()
    expect(sessionStorage.getItem('auth_token')).toBeNull()
  })

  it.each(['success', 'failure'] as const)(
    '服务端退出%s仍清理本地会话，只保留已确认的操作反馈',
    async (outcome) => {
      vi.useFakeTimers()
      const store = useAuthStore()
      store.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf-token' })
      const adapter = vi.fn(async (config) => {
        if (outcome === 'failure') throw new AxiosError('canceled', 'ERR_CANCELED', config)
        return {
          config,
          headers: {},
          statusText: 'OK',
          status: 200,
          data: { status: 200, data: null, message: '服务端退出结果', warnings: ['退出附加提醒'] },
        }
      })
      const result = await store.logoutWithServer(axios.create({ adapter }))
      if (outcome === 'success')
        expect(result).toEqual({ message: '服务端退出结果', warnings: ['退出附加提醒'] })
      else expect(result).toBeUndefined()
      expect(store.isAuthenticated).toBe(false)
      expect(store.csrfToken).toBeNull()
      expect(adapter).toHaveBeenCalledExactlyOnceWith(
        expect.objectContaining({
          url: '/api/logout',
          withCredentials: true,
          skipAuthInvalidation: true,
        }),
      )
    },
  )

  it('通过 /session 恢复服务端会话', async () => {
    const store = useAuthStore()
    const http = {
      get: vi.fn().mockResolvedValue({
        status: 200,
        data: {
          status: 200,
          data: {
            authenticated: true,
            user: { id: '1', username: 'admin', role: 'admin' },
            csrf_token: 'csrf-token',
            session: { session_id: 'sid', expires_at: 1 },
          },
        },
      }),
    }

    await store.bootstrapAuth(http as never)

    expect(http.get).toHaveBeenCalledWith(expect.stringContaining('/session'), {
      skipAuthInvalidation: true,
      withCredentials: true,
    })
    expect(store.authStatus).toBe('authenticated')
    expect(store.csrfToken).toBe('csrf-token')
  })

  it('重新建立会话后，旧请求返回 HTTP 401 不清理新用户和 CSRF', async () => {
    const store = useAuthStore()
    store.login({ user: { id: '1', username: 'old-admin' }, csrfToken: 'old-csrf' })
    let rejectOldRequest: (() => void) | undefined
    const http = axios.create({
      adapter: (config) =>
        new Promise<AxiosResponse>((_resolve, reject) => {
          rejectOldRequest = () =>
            reject(
              new AxiosError('Unauthorized', 'ERR_BAD_REQUEST', config, undefined, {
                config,
                status: 401,
                statusText: 'Unauthorized',
                headers: {},
                data: {
                  status: 401,
                  data: null,
                  error_code: 'SESSION_INVALID',
                  message: '测试会话失效',
                  instance: '/request-errors/abcdefghijklmnopqrstuvwx',
                },
              }),
            )
        }),
    })
    const notify = vi.fn()
    const uninstall = installAuthResponseInterceptor(http, {
      getAuthStore: () => store,
      onAuthenticationInvalidated: notify,
    })
    const oldRequest = http.get('/protected').catch((error: unknown) => error)
    await vi.waitFor(() => expect(rejectOldRequest).toBeTypeOf('function'))
    store.clearAuth()
    store.login({ user: { id: '2', username: 'new-admin' }, csrfToken: 'new-csrf' })
    rejectOldRequest!()

    expect(parseHttpError(await oldRequest)).toMatchObject({
      kind: 'unauthorized',
      shouldNotify: false,
    })
    expect(store.isAuthenticated).toBe(true)
    expect(store.user?.username).toBe('new-admin')
    expect(store.csrfToken).toBe('new-csrf')
    expect(notify).not.toHaveBeenCalled()
    uninstall()
  })

  it('退出后 1 秒冷却期内重新登录，会清理冷却定时器、恢复 401 失效登记且允许立即再次退出', async () => {
    vi.useFakeTimers()
    const store = useAuthStore()
    store.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf-1' })

    const logoutAdapter = vi.fn(async (config) => ({
      config,
      headers: {},
      statusText: 'OK',
      status: 200,
      data: { status: 200, data: null, message: '已退出' },
    }))
    const logoutHttp = axios.create({ adapter: logoutAdapter })

    // 第一次退出，进入 1000ms 冷却期
    await store.logoutWithServer(logoutHttp)
    expect(store.isAuthenticated).toBe(false)
    expect(store.isLoggingOut).toBe(true)

    // 200ms 内重新登录，必须立即清理冷却 timer 并复位 isLoggingOut
    await vi.advanceTimersByTimeAsync(200)
    store.login({ user: { id: '2', username: 'admin-relogin' }, csrfToken: 'csrf-2' })
    expect(store.isAuthenticated).toBe(true)
    expect(store.isLoggingOut).toBe(false)

    // 重登后 1s 窗口内发出的请求必须正常登记 401 失效波次
    const notify = vi.fn()
    const protectedHttp = axios.create({
      adapter: async (config) => {
        throw new AxiosError('Unauthorized', 'ERR_BAD_REQUEST', config, undefined, {
          config,
          status: 401,
          statusText: 'Unauthorized',
          headers: {},
          data: {
            status: 401,
            data: null,
            error_code: 'SESSION_INVALID',
            message: '会话失效',
            instance: '/request-errors/relogin40100000000000001',
          },
        })
      },
    })
    const uninstall = installAuthResponseInterceptor(protectedHttp, {
      getAuthStore: () => store,
      onAuthenticationInvalidated: notify,
    })
    await protectedHttp.get('/protected').catch(() => undefined)
    expect(store.isAuthenticated).toBe(false)
    expect(notify).toHaveBeenCalledTimes(1)
    uninstall()

    // 再次登录后，在首次退出 1000ms 内立刻发起第二次退出，必须真正执行退出且不被旧 timer 干扰
    store.login({ user: { id: '3', username: 'admin-third' }, csrfToken: 'csrf-3' })
    await vi.advanceTimersByTimeAsync(100)
    let resolveSecondLogout!: () => void
    logoutAdapter.mockImplementationOnce(
      (config) =>
        new Promise((resolve) => {
          resolveSecondLogout = () =>
            resolve({
              config,
              headers: {},
              statusText: 'OK',
              status: 200,
              data: { status: 200, data: null, message: '第二次退出' },
            })
        }),
    )
    const secondLogout = store.logoutWithServer(logoutHttp)
    expect(store.isLoggingOut).toBe(true)
    // 推进超过首次退出的 1000ms 时刻，旧 timer 已被清除，不得把第二次退出中的 isLoggingOut 置回 false
    await vi.advanceTimersByTimeAsync(900)
    expect(store.isLoggingOut).toBe(true)
    resolveSecondLogout()
    const result = await secondLogout
    expect(result).toEqual({ message: '第二次退出', warnings: [] })
    expect(store.isAuthenticated).toBe(false)
    expect(logoutAdapter).toHaveBeenCalledTimes(2)

    await vi.advanceTimersByTimeAsync(1000)
    expect(store.isLoggingOut).toBe(false)
  })

  it('logoutWithServer 在途期间并发 clearAuth 会复位 isLoggingOut，且 Pinia 销毁时清理冷却定时器', async () => {
    vi.useFakeTimers()
    const pinia = createPinia()
    setActivePinia(pinia)
    const store = useAuthStore(pinia)
    store.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf-1' })

    let resolveLogout!: () => void
    const http = axios.create({
      adapter: (config) =>
        new Promise<AxiosResponse>((resolve) => {
          resolveLogout = () =>
            resolve({
              config,
              headers: {},
              statusText: 'OK',
              status: 200,
              data: { status: 200, data: null, message: '已退出' },
            })
        }),
    })

    const pendingLogout = store.logoutWithServer(http)
    expect(store.isLoggingOut).toBe(true)

    // 模拟在途期间并发 clearAuth（如修改凭据后主动清会话）
    store.clearAuth()
    resolveLogout()
    await pendingLogout
    expect(store.isAuthenticated).toBe(false)
    expect(store.isLoggingOut).toBe(false)

    // 正常退出进入 1s 冷却期后销毁 Pinia scope，应清理定时器并复位 isLoggingOut
    store.login({ user: { id: '2', username: 'admin-2' }, csrfToken: 'csrf-2' })
    const fastHttp = axios.create({
      adapter: async (config) => ({
        config,
        headers: {},
        statusText: 'OK',
        status: 200,
        data: { status: 200, data: null, message: '已退出' },
      }),
    })
    await store.logoutWithServer(fastHttp)
    expect(store.isLoggingOut).toBe(true)
    expect(vi.getTimerCount()).toBe(1)

    disposePinia(pinia)
    expect(store.isLoggingOut).toBe(false)
    expect(vi.getTimerCount()).toBe(0)
  })

  it('受限存储抛出 SecurityError 时，bootstrapAuth / login / clearAuth 不抛未捕获异常且尽力清理可用存储', async () => {
    const originalLocal = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
    const originalSession = Object.getOwnPropertyDescriptor(globalThis, 'sessionStorage')

    try {
      sessionStorage.setItem('auth_token', 'legacy-session-token')
      sessionStorage.setItem('auth_user', 'legacy-session-user')

      // 仅 localStorage 访问抛出 SecurityError 时，仍应清理 sessionStorage 旧键
      Object.defineProperty(globalThis, 'localStorage', {
        configurable: true,
        get() {
          throw new DOMException('localStorage blocked', 'SecurityError')
        },
      })

      const store = useAuthStore()
      const http = {
        get: vi.fn().mockResolvedValue({
          status: 200,
          data: { status: 200, data: { authenticated: false } },
        }),
      }
      await expect(store.bootstrapAuth(http as never)).resolves.toBe(false)
      expect(sessionStorage.getItem('auth_token')).toBeNull()
      expect(sessionStorage.getItem('auth_user')).toBeNull()

      // localStorage 与 sessionStorage 同时抛 SecurityError 时，login 与 clearAuth 均静默降级不抛出
      Object.defineProperty(globalThis, 'sessionStorage', {
        configurable: true,
        get() {
          throw new DOMException('sessionStorage blocked', 'SecurityError')
        },
      })

      expect(() =>
        store.login({ user: { id: '1', username: 'admin' }, csrfToken: 'csrf-token' }),
      ).not.toThrow()
      expect(store.isAuthenticated).toBe(true)

      expect(() => store.clearAuth()).not.toThrow()
      expect(store.isAuthenticated).toBe(false)
    } finally {
      if (originalLocal) Object.defineProperty(globalThis, 'localStorage', originalLocal)
      if (originalSession) Object.defineProperty(globalThis, 'sessionStorage', originalSession)
    }
  })
})
