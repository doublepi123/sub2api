import { beforeEach, describe, expect, it, vi } from 'vitest'

const {
  generateAuthUrlMock,
  exchangeCodeMock,
  showErrorMock,
  showInfoMock
} = vi.hoisted(() => ({
  generateAuthUrlMock: vi.fn(),
  exchangeCodeMock: vi.fn(),
  showErrorMock: vi.fn(),
  showInfoMock: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    kiro: {
      generateAuthUrl: generateAuthUrlMock,
      exchangeCode: exchangeCodeMock
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: showErrorMock,
    showInfo: showInfoMock
  })
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key })
}))

import { useKiroOAuth } from '../useKiroOAuth'

describe('useKiroOAuth organization Portal login', () => {
  beforeEach(() => {
    generateAuthUrlMock.mockReset().mockResolvedValue({
      auth_url: 'https://app.kiro.dev/signin?portal=1',
      session_id: 'portal-session',
      state: 'portal-state'
    })
    exchangeCodeMock.mockReset()
    showErrorMock.mockReset()
    showInfoMock.mockReset()
  })

  it('starts with either a trimmed work email or a trimmed Start URL', async () => {
    const emailLogin = useKiroOAuth()
    await emailLogin.generateAuthUrl(12, 'eu-central-1', 'organization', {
      email: '  person@example.com  '
    })
    expect(generateAuthUrlMock).toHaveBeenLastCalledWith({
      proxy_id: 12,
      region: 'eu-central-1',
      auth_method: 'organization',
      email: 'person@example.com'
    })

    const startUrlLogin = useKiroOAuth()
    await startUrlLogin.generateAuthUrl(null, 'us-east-1', 'organization', {
      startUrl: '  https://example.awsapps.com/start  '
    })
    expect(generateAuthUrlMock).toHaveBeenLastCalledWith({
      region: 'us-east-1',
      auth_method: 'organization',
      start_url: 'https://example.awsapps.com/start'
    })
  })

  it('keeps the same session and forwards full callbacks through both legs', async () => {
    const oauth = useKiroOAuth()
    await oauth.generateAuthUrl(12, 'us-east-1', 'organization', { email: 'person@example.com' })
    const originalSessionId = oauth.sessionId.value
    const firstCallback = 'http://localhost:3128/signin/callback?login_option=awsidc&issuer_url=https%3A%2F%2Fexample.awsapps.com%2Fstart'
    const secondCallback = 'http://localhost:3128/oauth/callback?code=final-code&state=leg-2-state'

    exchangeCodeMock.mockResolvedValueOnce({
      session_id: originalSessionId,
      authorization_url: 'https://oidc.example.com/authorize?leg=2'
    })
    const firstResult = await oauth.exchangeAuthCode({
      callbackUrl: firstCallback,
      sessionId: originalSessionId,
      proxyId: 12
    })

    expect(firstResult?.authorization_url).toBe('https://oidc.example.com/authorize?leg=2')
    expect(exchangeCodeMock).toHaveBeenNthCalledWith(1, {
      session_id: originalSessionId,
      callback_url: firstCallback,
      proxy_id: 12
    })
    expect(exchangeCodeMock.mock.calls[0]?.[0]).not.toHaveProperty('code')
    expect(exchangeCodeMock.mock.calls[0]?.[0]).not.toHaveProperty('state')
    expect(oauth.authUrl.value).toBe('https://oidc.example.com/authorize?leg=2')
    expect(oauth.sessionId.value).toBe(originalSessionId)
    expect(oauth.isSecondLeg.value).toBe(true)
    expect(showInfoMock).toHaveBeenCalledWith('admin.accounts.oauth.kiroOrganization.secondLegReady')

    exchangeCodeMock.mockResolvedValueOnce({
      access_token: 'new-access',
      refresh_token: 'new-refresh',
      expires_at: '2026-12-18T05:00:00Z',
      auth_method: 'awsidc',
      provider: 'Enterprise',
      client_id: 'new-client',
      client_secret: 'new-secret',
      region: 'eu-west-1',
      start_url: 'https://example.awsapps.com/start'
    })
    const finalResult = await oauth.exchangeAuthCode({
      callbackUrl: secondCallback,
      sessionId: originalSessionId,
      proxyId: 12
    })

    expect(exchangeCodeMock).toHaveBeenNthCalledWith(2, {
      session_id: originalSessionId,
      callback_url: secondCallback,
      proxy_id: 12
    })
    expect(oauth.sessionId.value).toBe(originalSessionId)
    expect(oauth.buildCredentials(finalResult!)).toEqual({
      auth_method: 'awsidc',
      region: 'eu-west-1',
      access_token: 'new-access',
      refresh_token: 'new-refresh',
      expires_at: '2026-12-18T05:00:00Z',
      client_id: 'new-client',
      client_secret: 'new-secret',
      start_url: 'https://example.awsapps.com/start',
      provider: 'Enterprise'
    })
  })

  it('builds external IdP credentials without borrowing stale identity fields', () => {
    const oauth = useKiroOAuth()
    const credentials = oauth.buildCredentials({
      access_token: 'new-access',
      refresh_token: 'new-refresh',
      auth_method: 'external_idp',
      provider: 'Okta',
      client_id: 'new-client',
      token_endpoint: 'https://example.okta.com/oauth2/v1/token',
      issuer_url: 'https://example.okta.com',
      scopes: 'openid offline_access',
      email: 'new-person@example.com',
      region: 'us-east-1'
    })

    expect(credentials).toEqual({
      auth_method: 'external_idp',
      region: 'us-east-1',
      access_token: 'new-access',
      refresh_token: 'new-refresh',
      client_id: 'new-client',
      token_endpoint: 'https://example.okta.com/oauth2/v1/token',
      issuer_url: 'https://example.okta.com',
      scopes: 'openid offline_access',
      provider: 'Okta',
      email: 'new-person@example.com'
    })
    for (const staleField of ['client_secret', 'start_url', 'profile_arn']) {
      expect(credentials).not.toHaveProperty(staleField)
    }
  })

  it('retains the legacy social code/state completion contract', async () => {
    const oauth = useKiroOAuth()
    exchangeCodeMock.mockResolvedValue({ auth_method: 'social', refresh_token: 'refresh' })
    await oauth.exchangeAuthCode({
      code: 'social-code',
      state: 'social-state',
      sessionId: 'social-session'
    })
    expect(exchangeCodeMock).toHaveBeenCalledWith({
      session_id: 'social-session',
      code: 'social-code',
      state: 'social-state'
    })
    expect(oauth.isSecondLeg.value).toBe(false)
  })
})
