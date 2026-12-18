const KIRO_BUILDER_ID_START_URL = 'https://view.awsapps.com/start'

type KiroCredentials = Record<string, unknown> | undefined

function nonEmptyString(value: unknown): value is string {
  return typeof value === 'string' && value.trim() !== ''
}

/** Identify Portal organization credentials, including legacy AWS IdC records. */
export function isKiroOrganizationCredentials(credentials: KiroCredentials): boolean {
  if (!credentials) return false
  const method = typeof credentials.auth_method === 'string'
    ? credentials.auth_method.trim().toLowerCase()
    : ''
  if (method === 'organization' || method === 'external_idp' || method === 'awsidc') return true
  if (nonEmptyString(credentials.issuer_url) || nonEmptyString(credentials.token_endpoint)) return true

  if (!nonEmptyString(credentials.start_url)) return false
  const provider = typeof credentials.provider === 'string'
    ? credentials.provider.trim().toLowerCase()
    : ''
  // Portal AWS IdC used to be stored as idc. New Builder ID responses also
  // include the default Start URL, so provider/start URL must both be considered.
  return provider === 'enterprise' || credentials.start_url.trim() !== KIRO_BUILDER_ID_START_URL
}

export function isKiroExternalIdpCredentials(credentials: KiroCredentials): boolean {
  if (!credentials) return false
  const method = typeof credentials.auth_method === 'string'
    ? credentials.auth_method.trim().toLowerCase()
    : ''
  return method === 'external_idp' || nonEmptyString(credentials.issuer_url) || nonEmptyString(credentials.token_endpoint)
}
