import {
  cancelAccountAuthorization,
  confirmBaiduOAuth,
  confirmV115OAuth,
  fetchBaiduOAuthURL,
  fetchV115OAuthStatus,
  fetchV115OAuthURL,
  prepareAccountAuthorization,
} from '@/api/accounts'
import { getV115AuthAction, type V115CreatePayload } from '@/components/cloud-auth/v115AuthSources'
import { parseHttpError } from '@/http/errors'
import type { CloudAccount } from '@/types/account'
import { collectOAuthCallbackParams } from '@/utils/oauthCallback'
import { parseSafeExternalHttpUrl } from '@/utils/externalUrl'
import { showOperationResult } from '@/utils/operationFeedback'
import {
  clearPendingV115Authorization,
  loadPendingV115Authorization,
  savePendingV115Authorization,
  type PendingV115Authorization,
} from '@/utils/v115AuthorizationSession'
import type { AxiosInstance } from 'axios'
import { ElMessage } from 'element-plus'
import { computed, onScopeDispose, ref, watch } from 'vue'

export interface UseCloudAccountOAuthOptions {
  http: AxiosInstance
  onAuthorized: () => Promise<void> | void
  onError: (error: unknown, fallbackMessage: string) => void
}

interface OAuthPollingContext {
  accountId: number
  authorizationId?: string
}

