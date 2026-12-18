<template>
  <div
    class="rounded-lg border border-cyan-200 bg-cyan-50/60 p-4 dark:border-cyan-800 dark:bg-cyan-950/20"
    :data-testid="`${idPrefix}-fields`"
  >
    <div class="mb-3 flex items-start justify-between gap-3">
      <div>
        <p class="text-sm font-medium text-gray-900 dark:text-white">
          {{ t('admin.accounts.kiro.organizationIdentifier') }}
        </p>
        <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.kiro.organizationIdentifierHint') }}
        </p>
      </div>
      <span class="rounded-full bg-cyan-100 px-2 py-0.5 text-[11px] font-medium text-cyan-800 dark:bg-cyan-900/50 dark:text-cyan-200">
        {{ t('admin.accounts.kiro.organization') }}
      </span>
    </div>

    <div class="mb-3 grid grid-cols-2 rounded-lg bg-white p-1 shadow-sm dark:bg-dark-700">
      <button
        type="button"
        :data-testid="`${idPrefix}-method-email`"
        :disabled="disabled"
        :aria-pressed="inputMethod === 'email'"
        class="rounded-md px-3 py-2 text-sm font-medium transition-colors"
        :class="inputMethod === 'email'
          ? 'bg-cyan-600 text-white shadow-sm'
          : 'text-gray-600 hover:text-gray-900 dark:text-gray-300 dark:hover:text-white'"
        @click="emit('update:inputMethod', 'email')"
      >
        {{ t('admin.accounts.kiro.organizationEmail') }}
      </button>
      <button
        type="button"
        :data-testid="`${idPrefix}-method-start-url`"
        :disabled="disabled"
        :aria-pressed="inputMethod === 'start_url'"
        class="rounded-md px-3 py-2 text-sm font-medium transition-colors"
        :class="inputMethod === 'start_url'
          ? 'bg-cyan-600 text-white shadow-sm'
          : 'text-gray-600 hover:text-gray-900 dark:text-gray-300 dark:hover:text-white'"
        @click="emit('update:inputMethod', 'start_url')"
      >
        {{ t('admin.accounts.kiro.organizationStartUrl') }}
      </button>
    </div>

    <label v-if="inputMethod === 'email'" :for="`${idPrefix}-email`" class="input-label">
      {{ t('admin.accounts.kiro.organizationEmail') }}
    </label>
    <input
      v-if="inputMethod === 'email'"
      :id="`${idPrefix}-email`"
      :value="email"
      :disabled="disabled"
      :data-testid="`${idPrefix}-email`"
      type="email"
      autocomplete="username"
      class="input"
      :placeholder="t('admin.accounts.kiro.organizationEmailPlaceholder')"
      @input="emit('update:email', ($event.target as HTMLInputElement).value)"
    />

    <label v-else :for="`${idPrefix}-start-url`" class="input-label">
      {{ t('admin.accounts.kiro.organizationStartUrl') }}
    </label>
    <input
      v-if="inputMethod === 'start_url'"
      :id="`${idPrefix}-start-url`"
      :value="startUrl"
      :disabled="disabled"
      :data-testid="`${idPrefix}-start-url`"
      type="url"
      autocomplete="off"
      spellcheck="false"
      class="input font-mono text-sm"
      :placeholder="t('admin.accounts.kiro.organizationStartUrlPlaceholder')"
      @input="emit('update:startUrl', ($event.target as HTMLInputElement).value)"
    />
    <p class="input-hint mt-2">
      {{ t(inputMethod === 'email'
        ? 'admin.accounts.kiro.organizationEmailHint'
        : 'admin.accounts.kiro.organizationStartUrlHint') }}
    </p>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'

type KiroOrganizationInputMethod = 'email' | 'start_url'

withDefaults(defineProps<{
  inputMethod: KiroOrganizationInputMethod
  email: string
  startUrl: string
  disabled?: boolean
  idPrefix?: string
}>(), {
  disabled: false,
  idPrefix: 'kiro-organization'
})

const emit = defineEmits<{
  'update:inputMethod': [value: KiroOrganizationInputMethod]
  'update:email': [value: string]
  'update:startUrl': [value: string]
}>()

const { t } = useI18n()
</script>
