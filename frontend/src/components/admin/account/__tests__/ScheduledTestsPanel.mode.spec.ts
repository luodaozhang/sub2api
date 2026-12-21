import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, shallowMount } from '@vue/test-utils'
import ScheduledTestsPanel from '../ScheduledTestsPanel.vue'

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key })
}))
enableAutoUnmount(afterEach)

const { listByAccount, createPlan, updatePlan, showSuccess, showError } = vi.hoisted(() => ({
  listByAccount: vi.fn(),
  createPlan: vi.fn(),
  updatePlan: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    scheduledTests: {
      listByAccount,
      create: createPlan,
      update: updatePlan,
      listResults: vi.fn().mockResolvedValue([]),
      delete: vi.fn()
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess, showError })
}))

describe('ScheduledTestsPanel degrade mode', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    listByAccount.mockResolvedValue([
      {
        id: 1,
        account_id: 24,
        model_id: 'gpt-6.3-astra',
        test_mode: 'degrade',
        cron_expression: '*/30 * * * *',
        enabled: true,
        max_results: 100,
        auto_recover: false,
        last_run_at: null,
        next_run_at: null,
        created_at: '2026-12-21T10:00:00Z',
        updated_at: '2026-12-21T10:00:00Z'
      }
    ])
    createPlan.mockResolvedValue({ id: 2 })
    updatePlan.mockResolvedValue({ id: 1, test_mode: 'default', model_id: 'gpt-5.4' })
  })

  it('locks flagship model gpt-6.3-astra and submits test_mode=degrade when creating a degrade plan', async () => {
    const wrapper = shallowMount(ScheduledTestsPanel, {
      props: {
        show: false,
        accountId: 24,
        modelOptions: [
          { value: 'gpt-5.4', label: 'GPT-5.4' },
          { value: 'gpt-6.3-astra', label: 'GPT-6.3 Astra' }
        ],
        supportsDegradeMode: true
      },
      global: { stubs: { BaseDialog: { template: '<div><slot /></div>' } } }
    })

    await wrapper.setProps({ show: true })
    await flushPromises()

    expect(wrapper.text()).toContain('admin.scheduledTests.testModeDegrade')

    const vm = wrapper.vm as any
    vm.newPlan.test_mode = 'degrade'
    await flushPromises()
    expect(vm.newPlan.model_id).toBe('gpt-6.3-astra')

    vm.newPlan.cron_expression = '*/30 * * * *'
    await vm.handleCreate()
    await flushPromises()

    expect(createPlan).toHaveBeenCalledWith(
      expect.objectContaining({
        account_id: 24,
        model_id: 'gpt-6.3-astra',
        test_mode: 'degrade',
        cron_expression: '*/30 * * * *'
      })
    )
  })

  it('resets test_mode and model_id when closing and reopening on a non-degrade account', async () => {
    const wrapper = shallowMount(ScheduledTestsPanel, {
      props: {
        show: true,
        accountId: 24,
        modelOptions: [{ value: 'gpt-6.3-astra', label: 'GPT-6.3 Astra' }],
        supportsDegradeMode: true
      },
      global: { stubs: { BaseDialog: { template: '<div><slot /></div>' } } }
    })
    await flushPromises()

    const vm = wrapper.vm as any
    vm.newPlan.test_mode = 'degrade'
    await flushPromises()
    expect(vm.newPlan.model_id).toBe('gpt-6.3-astra')

    await wrapper.setProps({ show: false })
    await flushPromises()
    await wrapper.setProps({
      show: true,
      accountId: 99,
      modelOptions: [{ value: 'claude-sonnet-4-5', label: 'Claude Sonnet' }],
      supportsDegradeMode: false
    })
    await flushPromises()

    expect(vm.newPlan.test_mode).toBe('default')
    expect(vm.newPlan.model_id).toBe('')
  })
})
