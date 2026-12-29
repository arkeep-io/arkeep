// auth.ts — Authentication Pinia store.
//
// Security model:
//   - Access token (JWT, 15 min TTL): stored in memory only, never in
//     localStorage/sessionStorage. Lost on page refresh — handled by silent
//     refresh on app boot.
//   - Refresh token (7 day TTL): stored as httpOnly cookie by the server,
//     never accessible from JS. The browser sends it automatically with
//     requests to /api/v1/auth/refresh.
//
// Login flow:
//   1. POST /api/v1/auth/login  → receives { access_token, expires_in }
//   2. GET  /api/v1/users/me    → fetches user profile with the new token
//
// OIDC flow:
//   1. window.location.href = /api/v1/auth/oidc/login  (server-side redirect)
//   2. Server completes OAuth exchange, redirects to /auth/callback?token=<access_token>&expires_in=<seconds>
//   3. OIDCCallbackPage reads token from URL, calls setTokenAndFetchUser()

import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { ofetch } from 'ofetch'
import type { User, ApiResponse, TokenResponse } from '@/types'
import { router } from '@/router'

// refreshRetryDelayMs is how long a refresh refused with 401 waits before its
// one retry, for the cookie another tab rotated to arrive.
const refreshRetryDelayMs = 1000
// refreshFailureRetryMs is how long a scheduled refresh that failed for a
// temporary reason waits before trying again.
const refreshFailureRetryMs = 30_000

// PasswordChangeStep is returned instead of a session when the account must
// set a new password (an admin's Set password): call completePasswordChange().
type PasswordChangeStep = { passwordChangeRequired: true; challengeToken: string }

// LoginOutcome is what login() resolves to instead of throwing: a two-factor
// account needs a second call to completeTwoFactor() before a session exists.
type LoginOutcome =
  | { twoFactorRequired: false; passwordChangeRequired?: false }
  | { twoFactorRequired: true; challengeToken: string }
  | ({ twoFactorRequired: false } & PasswordChangeStep)

