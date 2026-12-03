package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// TestAuthHandler_Login exercises POST /api/v1/auth/login.
// Note: each login attempt that succeeds runs Argon2 verification (~100 ms).
func TestAuthHandler_Login(t *testing.T) {
	t.Run("returns 200 and access token with valid credentials", func(t *testing.T) {
		e := newTestEnv(t)
		createDBUser(t, e.deps, "admin@example.com", "admin")

		resp := e.post(t, "/api/v1/auth/login", "", map[string]string{
			"email":    "admin@example.com",
			"password": "test-password-123",
		})
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"`
		}
		decodeData(t, resp, &data)
		if data.AccessToken == "" {
			t.Error("access_token is empty")
		}
		if data.ExpiresIn <= 0 {
			t.Errorf("expires_in = %d, want > 0", data.ExpiresIn)
		}

		// Verify the issued token sets a refresh cookie.
		found := false
		for _, c := range resp.Cookies() {
			if c.Name == refreshTokenCookie {
				found = true
				if !c.HttpOnly {
					t.Error("refresh token cookie should be HttpOnly")
				}
			}
		}
		if !found {
			t.Error("response did not set refresh token cookie")
		}
	})

	t.Run("returns 401 with wrong password", func(t *testing.T) {
		e := newTestEnv(t)
		createDBUser(t, e.deps, "admin@example.com", "admin")

		resp := e.post(t, "/api/v1/auth/login", "", map[string]string{
			"email":    "admin@example.com",
			"password": "wrong-password",
		})
		assertStatus(t, resp, http.StatusUnauthorized)
	})

	t.Run("returns 401 for non-existent user", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/auth/login", "", map[string]string{
			"email":    "nobody@example.com",
			"password": "any-password",
		})
		assertStatus(t, resp, http.StatusUnauthorized)
	})

	t.Run("returns 400 when email is empty", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/auth/login", "", map[string]string{
			"email":    "",
			"password": "password123",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when password is empty", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/auth/login", "", map[string]string{
			"email":    "admin@example.com",
			"password": "",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})
}

// TestAuthHandler_Logout exercises POST /api/v1/auth/logout.
func TestAuthHandler_Logout(t *testing.T) {
	t.Run("returns 204 when authenticated", func(t *testing.T) {
		e := newTestEnv(t)
		token := e.adminToken(t)

		resp := e.postWithCookie(t, "/api/v1/auth/logout", token, nil, nil)
		assertStatus(t, resp, http.StatusNoContent)
	})

	// A session idle for longer than the access token TTL has only its refresh
	// cookie left: logout must still revoke it (SEC-13).
	t.Run("revokes the refresh token without an access token", func(t *testing.T) {
		e := newTestEnv(t)
		createDBUser(t, e.deps, "idle@example.com", "user")
		loginResp := e.post(t, "/api/v1/auth/login", "", map[string]string{
			"email":    "idle@example.com",
			"password": "test-password-123",
		})
		assertStatus(t, loginResp, http.StatusOK)
		var refreshCookie *http.Cookie
		for _, c := range loginResp.Cookies() {
			if c.Name == refreshTokenCookie {
				refreshCookie = c
			}
		}
		if refreshCookie == nil {
			t.Fatal("no refresh cookie set after login")
		}

		assertStatus(t, e.postWithCookie(t, "/api/v1/auth/logout", "", refreshCookie, nil), http.StatusNoContent)
		assertStatus(t, e.postWithCookie(t, "/api/v1/auth/refresh", "", refreshCookie, nil), http.StatusUnauthorized)
	})

	t.Run("returns 204 with neither token nor cookie", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/auth/logout", "", nil)
		assertStatus(t, resp, http.StatusNoContent)
	})

	t.Run("clears the refresh cookie on logout", func(t *testing.T) {
		e := newTestEnv(t)
		// Perform a real login to get a valid refresh cookie.
		createDBUser(t, e.deps, "user@example.com", "admin")
		loginResp := e.post(t, "/api/v1/auth/login", "", map[string]string{
			"email":    "user@example.com",
			"password": "test-password-123",
		})
		assertStatus(t, loginResp, http.StatusOK)

		var loginData struct {
			AccessToken string `json:"access_token"`
		}
		decodeData(t, loginResp, &loginData)

		var refreshCookie *http.Cookie
		for _, c := range loginResp.Cookies() {
			if c.Name == refreshTokenCookie {
				refreshCookie = c
			}
		}
		if refreshCookie == nil {
			t.Fatal("no refresh cookie set after login")
		}

		logoutResp := e.postWithCookie(t, "/api/v1/auth/logout", loginData.AccessToken, refreshCookie, nil)
		assertStatus(t, logoutResp, http.StatusNoContent)

		// The access token sent with the logout is revoked at once.
		assertStatus(t, e.get(t, "/api/v1/users/me", loginData.AccessToken), http.StatusUnauthorized)

		// The response should set the cookie with MaxAge=-1 to clear it.
		for _, c := range logoutResp.Cookies() {
			if c.Name == refreshTokenCookie && c.MaxAge == -1 {
				return // cleared
			}
		}
		t.Error("refresh token cookie was not cleared after logout")
	})
}

