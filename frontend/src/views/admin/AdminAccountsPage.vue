<script setup lang="ts">
import { onBeforeMount, onBeforeUnmount, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { getAuthSessionID } from '@/api/authSession'
import { useAuthStore } from '@/stores/auth'
import AccountsView from './AccountsView.vue'

const auth = useAuthStore()
const router = useRouter()
const ownerID = auth.user?.id
const ownerSession = auth.sessionRevision
const showAccounts = ref(true)

function hasStoredAdminSession(): boolean {
  try {
    const stored = JSON.parse(localStorage.getItem('auth_user') || 'null')
    return !!localStorage.getItem('auth_token') && stored?.role === 'admin' &&
      stored.id === ownerID && getAuthSessionID() === ownerSession
  } catch {
    return false
  }
}

function checkSession() {
  if (!showAccounts.value) return
  if (auth.isAuthenticated && auth.isAdmin && auth.user?.id === ownerID &&
      auth.sessionRevision === ownerSession && hasStoredAdminSession()) return

  // Unmount account rows, dialogs and pending requests while the router
  // bootstraps from the new session. Leave the other tab's credentials intact.
  showAccounts.value = false
  router.go(0)
}

function onStorage(event: StorageEvent) {
  if (event.storageArea && event.storageArea !== localStorage) return
  if (event.key === null || ['auth_session_id', 'auth_user', 'auth_token'].includes(event.key)) checkSession()
}

watch([() => auth.user?.id, () => auth.isAdmin, () => auth.isAuthenticated, () => auth.sessionRevision], checkSession)
onBeforeMount(() => {
  window.addEventListener('storage', onStorage)
  window.addEventListener('pageshow', checkSession)
  checkSession()
})
onBeforeUnmount(() => {
  window.removeEventListener('storage', onStorage)
  window.removeEventListener('pageshow', checkSession)
})
</script>

<template>
  <AccountsView v-if="showAccounts" />
</template>