export const useAuthStore = defineStore('auth', () => {
  // ─── State ──────────────────────────────────────────────────────────────────

  const accessToken = ref<string | null>(null)
  const user = ref<User | null>(null)

  // isInitialized becomes true after the first initialize() call completes.
  // The router guard waits for this before making allow/redirect decisions,
  // preventing a flash-redirect to /login on hard reload when a valid
  // refresh token cookie exists.
  const isInitialized = ref(false)

  // Single in-flight initialize promise — prevents concurrent calls during
  // rapid navigation before the first refresh completes.
  let initPromise: Promise<void> | null = null
  let refreshTimer: ReturnType<typeof setTimeout> | null = null

  // The refresh in flight, shared by every caller in this tab (the timer,
  // api() on a 401, initialize): the server rotates the refresh token on each
  // use, so two refreshes sent with the same cookie make one of them fail.
  let refreshPromise: Promise<boolean> | null = null

  // ─── Getters ─────────────────────────────────────────────────────────────────

  const isAuthenticated = computed(() => accessToken.value !== null)
  const isAdmin = computed(() => user.value?.role === 'admin')

  // ─── Actions ──────────────────────────────────────────────────────────────────

  // login exchanges email/password for an access token, then fetches the
  // user profile. Throws on invalid credentials (HTTP 401). On a two-factor
  // account the password alone isn't enough — it resolves with a challenge
  // token instead of establishing a session; call completeTwoFactor() next.
  async function login(email: string, password: string): Promise<LoginOutcome> {
    const res = await ofetch<ApiResponse<TokenResponse>>('/api/v1/auth/login', {
      method: 'POST',
      body: { email, password },
    })
    if (res.data.two_factor_required) {
      return { twoFactorRequired: true, challengeToken: res.data.challenge_token! }
    }
    if (res.data.password_change_required) {
      return { twoFactorRequired: false, passwordChangeRequired: true, challengeToken: res.data.challenge_token! }
    }
    await setTokenAndFetchUser(res.data.access_token!, res.data.expires_in!)
    return { twoFactorRequired: false }
  }

  // completeTwoFactor finishes a login started by login() when it returned
  // twoFactorRequired: true. Uses raw ofetch rather than api(): the server
  // deliberately answers a wrong/expired code with 400, not 401, so api()'s
  // 401-refresh-retry interceptor can't swallow the error — see
  // server/internal/api/auth.go's LoginTwoFactor.
  // After the code, an account that must set a new password resolves with a
  // PasswordChangeStep instead of a session.
  async function completeTwoFactor(challengeToken: string, code: string): Promise<PasswordChangeStep | undefined> {
    const res = await ofetch<ApiResponse<TokenResponse>>('/api/v1/auth/login/2fa', {
      method: 'POST',
      credentials: 'include',
      body: { challenge_token: challengeToken, code },
    })
    if (res.data.password_change_required) {
      return { passwordChangeRequired: true, challengeToken: res.data.challenge_token! }
    }
    await setTokenAndFetchUser(res.data.access_token!, res.data.expires_in!)
    return undefined
  }

  // completePasswordChange finishes a login that returned a PasswordChangeStep:
  // it sets the new password and establishes the session. Raw ofetch for the
  // same reason as completeTwoFactor (the server answers errors with 400).
  async function completePasswordChange(challengeToken: string, password: string): Promise<void> {
    const res = await ofetch<ApiResponse<TokenResponse>>('/api/v1/auth/login/password', {
      method: 'POST',
      credentials: 'include',
      body: { challenge_token: challengeToken, password },
    })
    await setTokenAndFetchUser(res.data.access_token!, res.data.expires_in!)
  }

  // logout invalidates the refresh token server-side and clears local state.
  async function logout(): Promise<void> {
    try {
      await ofetch('/api/v1/auth/logout', {
        method: 'POST',
        credentials: 'include',
        headers: _authHeader(),
      })
    } catch {
      // Best effort — clear local state regardless of server response
    } finally {
      _clearSession()
    }
  }

  // refresh silently exchanges the httpOnly refresh token cookie for a new
  // access token. Resolves true on success, and false once the server refused
  // the cookie (401), after clearing the session. Any other failure (network,
  // 5xx, 429) rejects and keeps the session: it says nothing about the
  // session, and the next attempt may well succeed.
  function refresh(): Promise<boolean> {
    refreshPromise ??= _refresh().finally(() => { refreshPromise = null })
    return refreshPromise
  }

  async function _refresh(): Promise<boolean> {
    for (let attempt = 1; ; attempt++) {
      try {
        const res = await ofetch<ApiResponse<TokenResponse>>('/api/v1/auth/refresh', {
          method: 'POST',
          credentials: 'include',
        })
        await setTokenAndFetchUser(res.data.access_token!, res.data.expires_in!)
        return true
      } catch (err: any) {
        if (err?.status !== 401 && err?.response?.status !== 401) throw err
        // Another tab may have rotated the token a moment ago: once its
        // response has set the new cookie, the browser sends that one.
        // Without any cookie (signed out, or a first visit) there is no
        // session to renew, and a second request would only fail again.
        if (attempt === 1 && err?.data?.error?.code !== 'no_refresh_token') {
          await new Promise((resolve) => setTimeout(resolve, refreshRetryDelayMs))
          continue
        }
        _clearSession()
        return false
      }
    }
  }

  // initialize is called once on app boot by the router navigation guard.
  // Guards against concurrent calls during rapid navigation.
  async function initialize(): Promise<void> {
    if (isInitialized.value) return
    if (initPromise) return initPromise

    // A server that cannot be reached at boot leaves the app signed out.
    initPromise = refresh().then(() => {}, () => {}).finally(() => {
      isInitialized.value = true
      initPromise = null
    })

    return initPromise
  }

  // setTokenAndFetchUser stores the access token in memory and fetches the
  // current user profile. Exported so OIDCCallbackPage can call it directly.
  async function setTokenAndFetchUser(token: string, expiresIn: number): Promise<void> {
    accessToken.value = token
    const res = await ofetch<ApiResponse<User>>('/api/v1/users/me', {
      headers: { Authorization: `Bearer ${token}` },
    })
    user.value = res.data
    _scheduleRefresh(expiresIn)
  }

  // ─── Private ──────────────────────────────────────────────────────────────────

  function _scheduleRefresh(expiresInSeconds: number): void {
    _refreshIn(Math.max((expiresInSeconds - 60) * 1000, 0))
  }

  function _refreshIn(delayMs: number): void {
    _cancelRefresh()
    refreshTimer = setTimeout(async () => {
      try {
        if (!(await refresh())) router.push('/login')
      } catch {
        // Temporary failure: keep the session and try again shortly.
        _refreshIn(refreshFailureRetryMs)
      }
    }, delayMs)
  }

  function _cancelRefresh(): void {
    if (refreshTimer !== null) {
      clearTimeout(refreshTimer)
      refreshTimer = null
    }
  }

  function _clearSession(): void {
    accessToken.value = null
    user.value = null
    _cancelRefresh()
  }

  function _authHeader(): Record<string, string> {
    return accessToken.value
      ? { Authorization: `Bearer ${accessToken.value}` }
      : {}
  }

  return {
    accessToken,
    user,
    isInitialized,
    isAuthenticated,
    isAdmin,
    login,
    completeTwoFactor,
    completePasswordChange,
    logout,
    refresh,
    initialize,
    setTokenAndFetchUser,
  }
})