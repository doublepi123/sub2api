import { defineComponent, ref } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const {
  generateAuthUrlMock,
  exchangeCodeMock,
  applyOAuthCredentialsMock,
  showErrorMock,
  showInfoMock,
  showSuccessMock
} = vi.hoisted(() => ({
  generateAuthUrlMock: vi.fn(),
  exchangeCodeMock: vi.fn(),
  applyOAuthCredentialsMock: vi.fn(),
  showErrorMock: vi.fn(),
  showInfoMock: vi.fn(),
  showSuccessMock: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    kiro: {
      generateAuthUrl: generateAuthUrlMock,
      exchangeCode: exchangeCodeMock
    },
    accounts: {
      applyOAuthCredentials: applyOAuthCredentialsMock
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: showErrorMock,
    showInfo: showInfoMock,
    showSuccess: showSuccessMock
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

import ReAuthAccountModal from '../ReAuthAccountModal.vue'

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: { show: Boolean },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

const OAuthAuthorizationFlowStub = defineComponent({
  name: 'OAuthAuthorizationFlow',
  props: {
    textScope: String,
    preserveCallbackUrl: Boolean,
    statusMessage: String
  },
  emits: ['generate-url'],
  setup(_props, { emit, expose }) {
    const authCode = ref('')
    const oauthState = ref('')
    const projectId = ref('')
    const sessionKey = ref('')
    const inputMethod = ref('manual')
    const reset = () => {
      authCode.value = ''
      oauthState.value = ''
    }
    expose({ authCode, oauthState, projectId, sessionKey, inputMethod, reset })
    return { authCode, generate: () => emit('generate-url') }
  },
  template: `
    <div>
      <button data-testid="generate-kiro-url" @click="generate">generate</button>
      <textarea v-model="authCode" data-testid="kiro-callback-input" />
    </div>
  `
})

function mountModal(account: Record<string, unknown>) {
  return mount(ReAuthAccountModal, {
    props: { show: true, account: account as any },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        OAuthAuthorizationFlow: OAuthAuthorizationFlowStub,
        Icon: true
      }
    }
  })
}

function buildAccount(credentials: Record<string, unknown>) {
  return {
    id: 41,
    name: 'Kiro organization',
    platform: 'kiro',
    type: 'oauth',
    credentials,
    proxy_id: 7,
    status: 'error'
  }
}

async function clickComplete(wrapper: ReturnType<typeof mountModal>) {
  const button = wrapper.findAll('button').find(candidate =>
    candidate.text() === 'admin.accounts.oauth.completeAuth'
  )
  expect(button).toBeDefined()
  await button!.trigger('click')
  await flushPromises()
}

describe('ReAuthAccountModal Kiro organization relogin', () => {
  beforeEach(() => {
    generateAuthUrlMock.mockReset().mockResolvedValue({
      auth_url: 'https://app.kiro.dev/signin?portal=1',
      session_id: 'organization-session',
      state: 'organization-state'
    })
    exchangeCodeMock.mockReset()
    applyOAuthCredentialsMock.mockReset()
    showErrorMock.mockReset()
    showInfoMock.mockReset()
    showSuccessMock.mockReset()
  })

  it('prefills legacy idc + Enterprise Start URL and uses organization Portal start', async () => {
    const wrapper = mountModal(buildAccount({
      auth_method: 'idc',
      provider: 'Enterprise',
      start_url: 'https://example.awsapps.com/start',
      region: 'eu-west-1'
    }))

    expect(wrapper.find('[data-testid="kiro-reauth-paste"]').exists()).toBe(false)
    expect(wrapper.get<HTMLInputElement>('[data-testid="kiro-reauth-organization-start-url"]').element.value)
      .toBe('https://example.awsapps.com/start')

    await wrapper.get('[data-testid="generate-kiro-url"]').trigger('click')
    await flushPromises()

    expect(generateAuthUrlMock).toHaveBeenCalledWith({
      proxy_id: 7,
      region: 'eu-west-1',
      auth_method: 'organization',
      start_url: 'https://example.awsapps.com/start'
    })
    const flow = wrapper.getComponent({ name: 'OAuthAuthorizationFlow' })
    expect(flow.props('textScope')).toBe('kiroOrganization')
    expect(flow.props('preserveCallbackUrl')).toBe(true)
  })

  it('submits only fresh identity fields after switching from AWS IdC to an external IdP', async () => {
    const oldAccount = buildAccount({
      auth_method: 'awsidc',
      provider: 'Enterprise',
      start_url: 'https://old.example.awsapps.com/start',
      client_id: 'old-client',
      client_secret: 'old-secret',
      token_endpoint: 'https://old-token.example.com',
      issuer_url: 'https://old-issuer.example.com',
      scopes: 'old-scope',
      profile_arn: 'old-profile',
      model_mapping: { model: 'kept-by-backend' },
      region: 'us-east-1'
    })
    applyOAuthCredentialsMock.mockResolvedValue(oldAccount)
    exchangeCodeMock.mockResolvedValue({
      access_token: 'new-access',
      refresh_token: 'new-refresh',
      auth_method: 'external_idp',
      provider: 'Okta',
      client_id: 'new-client',
      token_endpoint: 'https://example.okta.com/oauth2/v1/token',
      issuer_url: 'https://example.okta.com',
      email: 'new-person@example.com',
      region: 'eu-central-1'
    })
    const wrapper = mountModal(oldAccount)

    await wrapper.get('[data-testid="generate-kiro-url"]').trigger('click')
    await flushPromises()
    const callback = 'http://localhost:3128/oauth/callback?code=new-code&state=new-state'
    await wrapper.get('[data-testid="kiro-callback-input"]').setValue(callback)
    await clickComplete(wrapper)

    expect(exchangeCodeMock).toHaveBeenCalledWith({
      session_id: 'organization-session',
      callback_url: callback,
      proxy_id: 7
    })
    expect(applyOAuthCredentialsMock).toHaveBeenCalledTimes(1)
    const payload = applyOAuthCredentialsMock.mock.calls[0]?.[1]
    expect(payload).toEqual({
      type: 'oauth',
      credentials: {
        auth_method: 'external_idp',
        region: 'eu-central-1',
        access_token: 'new-access',
        refresh_token: 'new-refresh',
        client_id: 'new-client',
        token_endpoint: 'https://example.okta.com/oauth2/v1/token',
        issuer_url: 'https://example.okta.com',
        provider: 'Okta',
        email: 'new-person@example.com'
      }
    })
    for (const staleField of ['client_secret', 'start_url', 'scopes', 'profile_arn', 'model_mapping']) {
      expect(payload.credentials).not.toHaveProperty(staleField)
    }
  })
})
