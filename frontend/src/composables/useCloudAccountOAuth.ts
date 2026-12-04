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
import { isMessageBoxCancelError } from '@/utils/messageBoxUtils'
import { collectOAuthCallbackParams } from '@/utils/oauthCallback'
import {
  clearPendingV115Authorization,
  loadPendingV115Authorization,
  savePendingV115Authorization,
} from '@/utils/v115AuthorizationSession'
import type { AxiosInstance } from 'axios'
import { ElMessage, ElMessageBox } from 'element-plus'
import { onScopeDispose, ref, watch } from 'vue'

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
  const selectedV115AuthorizationId = ref<string | null>(null)
  const selectedV115AuthorizationAccount = ref<CloudAccount | null>(null)
  const showV115AuthorizationChangeDialog = ref(false)
  const authorizationFlowBusy = ref(false)

  let oauthPollingTimer: number | null = null
  let oauthRedirectTimer: number | null = null
  let oauthPollingRunId = 0
  let oauthPollingContext: OAuthPollingContext | null = null
  let oauthPollingVisibilityHandler: (() => void) | null = null

  const cancelAuthorizationSession = async (accountId: number, authorizationId?: string) => {
    if (!authorizationId) return true
    try {
      await cancelAccountAuthorization(http, accountId, authorizationId)
      return true
    } catch (error) {
      const failure = parseHttpError(error)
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
    if (context?.authorizationId && selectedV115AuthorizationId.value === context.authorizationId) {
      selectedV115AuthorizationId.value = null
    }
    if (context?.authorizationId) {
      if (cancel) {
        void cancelAndClearPendingAuthorization(context.accountId, context.authorizationId)
      } else {
        clearPendingV115Authorization(context.authorizationId)
      }
    }
  }

  const cancelActiveAuthorizationFlow = async () => {
    const oauthContext = oauthPollingContext
    const qrAccountId = selectedV115Account.value?.id
    const qrAuthorizationId = selectedV115AuthorizationId.value
    const pendingRedirectAuthorization = loadPendingV115Authorization()

    stopOAuthPolling()
    oauthPollingContext = null
    authorizationFlowBusy.value = false
    selectedV115AuthorizationId.value = null
    showV115AuthDialog.value = false
    showV115AuthorizationChangeDialog.value = false

    const cancellations: Promise<unknown>[] = []
    if (oauthContext?.authorizationId) {
      cancellations.push(
        cancelAndClearPendingAuthorization(oauthContext.accountId, oauthContext.authorizationId),
      )
    }
    if (qrAccountId && qrAuthorizationId && qrAuthorizationId !== oauthContext?.authorizationId) {
      cancellations.push(cancelAndClearPendingAuthorization(qrAccountId, qrAuthorizationId))
    }
    if (
      pendingRedirectAuthorization &&
      pendingRedirectAuthorization.authorizationId !== oauthContext?.authorizationId &&
      pendingRedirectAuthorization.authorizationId !== qrAuthorizationId
    ) {
      cancellations.push(
        cancelAndClearPendingAuthorization(
          pendingRedirectAuthorization.accountId,
          pendingRedirectAuthorization.authorizationId,
        ),
      )
    }
    await Promise.all(cancellations)
  }

  watch(showV115AuthDialog, (isVisible) => {
    if (!isVisible) {
      authorizationFlowBusy.value = false
      const accountId = selectedV115Account.value?.id
      const authorizationId = selectedV115AuthorizationId.value
      selectedV115AuthorizationId.value = null
      if (accountId && authorizationId) {
        void cancelAndClearPendingAuthorization(accountId, authorizationId)
      }
    }
  })

  watch(showV115AuthorizationChangeDialog, (isVisible) => {
    if (!isVisible && !oauthPollingContext) {
      selectedV115AuthorizationAccount.value = null
    }
  })

  // 只有 115 和百度网盘有授权流程。
  const isAuthorizableSource = (sourceType: CloudAccount['source_type']) =>
    sourceType === '115' || sourceType === 'baidupan'

  const poll115OAuthStatus = (
    accountId: number | undefined,
    state: string,
    authorizationId?: string,
  ) => {
    if (!accountId) return
    const previousContext = oauthPollingContext
    stopOAuthPolling()
    const runId = oauthPollingRunId
    oauthPollingContext = { accountId, authorizationId }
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
      if (runId !== oauthPollingRunId || inFlight) return
      if (document.hidden) return
      inFlight = true
      retries += 1
      try {
        const result = await fetchV115OAuthStatus(http, {
          account_id: accountId,
          state,
          ...(authorizationId ? { authorization_id: authorizationId } : {}),
        })
        if (runId !== oauthPollingRunId) return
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
        if (runId !== oauthPollingRunId) return
        finishOAuthPolling(true)
        onError(error, '授权状态查询失败')
      } finally {
        inFlight = false
      }
      if (runId === oauthPollingRunId && !document.hidden && oauthPollingTimer === null) {
        startPolling()
      }
    }
    const startPolling = () => {
      if (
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
      startPolling()
    }
    document.addEventListener('visibilitychange', oauthPollingVisibilityHandler)
    startPolling()
  }

  const handle115OAuth = async (accountId: number, authorizationId?: string, showPrompt = true) => {
    const runId = oauthPollingRunId
    const cancelOnFailure = () => {
      if (accountId && authorizationId) {
        void cancelAndClearPendingAuthorization(accountId, authorizationId)
      }
      selectedV115AuthorizationId.value = null
      authorizationFlowBusy.value = false
    }
    try {
      if (showPrompt) {
        await ElMessageBox.confirm(
          '即将跳转到 115 网盘授权页面，请在新页面完成授权后返回本页面。',
          '授权提示',
          {
            confirmButtonText: '前往授权',
            cancelButtonText: '取消',
            type: 'info',
          },
        )
      }
      if (runId !== oauthPollingRunId) return

      const redirectUrl = window.location.href.split('?')[0]
      const data = await fetchV115OAuthURL(http, {
        account_id: accountId,
        redirect_url: redirectUrl,
        ...(authorizationId ? { authorization_id: authorizationId } : {}),
      })
      if (runId !== oauthPollingRunId) return

      if (typeof data === 'string' && data) {
        if (accountId && authorizationId) {
          savePendingV115Authorization({ accountId, authorizationId })
        }
        window.location.href = data
        return
      }
      if (typeof data !== 'string' && data.polling && data.state) {
        if (data.auth_url) {
          window.open(data.auth_url, '_blank', 'noopener,noreferrer')
        }
        poll115OAuthStatus(accountId, data.state, authorizationId)
        return
      }
      if (typeof data !== 'string' && data.auth_url) {
        if (accountId && authorizationId) {
          savePendingV115Authorization({ accountId, authorizationId })
        }
        window.location.href = data.auth_url
        return
      }
      ElMessage.error('授权服务未返回授权地址')
      cancelOnFailure()
    } catch (error) {
      if (runId !== oauthPollingRunId) return
      if (!isMessageBoxCancelError(error)) {
        onError(error, '获取 115 授权地址失败')
      }
      cancelOnFailure()
    }
  }

  const handleBaiduOAuth = async (accountId: number) => {
    const runId = oauthPollingRunId
    try {
      await ElMessageBox.confirm(
        '即将跳转到百度网盘授权页面，请在新页面完成授权后返回本页面。',
        '授权提示',
        {
          confirmButtonText: '前往授权',
          cancelButtonText: '取消',
          type: 'info',
        },
      )
      if (runId !== oauthPollingRunId) return

      const redirectUrl = window.location.href.split('?')[0]
      const url = await fetchBaiduOAuthURL(http, {
        account_id: accountId,
        redirect_url: redirectUrl,
      })
      if (runId !== oauthPollingRunId) return

      if (url) {
        window.location.href = url
      } else {
        ElMessage.error('授权服务未返回授权地址')
      }
    } catch (error) {
      if (runId !== oauthPollingRunId) return
      if (!isMessageBoxCancelError(error)) {
        onError(error, '获取百度网盘授权地址失败')
      }
    }
  }

  const handleAuthorize = async (row: CloudAccount) => {
    if (!isAuthorizableSource(row.source_type)) {
      ElMessage.error('不支持该网盘类型的授权')
      return
    }
    await cancelActiveAuthorizationFlow()
    if (row.source_type === '115') {
      authorizationFlowBusy.value = true
      selectedV115AuthorizationId.value = null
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
    await cancelActiveAuthorizationFlow()
    selectedV115AuthorizationAccount.value = row
    showV115AuthorizationChangeDialog.value = true
  }

  const prepareV115AuthorizationChange = async (payload: V115CreatePayload) => {
    const account = selectedV115AuthorizationAccount.value
    if (!account) return
    authorizationFlowBusy.value = true
    const runId = oauthPollingRunId

    try {
      const { authorization_id: authorizationId } = await prepareAccountAuthorization(http, {
        account_id: account.id,
        source_type: account.source_type,
        confirmed: true,
        ...payload,
      })
      if (runId !== oauthPollingRunId) {
        void cancelAndClearPendingAuthorization(account.id, authorizationId)
        return
      }

      savePendingV115Authorization({ accountId: account.id, authorizationId })
      selectedV115AuthorizationId.value = authorizationId
      if (payload.auth_provider === 'official_pkce') {
        selectedV115Account.value = account
        showV115AuthDialog.value = true
        return
      }
      await handle115OAuth(account.id, authorizationId, false)
    } catch (error) {
      if (runId !== oauthPollingRunId) return
      authorizationFlowBusy.value = false
      onError(error, '准备更换授权失败')
    }
  }

  const confirmOAuth = async (
    source: string,
    accountId: number,
    tokenData: string,
    payload: Record<string, string> = {},
  ): Promise<void> => {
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
      const message = result.message?.trim()
        ? `${result.message.trim()}，2 秒后将自动刷新页面`
        : '授权成功，2 秒后将自动刷新页面'
      if (result.warnings.length)
        ElMessage.warning({ message: [message, ...result.warnings].join('；'), duration: 2000 })
      else ElMessage.success({ message, duration: 2000 })
      oauthRedirectTimer = window.setTimeout(() => {
        oauthRedirectTimer = null
        const hash = window.location.hash
        const cleanHash = hash.split('?')[0]
        window.location.href = window.location.origin + cleanHash
      }, 2000)
    } catch (error) {
      if (payload.authorization_id) {
        void cancelAndClearPendingAuthorization(accountId, payload.authorization_id)
      }
      onError(error, '授权确认失败')
    }
  }

  const checkOAuthCallback = async () => {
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

    if (
      pendingRedirectAuthorization &&
      (pendingRedirectAuthorization.authorizationId !== callbackAuthorizationId ||
        (accountId &&
          (!hasValidCallbackAccountId ||
            pendingRedirectAuthorization.accountId !== callbackAccountId)))
    ) {
      await cancelAndClearPendingAuthorization(
        pendingRedirectAuthorization.accountId,
        pendingRedirectAuthorization.authorizationId,
      )
      return
    }

    if (hasValidCallbackAccountId && hasCallbackData) {
      const payload = Object.fromEntries(urlParams.entries())
      await confirmOAuth(source, callbackAccountId, tokenData || '', payload)
      return
    }

    if (pendingRedirectAuthorization) {
      await cancelAndClearPendingAuthorization(
        pendingRedirectAuthorization.accountId,
        pendingRedirectAuthorization.authorizationId,
      )
    }
  }

  const cleanup = () => {
    const qrAccountId = selectedV115Account.value?.id
    const qrAuthorizationId = selectedV115AuthorizationId.value
    const oauthContext = oauthPollingContext
    stopOAuthPolling()
    if (oauthRedirectTimer !== null) {
      window.clearTimeout(oauthRedirectTimer)
      oauthRedirectTimer = null
    }
    oauthPollingContext = null
    selectedV115AuthorizationId.value = null
    authorizationFlowBusy.value = false
    if (oauthContext?.authorizationId) {
      void cancelAndClearPendingAuthorization(oauthContext.accountId, oauthContext.authorizationId)
    }
    if (qrAccountId && qrAuthorizationId && qrAuthorizationId !== oauthContext?.authorizationId) {
      void cancelAndClearPendingAuthorization(qrAccountId, qrAuthorizationId)
    }
  }

  onScopeDispose(cleanup)

  return {
    selectedV115Account,
    showV115AuthDialog,
    selectedV115AuthorizationId,
    selectedV115AuthorizationAccount,
    showV115AuthorizationChangeDialog,
    authorizationFlowBusy,
    isAuthorizableSource,
    handleAuthorize,
    handleChangeAuthorization,
    prepareV115AuthorizationChange,
    checkOAuthCallback,
    cancelActiveAuthorizationFlow,
    cleanup,
  }
}
