import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { adminAPI } from '@/api/admin'
import type { KiroTokenInfo } from '@/api/admin/kiro'
import { extractI18nErrorMessage } from '@/utils/apiError'

export function useKiroOAuth() {
  const appStore = useAppStore()
  const { t } = useI18n()

  const authUrl = ref('')
  const sessionId = ref('')
  const state = ref('')
  const loading = ref(false)
  const error = ref('')

  const resetState = () => {
    authUrl.value = ''
    sessionId.value = ''
    state.value = ''
    loading.value = false
    error.value = ''
  }

  const generateAuthUrl = async (
    proxyId?: number | null,
    region?: string,
    authMethod?: 'idc' | 'social'
  ): Promise<boolean> => {
    loading.value = true
    authUrl.value = ''
    sessionId.value = ''
    state.value = ''
    error.value = ''
    try {
      const payload: Record<string, unknown> = {}
      if (proxyId) payload.proxy_id = proxyId
      if (region?.trim()) payload.region = region.trim()
      if (authMethod) payload.auth_method = authMethod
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
    code: string
    sessionId: string
    state?: string
    proxyId?: number | null
  }): Promise<KiroTokenInfo | null> => {
    const code = params.code?.trim()
    if (!code || !params.sessionId) {
      error.value = t('admin.accounts.oauth.kiro.missingExchangeParams')
      appStore.showError(error.value)
      return null
    }
    loading.value = true
    error.value = ''
    try {
      const payload: Record<string, unknown> = {
        session_id: params.sessionId,
        code
      }
      if (params.state?.trim()) payload.state = params.state.trim()
      if (params.proxyId) payload.proxy_id = params.proxyId
      return await adminAPI.kiro.exchangeCode(payload as any)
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
    const social = tokenInfo.auth_method === 'social'
    const credentials: Record<string, unknown> = {
      auth_method: social ? 'social' : 'idc',
      refresh_token: tokenInfo.refresh_token,
      region: tokenInfo.region || 'us-east-1'
    }
    if (!social) {
      credentials.client_id = tokenInfo.client_id
      credentials.client_secret = tokenInfo.client_secret
      if (tokenInfo.client_secret_expires_at) credentials.client_secret_expires_at = tokenInfo.client_secret_expires_at
    }
    if (tokenInfo.access_token) credentials.access_token = tokenInfo.access_token
    if (tokenInfo.expires_at) credentials.expires_at = tokenInfo.expires_at
    if (tokenInfo.profile_arn) credentials.profile_arn = tokenInfo.profile_arn
    return credentials
  }

  return { authUrl, sessionId, state, loading, error, resetState, generateAuthUrl, exchangeAuthCode, buildCredentials }
}
