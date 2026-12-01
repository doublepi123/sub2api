import { apiClient } from '../client'

export interface KiroAuthUrlRequest {
  proxy_id?: number | null
  region?: string
  auth_method?: 'idc' | 'social'
}

export interface KiroAuthUrlResponse {
  auth_url: string
  session_id: string
  state: string
}

export interface KiroExchangeCodeRequest {
  session_id: string
  code: string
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
}

export async function generateAuthUrl(payload: KiroAuthUrlRequest): Promise<KiroAuthUrlResponse> {
  const { data } = await apiClient.post<KiroAuthUrlResponse>('/admin/kiro/oauth/auth-url', payload)
  return data
}

export async function exchangeCode(payload: KiroExchangeCodeRequest): Promise<KiroTokenInfo> {
  const { data } = await apiClient.post<KiroTokenInfo>('/admin/kiro/oauth/exchange-code', payload)
  return data
}

export default { generateAuthUrl, exchangeCode }