// TestAuthHandler_Refresh exercises POST /api/v1/auth/refresh.
func TestAuthHandler_Refresh(t *testing.T) {
	t.Run("returns 401 when no refresh cookie is present", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/auth/refresh", "", nil)
		assertStatus(t, resp, http.StatusUnauthorized)
		// The GUI does not retry a refresh without a cookie: it tells this
		// apart from a token that was rotated by its code.
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		_ = resp.Body.Close()
		if body.Error.Code != "no_refresh_token" {
			t.Errorf("error code = %q, want no_refresh_token", body.Error.Code)
		}
	})

	t.Run("returns 401 with an invalid refresh token value", func(t *testing.T) {
		e := newTestEnv(t)
		cookie := &http.Cookie{
			Name:  refreshTokenCookie,
			Value: "not-a-valid-refresh-token",
		}
		resp := e.postWithCookie(t, "/api/v1/auth/refresh", "", cookie, nil)
		assertStatus(t, resp, http.StatusUnauthorized)
	})

	t.Run("returns new access token with a valid refresh cookie", func(t *testing.T) {
		e := newTestEnv(t)
		createDBUser(t, e.deps, "user@example.com", "admin")

		// Login to get a valid refresh cookie.
		loginResp := e.post(t, "/api/v1/auth/login", "", map[string]string{
			"email":    "user@example.com",
			"password": "test-password-123",
		})
		assertStatus(t, loginResp, http.StatusOK)

		var loginData struct {
			AccessToken string `json:"access_token"`
		}
		decodeData(t, loginResp, &loginData)

		var refreshCookie *http.Cookie
		for _, c := range loginResp.Cookies() {
			if c.Name == refreshTokenCookie {
				refreshCookie = c
			}
		}
		if refreshCookie == nil {
			t.Fatal("no refresh cookie after login")
		}

		refreshResp := e.postWithCookie(t, "/api/v1/auth/refresh", "", refreshCookie, nil)
		assertStatus(t, refreshResp, http.StatusOK)

		var refreshData struct {
			AccessToken string `json:"access_token"`
		}
		decodeData(t, refreshResp, &refreshData)
		if refreshData.AccessToken == "" {
			t.Error("refreshed access token is empty")
		}
		if refreshData.AccessToken == loginData.AccessToken {
			t.Error("refreshed token should differ from original")
		}
	})
}

// TestAuthHandler_RefreshCookieOnFailure covers G-01: of two refreshes sent
// with the same cookie, the one that loses finds its token already rotated,
// and must not clear the newer cookie the winner just set. A session that is
// really over still gets its cookie cleared.
func TestAuthHandler_RefreshCookieOnFailure(t *testing.T) {
	// clearsCookie reports whether resp tells the browser to drop the cookie.
	clearsCookie := func(resp *http.Response) bool {
		for _, c := range resp.Cookies() {
			if c.Name == refreshTokenCookie && c.MaxAge < 0 {
				return true
			}
		}
		return false
	}
	login := func(t *testing.T, e *testEnv, email string) *http.Cookie {
		t.Helper()
		resp := e.post(t, "/api/v1/auth/login", "", map[string]string{"email": email, "password": "test-password-123"})
		assertStatus(t, resp, http.StatusOK)
		for _, c := range resp.Cookies() {
			if c.Name == refreshTokenCookie {
				return c
			}
		}
		t.Fatal("no refresh cookie after login")
		return nil
	}

	t.Run("a token already rotated keeps the cookie", func(t *testing.T) {
		e := newTestEnv(t)
		createDBUser(t, e.deps, "user@example.com", "user")
		old := login(t, e, "user@example.com")
		assertStatus(t, e.postWithCookie(t, "/api/v1/auth/refresh", "", old, nil), http.StatusOK)

		resp := e.postWithCookie(t, "/api/v1/auth/refresh", "", old, nil)
		assertStatus(t, resp, http.StatusUnauthorized)
		if clearsCookie(resp) {
			t.Error("a rotated token cleared the cookie, which may already hold the newer one")
		}
	})

	t.Run("a disabled account clears the cookie", func(t *testing.T) {
		e := newTestEnv(t)
		id := createDBUser(t, e.deps, "user@example.com", "user")
		cookie := login(t, e, "user@example.com")
		user, err := e.deps.users.GetByID(context.Background(), id)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		user.IsActive = false
		if err := e.deps.users.Update(context.Background(), user); err != nil {
			t.Fatalf("disable user: %v", err)
		}

		resp := e.postWithCookie(t, "/api/v1/auth/refresh", "", cookie, nil)
		assertStatus(t, resp, http.StatusUnauthorized)
		if !clearsCookie(resp) {
			t.Error("the cookie of a session that is over was kept")
		}
	})
}

// TestAuthHandler_OIDCLoginDisabledProvider guards against logging in through
// a provider an admin disabled: only the login buttons used to honour Enabled.
func TestAuthHandler_OIDCLoginDisabledProvider(t *testing.T) {
	e := newTestEnv(t)
	provider := &db.OIDCProvider{
		Name:         "disabled",
		Issuer:       "https://127.0.0.1:1", // never reached: the provider is refused first
		ClientID:     "client",
		ClientSecret: db.EncryptedString("secret"),
		Scopes:       "openid email",
		Enabled:      false,
	}
	if err := e.deps.oidc.Create(context.Background(), provider); err != nil {
		t.Fatalf("create provider: %v", err)
	}

	resp := e.get(t, "/api/v1/auth/oidc/login?provider_id="+provider.ID.String(), "")
	_ = resp.Body.Close()
	assertStatus(t, resp, http.StatusBadRequest)
}

// TestAuthHandler_ListOIDCProviders exercises GET /api/v1/auth/oidc/providers.
func TestAuthHandler_ListOIDCProviders(t *testing.T) {
	t.Run("returns empty list when no OIDC providers are configured", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/auth/oidc/providers", "")
		assertStatus(t, resp, http.StatusOK)

		var data []any
		decodeData(t, resp, &data)
		if len(data) != 0 {
			t.Errorf("expected 0 providers, got %d", len(data))
		}
	})
}
