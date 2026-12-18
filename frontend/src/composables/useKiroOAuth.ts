import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { adminAPI } from '@/api/admin'
import type {
  KiroAuthMethod,
  KiroAuthUrlRequest,
  KiroExchangeCodeRequest,
  KiroExchangeCodeResponse,
  KiroTokenInfo
} from '@/api/admin/kiro'
import { extractI18nErrorMessage } from '@/utils/apiError'

export interface KiroOrganizationLogin {
  email?: string
  startUrl?: string
}

export function useKiroOAuth() {
  const appStore = useAppStore()
  const { t } = useI18n()

  const authUrl = ref('')
  const sessionId = ref('')
  const state = ref('')
  const loading = ref(false)
  const error = ref('')
  const isSecondLeg = ref(false)

  const resetState = () => {
    authUrl.value = ''
    sessionId.value = ''
    state.value = ''
    loading.value = false
    error.value = ''
    isSecondLeg.value = false
  }

  const generateAuthUrl = async (
    proxyId?: number | null,
    region?: string,
    authMethod?: KiroAuthMethod,
    organization?: KiroOrganizationLogin
  ): Promise<boolean> => {
    loading.value = true
    authUrl.value = ''
    sessionId.value = ''
    state.value = ''
    error.value = ''
    isSecondLeg.value = false
    try {
      const payload: KiroAuthUrlRequest = {}
      if (proxyId) payload.proxy_id = proxyId
      if (region?.trim()) payload.region = region.trim()
      if (authMethod) payload.auth_method = authMethod
      if (authMethod === 'organization') {
        const email = organization?.email?.trim()
        const startUrl = organization?.startUrl?.trim()
        if (email) payload.email = email
        if (startUrl) payload.start_url = startUrl
      }
      const response = await adminAPI.kiro.generateAuthUrl(payload)
      authUrl.value = response.auth_url
      sessionId.value = response.session_id
      state.value = response.state
      return true
    } catch (err: unknown) {
      error.value = extractI18nErrorMessage(
        err,
        t,
        'admin.accounts.oauth.kiro.errors',
        t('admin.accounts.oauth.kiro.failedToGenerateUrl')
      )
      appStore.showError(error.value)
      return false
    } finally {
      loading.value = false
    }
  }

  const exchangeAuthCode = async (params: {
    code?: string
    callbackUrl?: string
    sessionId: string
    state?: string
    proxyId?: number | null
  }): Promise<KiroExchangeCodeResponse | null> => {
    const code = params.code?.trim()
    const callbackUrl = params.callbackUrl?.trim()
    if ((!code && !callbackUrl) || !params.sessionId) {
      error.value = t('admin.accounts.oauth.kiro.missingExchangeParams')
      appStore.showError(error.value)
      return null
    }
    loading.value = true
    error.value = ''
    try {
      const payload: KiroExchangeCodeRequest = {
        session_id: params.sessionId
      }
      if (callbackUrl) {
        payload.callback_url = callbackUrl
      } else {
        payload.code = code
        if (params.state?.trim()) payload.state = params.state.trim()
      }
      if (params.proxyId) payload.proxy_id = params.proxyId
      const response = await adminAPI.kiro.exchangeCode(payload)
      const nextAuthorizationUrl = response.authorization_url?.trim()
      if (nextAuthorizationUrl) {
        // The backend keeps organization leg 2 in the original OAuth session.
        // Replace only the browser URL; never regenerate or replace sessionId.
        authUrl.value = nextAuthorizationUrl
        isSecondLeg.value = true
        appStore.showInfo(t('admin.accounts.oauth.kiroOrganization.secondLegReady'))
      }
      return response
    } catch (err: unknown) {
      error.value = extractI18nErrorMessage(
        err,
        t,
        'admin.accounts.oauth.kiro.errors',
        t('admin.accounts.oauth.kiro.failedToExchangeCode')
      )
      appStore.showError(error.value)
      return null
    } finally {
      loading.value = false
    }
  }

  const buildCredentials = (tokenInfo: KiroTokenInfo): Record<string, unknown> => {
    const credentials: Record<string, unknown> = {
      auth_method: tokenInfo.auth_method || 'idc',
      region: tokenInfo.region || 'us-east-1'
    }

    // Send only newly returned authentication values. The reauthorization API
    // retains unrelated account configuration and explicitly clears omitted
    // auth fields, preventing a previous identity or IdP from leaking into this login.
    const fields = [
      'access_token',
      'refresh_token',
      'expires_at',
      'client_id',
      'client_secret',
      'client_secret_expires_at',
      'profile_arn',
      'token_endpoint',
      'issuer_url',
      'scopes',
      'start_url',
      'provider',
      'email'
    ] as const
    for (const field of fields) {
      const value = tokenInfo[field]
      if (typeof value === 'string' && value.trim()) credentials[field] = value
    }
    return credentials
  }

  return {
    authUrl,
    sessionId,
    state,
    loading,
    error,
    isSecondLeg,
    resetState,
    generateAuthUrl,
    exchangeAuthCode,
    buildCredentials
  }
}
