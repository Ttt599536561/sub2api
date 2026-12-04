import { defineComponent, nextTick, onUnmounted, type Component } from 'vue'
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { routerKey } from 'vue-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useAuthStore } from '@/stores/auth'
import router from '@/router'

const unmounted = vi.hoisted(() => vi.fn())
vi.mock('@/views/admin/AccountsView.vue', () => ({
  default: defineComponent({
    setup() { onUnmounted(unmounted) },
    template: '<div>Private account · 50.0%</div>',
  }),
}))

const admin = { id: 1, role: 'admin' } as const
const recheck = vi.fn()
let wrapper: ReturnType<typeof mount>

async function mountAccountRoute() {
  const pinia = createPinia()
  setActivePinia(pinia)
  const auth = useAuthStore()
  auth.$patch({ user: admin, token: 'access-a' })
  const record = router.getRoutes().find(route => route.name === 'AdminAccounts')!
  const load = record.components!.default as () => Promise<{ default: Component }>
  wrapper = mount((await load()).default, {
    global: { plugins: [pinia], provide: { [routerKey as symbol]: { go: recheck } } },
  })
}

async function storageEvent(key: string | null) {
  window.dispatchEvent(new StorageEvent('storage', { key, storageArea: localStorage }))
  await nextTick()
}

beforeEach(() => {
  vi.clearAllMocks()
  localStorage.setItem('auth_session_id', 'session-a')
  localStorage.setItem('auth_token', 'access-a')
  localStorage.setItem('auth_user', JSON.stringify(admin))
})
afterEach(() => { wrapper?.unmount(); localStorage.clear() })

describe('account management session ownership', () => {
  it.each(['logout', 'other admin', 'lost admin role', 'same admin, new login'])(
    'discards the old view and rechecks route access after %s in another tab', async (change) => {
      await mountAccountRoute()
      expect(wrapper.text()).toContain('50.0%')
      if (change === 'logout') localStorage.clear()
      if (change === 'other admin') localStorage.setItem('auth_user', JSON.stringify({ ...admin, id: 2 }))
      if (change === 'lost admin role') localStorage.setItem('auth_user', JSON.stringify({ ...admin, role: 'user' }))
      if (change === 'same admin, new login') localStorage.setItem('auth_session_id', 'session-b')
      await storageEvent(change === 'logout' ? null : change === 'same admin, new login' ? 'auth_session_id' : 'auth_user')
      await storageEvent('auth_token')
      expect(wrapper.text()).not.toContain('Private account')
      expect(unmounted).toHaveBeenCalledOnce()
      expect(recheck.mock.calls).toEqual([[0]])
    },
  )

  it('keeps the page on token rotation and same-user profile updates', async () => {
    await mountAccountRoute()
    localStorage.setItem('auth_token', 'rotated')
    localStorage.setItem('auth_user', JSON.stringify({ ...admin, username: 'updated' }))
    await storageEvent('auth_token')
    await storageEvent('auth_user')
    expect(wrapper.text()).toContain('50.0%')
    expect(recheck).not.toHaveBeenCalled()
  })
})
