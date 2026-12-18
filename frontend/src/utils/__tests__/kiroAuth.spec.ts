import { describe, expect, it } from 'vitest'
import { isKiroExternalIdpCredentials, isKiroOrganizationCredentials } from '../kiroAuth'

describe('Kiro credential classification', () => {
  it('does not treat a Builder ID default Start URL as an organization login', () => {
    expect(isKiroOrganizationCredentials({
      auth_method: 'idc',
      provider: 'BuilderId',
      start_url: 'https://view.awsapps.com/start'
    })).toBe(false)
  })

  it('recognizes legacy AWS organization credentials stored as idc + Enterprise', () => {
    const credentials = {
      auth_method: 'idc',
      provider: 'Enterprise',
      start_url: 'https://example.awsapps.com/start'
    }
    expect(isKiroOrganizationCredentials(credentials)).toBe(true)
    expect(isKiroExternalIdpCredentials(credentials)).toBe(false)
  })

  it('recognizes external IdP and awsidc results without confusing social accounts', () => {
    expect(isKiroOrganizationCredentials({ auth_method: 'awsidc' })).toBe(true)
    expect(isKiroExternalIdpCredentials({
      auth_method: 'external_idp',
      issuer_url: 'https://example.okta.com'
    })).toBe(true)
    expect(isKiroOrganizationCredentials({ auth_method: 'social' })).toBe(false)
  })
})
