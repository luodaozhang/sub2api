import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'

import AccountsView from '../AccountsView.vue'

const {
  listAccounts,
  listWithEtag,
  getBatchTodayStats,
  getAllProxies,
  getAllGroups
} = vi.hoisted(() => ({
  listAccounts: vi.fn(),
  listWithEtag: vi.fn(),
  getBatchTodayStats: vi.fn(),
  getAllProxies: vi.fn(),
  getAllGroups: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list: listAccounts,
      listWithEtag,
      getBatchTodayStats,
      getUpstreamBillingProbeSettings: vi.fn().mockResolvedValue({ enabled: true, interval_minutes: 30 }),
      getAvailableModels: vi.fn().mockResolvedValue([{ id: 'gpt-5.4', display_name: 'GPT-5.4' }]),
      delete: vi.fn(),
      batchClearError: vi.fn(),
      batchRefresh: vi.fn(),
      toggleSchedulable: vi.fn()
    },
    proxies: { getAllWithCount: getAllProxies },
    groups: { getAll: getAllGroups }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn() })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ token: 'test-token' })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

const AccountTestModalStub = defineComponent({
  name: 'AccountTestModal',
  emits: ['close', 'tested'],
  template: '<div class="account-test-modal-stub" />'
})

const mountView = () =>
  mount(AccountsView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: {
          template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
        },
        DataTable: {
          props: ['data', 'columns', 'loading'],
          template: `<div>
            <div v-for="(row, idx) in (data || [])" :key="idx" :data-account-id="row.id">
              <slot name="cell-platform_type" :row="row" />
            </div>
          </div>`
        },
        Pagination: true,
        ConfirmDialog: true,
        AccountTableActions: { template: '<div><slot name="beforeCreate" /><slot name="after" /></div>' },
        AccountTableFilters: { template: '<div></div>' },
        AccountBulkActionsBar: true,
        AccountActionMenu: true,
        ImportDataModal: true,
        ReAuthAccountModal: true,
        AccountTestModal: AccountTestModalStub,
        AccountStatsModal: true,
        ScheduledTestsPanel: true,
        SyncFromCrsModal: true,
        TempUnschedStatusModal: true,
        ErrorPassthroughRulesModal: true,
        TLSFingerprintProfilesModal: true,
        CreateAccountModal: true,
        EditAccountModal: true,
        BulkEditAccountModal: true,
        PlatformTypeBadge: true,
        AccountCapacityCell: true,
        AccountStatusIndicator: true,
        AccountTodayStatsCell: true,
        AccountGroupsCell: true,
        AccountUsageCell: true,
        Icon: true
      }
    }
  })

describe('admin AccountsView — Codex 降智状态徽章与测试刷新', () => {
  beforeEach(() => {
    localStorage.clear()
    for (const fn of [listAccounts, listWithEtag, getBatchTodayStats, getAllProxies, getAllGroups]) {
      fn.mockReset()
    }
    listWithEtag.mockResolvedValue({ notModified: true, etag: null, data: null })
    getBatchTodayStats.mockResolvedValue({ stats: {} })
    getAllProxies.mockResolvedValue([])
    getAllGroups.mockResolvedValue([])
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('在账号列表正确展示满血/已降智徽章，并在测试完成后触发列表刷新', async () => {
    listAccounts.mockResolvedValue({
      items: [
        {
          id: 24,
          name: 'codex-wgl01',
          platform: 'openai',
          type: 'oauth',
          extra: {
            codex_degrade_verdict: 'degraded',
            codex_degrade_model: 'gpt-6.3-astra',
            codex_degrade_source: 'active_test',
            codex_degrade_checked_at: '2026-12-21T10:00:00Z'
          }
        },
        {
          id: 26,
          name: 'htn01',
          platform: 'openai',
          type: 'oauth',
          extra: {
            codex_degrade_verdict: 'ok',
            codex_degrade_model: 'gpt-6.3-astra',
            codex_safety_buffering_faster_model: 'gpt-6-luna',
            codex_degrade_checked_at: '2026-12-21T10:00:00Z'
          }
        },
        {
          id: 100,
          name: 'shadow-acc',
          platform: 'openai',
          type: 'oauth',
          parent_account_id: 24,
          extra: {
            codex_degrade_verdict: 'degraded'
          }
        }
      ],
      total: 3,
      page: 1,
      page_size: 20,
      pages: 1
    })

    const wrapper = mountView()
    await flushPromises()

    const row24 = wrapper.find('[data-account-id="24"]')
    const row26 = wrapper.find('[data-account-id="26"]')
    const row100 = wrapper.find('[data-account-id="100"]')

    expect(row24.text()).toContain('admin.accounts.openai.degradeDegraded')
    expect(row26.text()).toContain('admin.accounts.openai.degradeFull')
    expect(row100.text()).not.toContain('admin.accounts.openai.degradeDegraded')

    const initialListCalls = listAccounts.mock.calls.length
    wrapper.findComponent(AccountTestModalStub).vm.$emit('tested')
    await flushPromises()
    expect(listAccounts.mock.calls.length).toBeGreaterThan(initialListCalls)
  })
})