export function useCloudAccountOAuth(options: UseCloudAccountOAuthOptions) {
  const { http, onAuthorized, onError } = options

  const selectedV115Account = ref<CloudAccount | null>(null)
  const showV115AuthDialog = ref(false)
  const activeV115ChangeAuthorization = ref<PendingV115Authorization | null>(null)
  const selectedV115AuthorizationId = computed(
    () => activeV115ChangeAuthorization.value?.authorizationId ?? null,
  )
  const selectedV115AuthorizationAccount = ref<CloudAccount | null>(null)
  const showV115AuthorizationChangeDialog = ref(false)
  const preparingAuthorizationChange = ref(false)
  const authorizationFlowBusy = ref(false)
  const isOAuthPolling = ref(false)
  const oauthPopupBlocked = ref(false)
  const oauthPollingUrl = ref('')

  let disposed = false
  let oauthPollingTimer: number | null = null
  let oauthRedirectTimer: number | null = null
  let oauthPollingRunId = 0
  let oauthPollingContext: OAuthPollingContext | null = null
  let oauthPollingVisibilityHandler: (() => void) | null = null

  const consumeActiveV115ChangeAuthorization = (
    authorizationId?: string,
  ): PendingV115Authorization | null => {
    const current = activeV115ChangeAuthorization.value
    if (!current) return null
    if (authorizationId && current.authorizationId !== authorizationId) return null
    activeV115ChangeAuthorization.value = null
    return current
  }

  const cancelAuthorizationSession = async (accountId: number, authorizationId?: string) => {
    if (!authorizationId) return true
    try {
      await cancelAccountAuthorization(http, accountId, authorizationId)
      return true
    } catch (error) {
      const failure = parseHttpError(error)
      if (
        failure.diagnostics.status === 404 ||
        failure.diagnostics.errorCode === 'ACCOUNT_NOT_FOUND'
      ) {
        return true
      }
      if (failure.shouldNotify) console.error('取消 115 授权会话失败', failure.diagnostics)
      return false
    }
  }

  const cancelAndClearPendingAuthorization = async (
    accountId: number,
    authorizationId?: string,
  ) => {
    if (!authorizationId) return
    if (await cancelAuthorizationSession(accountId, authorizationId)) {
      clearPendingV115Authorization(authorizationId)
    }
  }

  const stopOAuthPolling = () => {
    oauthPollingRunId += 1
    isOAuthPolling.value = false
    oauthPopupBlocked.value = false
    oauthPollingUrl.value = ''
    if (oauthPollingTimer !== null) {
      window.clearInterval(oauthPollingTimer)
      oauthPollingTimer = null
    }
    if (oauthPollingVisibilityHandler !== null) {
      document.removeEventListener('visibilitychange', oauthPollingVisibilityHandler)
      oauthPollingVisibilityHandler = null
    }
  }

  const finishOAuthPolling = (cancel: boolean) => {
    const context = oauthPollingContext
    stopOAuthPolling()
    oauthPollingContext = null
    authorizationFlowBusy.value = false
    if (context?.authorizationId) {
      consumeActiveV115ChangeAuthorization(context.authorizationId)
      if (cancel) {
        void cancelAndClearPendingAuthorization(context.accountId, context.authorizationId)
      } else {
        clearPendingV115Authorization(context.authorizationId)
      }
    }
  }

  const cancelActiveAuthorizationFlow = async (flowOptions?: { keepBusy?: boolean }) => {
    const keepBusy = flowOptions?.keepBusy ?? false
    const oauthContext = oauthPollingContext
    const pendingChange = consumeActiveV115ChangeAuthorization()
    const pendingRedirectAuthorization = loadPendingV115Authorization()

    stopOAuthPolling()
    oauthPollingContext = null
    selectedV115Account.value = null
    showV115AuthDialog.value = false
    showV115AuthorizationChangeDialog.value = false
    preparingAuthorizationChange.value = false
    authorizationFlowBusy.value = keepBusy

    const toCancel = new Map<string, number>()
    if (oauthContext?.authorizationId) {
      toCancel.set(oauthContext.authorizationId, oauthContext.accountId)
    }
    if (pendingChange && !toCancel.has(pendingChange.authorizationId)) {
      toCancel.set(pendingChange.authorizationId, pendingChange.accountId)
    }
    if (
      pendingRedirectAuthorization &&
      !toCancel.has(pendingRedirectAuthorization.authorizationId)
    ) {
      toCancel.set(
        pendingRedirectAuthorization.authorizationId,
        pendingRedirectAuthorization.accountId,
      )
    }
    await Promise.all(
      Array.from(toCancel.entries(), ([authorizationId, accountId]) =>
        cancelAndClearPendingAuthorization(accountId, authorizationId),
      ),
    )
  }

  const handleV115QrConfirmed = () => {
    const pending = consumeActiveV115ChangeAuthorization()
    authorizationFlowBusy.value = false
    if (pending) {
      clearPendingV115Authorization(pending.authorizationId)
    }
  }

  watch(
    showV115AuthDialog,
    (isVisible) => {
      if (!isVisible) {
        authorizationFlowBusy.value = false
        selectedV115Account.value = null
        const pending = consumeActiveV115ChangeAuthorization()
        if (pending) {
          void cancelAndClearPendingAuthorization(pending.accountId, pending.authorizationId)
        }
      }
    },
    { flush: 'sync' },
  )

  watch(showV115AuthorizationChangeDialog, (isVisible) => {
    if (!isVisible && !oauthPollingContext) {
      selectedV115AuthorizationAccount.value = null
    }
  })

  // 只有 115 和百度网盘有授权流程。
  const isAuthorizableSource = (sourceType: CloudAccount['source_type']) =>
    sourceType === '115' || sourceType === 'baidupan'

  const openOAuthPopup = (safeUrl: string): boolean => {
    const popup = window.open(safeUrl, '_blank')
    if (popup) {
      popup.opener = null
      oauthPopupBlocked.value = false
      return true
    }
    oauthPopupBlocked.value = true
    ElMessage.warning('授权窗口被浏览器阻止，请允许弹窗或点击页面提示中的按钮手动打开授权页面')
    return false
  }

  const openOAuthPollingUrl = () => {
    const safeUrl = oauthPollingUrl.value
    if (!safeUrl) return
    openOAuthPopup(safeUrl)
  }

  const poll115OAuthStatus = (
    accountId: number | undefined,
    state: string,
    authorizationId?: string,
  ) => {
    if (disposed || !accountId) return
    const previousContext = oauthPollingContext
    stopOAuthPolling()
    const runId = oauthPollingRunId
    oauthPollingContext = { accountId, authorizationId }
    isOAuthPolling.value = true
    if (
      previousContext?.authorizationId &&
      (previousContext.accountId !== accountId ||
        previousContext.authorizationId !== authorizationId)
    ) {
      void cancelAndClearPendingAuthorization(
        previousContext.accountId,
        previousContext.authorizationId,
      )
    }
    let retries = 0
    const maxRetries = 60
    let inFlight = false
    const poll = async () => {
      if (disposed || runId !== oauthPollingRunId || inFlight) return
      if (document.hidden) return
      inFlight = true
      retries += 1
      try {
        const result = await fetchV115OAuthStatus(http, {
          account_id: accountId,
          state,
          ...(authorizationId ? { authorization_id: authorizationId } : {}),
        })
        if (disposed || runId !== oauthPollingRunId) return
        if (result.done) {
          finishOAuthPolling(false)
          ElMessage.success('授权成功')
          await onAuthorized()
          return
        }
        if (retries >= maxRetries) {
          finishOAuthPolling(true)
          ElMessage.error('授权等待超时')
        }
      } catch (error) {
        if (disposed || runId !== oauthPollingRunId) return
        finishOAuthPolling(true)
        onError(error, '授权状态查询失败')
      } finally {
        inFlight = false
      }
      if (
        !disposed &&
        runId === oauthPollingRunId &&
        !document.hidden &&
        oauthPollingTimer === null
      ) {
        startPolling()
      }
    }
    const startPolling = () => {
      if (
        disposed ||
        runId !== oauthPollingRunId ||
        document.hidden ||
        inFlight ||
        oauthPollingTimer !== null
      ) {
        return
      }
      oauthPollingTimer = window.setInterval(() => void poll(), 3000)
    }
    oauthPollingVisibilityHandler = () => {
      if (document.hidden) {
        if (oauthPollingTimer !== null) {
          window.clearInterval(oauthPollingTimer)
          oauthPollingTimer = null
        }
        return
      }
      if (oauthPollingTimer !== null) {
        window.clearInterval(oauthPollingTimer)
        oauthPollingTimer = null
      }
      void poll()
    }
    document.addEventListener('visibilitychange', oauthPollingVisibilityHandler)
    startPolling()
  }

  const handle115OAuth = async (accountId: number, authorizationId?: string) => {
    const runId = oauthPollingRunId
    const cancelIfStale = () => {
      if (!authorizationId) return
      const pending = consumeActiveV115ChangeAuthorization(authorizationId)
      if (pending) {
        void cancelAndClearPendingAuthorization(pending.accountId, pending.authorizationId)
      }
    }
    const cancelOnFailure = () => {
      const pending = consumeActiveV115ChangeAuthorization(authorizationId)
      if (pending) {
        void cancelAndClearPendingAuthorization(pending.accountId, pending.authorizationId)
      } else if (accountId && authorizationId) {
        void cancelAndClearPendingAuthorization(accountId, authorizationId)
      }
      authorizationFlowBusy.value = false
    }
    if (disposed) {
      cancelIfStale()
      return
    }
    try {
      if (disposed || runId !== oauthPollingRunId) {
        cancelIfStale()
        return
      }

      const redirectUrl = window.location.href.split('?')[0]
      const data = await fetchV115OAuthURL(http, {
        account_id: accountId,
        redirect_url: redirectUrl,
        ...(authorizationId ? { authorization_id: authorizationId } : {}),
      })
      if (disposed || runId !== oauthPollingRunId) {
        cancelIfStale()
        return
      }

      if (typeof data === 'string') {
        const rawUrl = data.trim()
        if (!rawUrl) {
          ElMessage.error('授权服务未返回授权地址')
          cancelOnFailure()
          return
        }
        const safeUrl = parseSafeExternalHttpUrl(rawUrl)
        if (!safeUrl) {
          ElMessage.error('授权地址无效，仅支持 HTTP/HTTPS 链接')
          cancelOnFailure()
          return
        }
        if (accountId && authorizationId) {
          savePendingV115Authorization({ accountId, authorizationId })
          consumeActiveV115ChangeAuthorization(authorizationId)
        }
        window.location.href = safeUrl
        return
      }
      if (data.polling && data.state) {
        let safeUrl = ''
        if (data.auth_url) {
          const parsedUrl = parseSafeExternalHttpUrl(data.auth_url)
          if (!parsedUrl) {
            ElMessage.error('授权地址无效，仅支持 HTTP/HTTPS 链接')
            cancelOnFailure()
            return
          }
          safeUrl = parsedUrl
        }
        poll115OAuthStatus(accountId, data.state, authorizationId)
        if (safeUrl) {
          oauthPollingUrl.value = safeUrl
          openOAuthPopup(safeUrl)
        }
        return
      }
      const rawAuthUrl = data.auth_url?.trim() || ''
      if (rawAuthUrl) {
        const safeUrl = parseSafeExternalHttpUrl(rawAuthUrl)
        if (!safeUrl) {
          ElMessage.error('授权地址无效，仅支持 HTTP/HTTPS 链接')
          cancelOnFailure()
          return
        }
        if (accountId && authorizationId) {
          savePendingV115Authorization({ accountId, authorizationId })
          consumeActiveV115ChangeAuthorization(authorizationId)
        }
        window.location.href = safeUrl
        return
      }
      ElMessage.error('授权服务未返回授权地址')
      cancelOnFailure()
    } catch (error) {
      if (disposed || runId !== oauthPollingRunId) {
        cancelIfStale()
        return
      }
      onError(error, '获取 115 授权地址失败')
      cancelOnFailure()
    }
  }

  const handleBaiduOAuth = async (accountId: number) => {
    if (disposed) return
    const runId = oauthPollingRunId
    try {
      if (disposed || runId !== oauthPollingRunId) return

      const redirectUrl = window.location.href.split('?')[0]
      const url = await fetchBaiduOAuthURL(http, {
        account_id: accountId,
        redirect_url: redirectUrl,
      })
      if (disposed || runId !== oauthPollingRunId) return

      const rawUrl = typeof url === 'string' ? url.trim() : ''
      if (!rawUrl) {
        ElMessage.error('授权服务未返回授权地址')
        authorizationFlowBusy.value = false
        return
      }
      const safeUrl = parseSafeExternalHttpUrl(rawUrl)
      if (!safeUrl) {
        ElMessage.error('授权地址无效，仅支持 HTTP/HTTPS 链接')
        authorizationFlowBusy.value = false
        return
      }
      window.location.href = safeUrl
    } catch (error) {
      if (disposed || runId !== oauthPollingRunId) return
      onError(error, '获取百度网盘授权地址失败')
      authorizationFlowBusy.value = false
    }
  }

  const handleAuthorize = async (row: CloudAccount) => {
    if (disposed || authorizationFlowBusy.value) return
    if (!isAuthorizableSource(row.source_type)) {
      ElMessage.error('不支持该网盘类型的授权')
      return
    }
    authorizationFlowBusy.value = true
    await cancelActiveAuthorizationFlow({ keepBusy: true })
    if (disposed) return
    if (row.source_type === '115') {
      activeV115ChangeAuthorization.value = null
      const action = getV115AuthAction(row)
      if (action === 'pkce') {
        selectedV115Account.value = row
        showV115AuthDialog.value = true
        return
      }
      if (action === 'oauth') {
        void handle115OAuth(row.id)
        return
      }
      ElMessage.error('不支持的 115 开放平台应用')
      authorizationFlowBusy.value = false
      return
    }
    void handleBaiduOAuth(row.id)
  }

  const handleChangeAuthorization = async (row: CloudAccount) => {
    if (disposed || authorizationFlowBusy.value) return
    authorizationFlowBusy.value = true
    try {
      await cancelActiveAuthorizationFlow({ keepBusy: true })
      if (disposed) return
      selectedV115AuthorizationAccount.value = row
      showV115AuthorizationChangeDialog.value = true
    } finally {
      authorizationFlowBusy.value = false
    }
  }

  const prepareV115AuthorizationChange = async (payload: V115CreatePayload) => {
    if (disposed || authorizationFlowBusy.value) return
    const account = selectedV115AuthorizationAccount.value
    if (!account) return
    authorizationFlowBusy.value = true
    preparingAuthorizationChange.value = true
    const runId = oauthPollingRunId

    try {
      const { authorization_id: authorizationId } = await prepareAccountAuthorization(http, {
        account_id: account.id,
        source_type: account.source_type,
        confirmed: true,
        ...payload,
      })
      if (disposed || runId !== oauthPollingRunId) {
        void cancelAndClearPendingAuthorization(account.id, authorizationId)
        return
      }

      preparingAuthorizationChange.value = false
      showV115AuthorizationChangeDialog.value = false
      savePendingV115Authorization({ accountId: account.id, authorizationId })
      activeV115ChangeAuthorization.value = { accountId: account.id, authorizationId }
      if (payload.auth_provider === 'official_pkce') {
        selectedV115Account.value = account
        showV115AuthDialog.value = true
        return
      }
      await handle115OAuth(account.id, authorizationId)
    } catch (error) {
      if (disposed || runId !== oauthPollingRunId) return
      authorizationFlowBusy.value = false
      onError(error, '准备更换授权失败')
    } finally {
      if (!disposed && runId === oauthPollingRunId) {
        preparingAuthorizationChange.value = false
      }
    }
  }

  const confirmOAuth = async (
    source: string,
    accountId: number,
    tokenData: string,
    payload: Record<string, string> = {},
  ): Promise<void> => {
    if (disposed) return
    try {
      let confirm
      if (source === '' || source === '115') {
        confirm = confirmV115OAuth
      } else if (source === 'baidupan') {
        confirm = confirmBaiduOAuth
      } else {
        if (payload.authorization_id) {
          void cancelAndClearPendingAuthorization(accountId, payload.authorization_id)
        }
        ElMessage.error('不支持的授权来源')
        return
      }

      const result = await confirm(http, {
        account_id: accountId,
        ...(tokenData ? { data: tokenData } : { payload }),
        ...(payload.authorization_id ? { authorization_id: payload.authorization_id } : {}),
      })

      clearPendingV115Authorization(payload.authorization_id)
      if (disposed) return
      const leadMessage = result.message?.trim()
        ? `${result.message.trim()}，2 秒后将自动刷新页面`
        : ''
      showOperationResult(
        { message: leadMessage, warnings: result.warnings },
        '授权成功，2 秒后将自动刷新页面',
        { duration: 2000 },
      )
      if (oauthRedirectTimer !== null) {
        window.clearTimeout(oauthRedirectTimer)
      }
      oauthRedirectTimer = window.setTimeout(() => {
        oauthRedirectTimer = null
        if (disposed) return
        const hash = window.location.hash
        const cleanHash = hash.split('?')[0]
        window.location.href = window.location.origin + cleanHash
      }, 2000)
    } catch (error) {
      if (payload.authorization_id) {
        void cancelAndClearPendingAuthorization(accountId, payload.authorization_id)
      }
      if (disposed) return
      onError(error, '授权确认失败')
    }
  }

  const checkOAuthCallback = async () => {
    if (disposed) return
    const urlParams = collectOAuthCallbackParams(window.location.search, window.location.hash)
    const accountId = urlParams.get('account_id')
    const tokenData = urlParams.get('token_data')
    const source = urlParams.get('source') || '115'
    const callbackAuthorizationId = urlParams.get('authorization_id') || ''
    const callbackAccountId = accountId ? Number(accountId) : 0
    const hasValidCallbackAccountId =
      Number.isSafeInteger(callbackAccountId) && callbackAccountId > 0
    const pendingRedirectAuthorization = loadPendingV115Authorization()
    const hasCallbackData = Boolean(
      tokenData || urlParams.get('access_token') || urlParams.get('state'),
    )

    let hasMismatchedPending = false
    if (
      pendingRedirectAuthorization &&
      (pendingRedirectAuthorization.authorizationId !== callbackAuthorizationId ||
        (accountId &&
          (!hasValidCallbackAccountId ||
            pendingRedirectAuthorization.accountId !== callbackAccountId)))
    ) {
      hasMismatchedPending = true
      await cancelAndClearPendingAuthorization(
        pendingRedirectAuthorization.accountId,
        pendingRedirectAuthorization.authorizationId,
      )
      if (disposed) return
      // 回调携带不匹配的 authorization_id 时仅取消原会话，不确认其他更换会话；
      // 无 authorization_id 的普通 115 / 百度 OAuth 回调在清理陈旧记录后继续确认。
      if (callbackAuthorizationId || (source !== '115' && source !== 'baidupan')) {
        return
      }
    }

    if (hasValidCallbackAccountId && hasCallbackData) {
      const payload = Object.fromEntries(urlParams.entries())
      await confirmOAuth(source, callbackAccountId, tokenData || '', payload)
      return
    }

    if (pendingRedirectAuthorization && !hasMismatchedPending) {
      await cancelAndClearPendingAuthorization(
        pendingRedirectAuthorization.accountId,
        pendingRedirectAuthorization.authorizationId,
      )
    }
  }

  const handlePageShow = (event: PageTransitionEvent) => {
    if (disposed || !event.persisted) return
    if (!isOAuthPolling.value && !showV115AuthDialog.value) {
      authorizationFlowBusy.value = false
    }
  }

  if (typeof window !== 'undefined') {
    window.addEventListener('pageshow', handlePageShow)
  }

  const cleanup = () => {
    disposed = true
    if (typeof window !== 'undefined') {
      window.removeEventListener('pageshow', handlePageShow)
    }
    const pendingChange = consumeActiveV115ChangeAuthorization()
    const oauthContext = oauthPollingContext
    stopOAuthPolling()
    if (oauthRedirectTimer !== null) {
      window.clearTimeout(oauthRedirectTimer)
      oauthRedirectTimer = null
    }
    oauthPollingContext = null
    selectedV115Account.value = null
    preparingAuthorizationChange.value = false
    authorizationFlowBusy.value = false
    if (oauthContext?.authorizationId) {
      void cancelAndClearPendingAuthorization(oauthContext.accountId, oauthContext.authorizationId)
    }
    if (pendingChange && pendingChange.authorizationId !== oauthContext?.authorizationId) {
      void cancelAndClearPendingAuthorization(
        pendingChange.accountId,
        pendingChange.authorizationId,
      )
    }
  }

  onScopeDispose(cleanup)

  return {
    selectedV115Account,
    showV115AuthDialog,
    selectedV115AuthorizationId,
    selectedV115AuthorizationAccount,
    showV115AuthorizationChangeDialog,
    preparingAuthorizationChange,
    authorizationFlowBusy,
    isOAuthPolling,
    oauthPopupBlocked,
    oauthPollingUrl,
    isAuthorizableSource,
    handleAuthorize,
    handleChangeAuthorization,
    prepareV115AuthorizationChange,
    handleV115QrConfirmed,
    openOAuthPollingUrl,
    checkOAuthCallback,
    cancelActiveAuthorizationFlow,
    cleanup,
  }
}
