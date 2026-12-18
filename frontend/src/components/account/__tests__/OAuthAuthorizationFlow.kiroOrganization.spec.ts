import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

import OAuthAuthorizationFlow from '../OAuthAuthorizationFlow.vue'

describe('OAuthAuthorizationFlow Kiro organization callbacks', () => {
  it('preserves full callback URLs and clears leg 1 when the leg-2 URL arrives', async () => {
    const wrapper = mount(OAuthAuthorizationFlow, {
      props: {
        addMethod: 'oauth',
        platform: 'kiro',
        textScope: 'kiroOrganization',
        preserveCallbackUrl: true,
        authUrl: 'https://app.kiro.dev/signin?leg=1',
        statusMessage: ''
      },
      global: { stubs: { Icon: true } }
    })
    const input = wrapper.get<HTMLTextAreaElement>('textarea')
    const firstCallback = 'http://localhost:3128/signin/callback?login_option=external_idp&issuer_url=https%3A%2F%2Fexample.okta.com'
    await input.setValue(firstCallback)
    expect(input.element.value).toBe(firstCallback)
    expect(wrapper.get('[data-testid="open-portal-authorization-url"]').attributes('href'))
      .toBe('https://app.kiro.dev/signin?leg=1')

    await wrapper.setProps({
      authUrl: 'https://example.okta.com/authorize?leg=2',
      statusMessage: 'admin.accounts.oauth.kiroOrganization.secondLegNotice'
    })
    expect(input.element.value).toBe('')
    expect(wrapper.get('[data-testid="open-portal-authorization-url"]').attributes('href'))
      .toBe('https://example.okta.com/authorize?leg=2')
    expect(wrapper.get('[data-testid="oauth-flow-status"]').text())
      .toContain('admin.accounts.oauth.kiroOrganization.secondLegNotice')

    const finalCallback = 'http://localhost:3128/oauth/callback?code=final-code&state=final-state'
    await input.setValue(finalCallback)
    expect(input.element.value).toBe(finalCallback)
  })
})
