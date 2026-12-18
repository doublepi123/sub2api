import { apiClient } from '../client'

export type KiroAuthMethod = 'idc' | 'social' | 'organization'

export interface KiroAuthUrlRequest {
  proxy_id?: number | null
  region?: string
  auth_method?: KiroAuthMethod
  /** Organization Portal sign-in identifier. Send either email or start_url. */
  email?: string
  start_url?: string
}

export interface KiroAuthUrlResponse {
  auth_url: string
  session_id: string
  state: string
}

export interface KiroExchangeCodeRequest {
  session_id: string
  /** Legacy Builder ID/social completion. */
  code?: string
  /** Full Portal callback URL, including organization leg 1 and leg 2 callbacks. */
  callback_url?: string
  state?: string
  proxy_id?: number | null
}

export interface KiroTokenInfo {
  access_token?: string
  refresh_token?: string
  expires_in?: number
  expires_at?: string
  client_id?: string
  client_secret?: string
  client_secret_expires_at?: string
  region?: string
  profile_arn?: string
  auth_method?: string
  token_endpoint?: string
  issuer_url?: string
  scopes?: string
  start_url?: string
  provider?: string
  email?: string
}

export interface KiroExchangeCodeResponse extends KiroTokenInfo {
  /** Organization leg 1 needs another browser authorization using the same session. */
  authorization_url?: string
  session_id?: string
}

export async function generateAuthUrl(payload: KiroAuthUrlRequest): Promise<KiroAuthUrlResponse> {
  const { data } = await apiClient.post<KiroAuthUrlResponse>('/admin/kiro/oauth/auth-url', payload)
  return data
}

export async function exchangeCode(payload: KiroExchangeCodeRequest): Promise<KiroExchangeCodeResponse> {
  const { data } = await apiClient.post<KiroExchangeCodeResponse>('/admin/kiro/oauth/exchange-code', payload)
  return data
}

export default { generateAuthUrl, exchangeCode }
