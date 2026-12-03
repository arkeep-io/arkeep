package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/auth"
	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
	"github.com/google/uuid"
)

const (
	// refreshTokenCookie is the name of the httpOnly cookie that stores the
	// refresh token. It is never exposed in API response bodies.
	refreshTokenCookie = "arkeep_refresh_token"

	// codeNoRefreshToken is the error code of a refresh sent without the
	// refresh token cookie. The browser has no session to renew, so the GUI
	// does not try again, unlike a token another tab may just have rotated.
	codeNoRefreshToken = "no_refresh_token"

	// oidcStateCookie, oidcVerifierCookie, oidcProviderCookie hold the OIDC
	// session data between the authorization redirect and the callback.
	// All are short-lived (10 minutes) and httpOnly.
	oidcStateCookie    = "arkeep_oidc_state"
	oidcVerifierCookie = "arkeep_oidc_verifier"
	oidcProviderCookie = "arkeep_oidc_provider"

	// oidcCookieTTL is how long the OIDC session cookies are valid.
	oidcCookieTTL = 10 * time.Minute

	// twoFactorChallengeTTL is how long the interim login challenge is valid.
	twoFactorChallengeTTL = 5 * time.Minute

	// maxTwoFactorAttempts is how many wrong codes a single challenge tolerates
	// before it is burned: the per-IP rate limiter alone is weak against a
	// six-digit code.
	maxTwoFactorAttempts = 5

	// maxTwoFactorAccountAttempts codes, right or wrong, per account within
	// twoFactorAccountWindow, from any address and across challenges (S-28,
	// ADR 0022). Signing in again gives a fresh challenge, so the per-challenge
	// limit alone does not cap the guesses.
	maxTwoFactorAccountAttempts = 10
	twoFactorAccountWindow      = 15 * time.Minute

	// invalidTwoFactorMessage is deliberately identical for an unknown,
	// expired, consumed or burned challenge and for a wrong code.
	invalidTwoFactorMessage = "invalid or expired code"

	// passwordChangeChallengeTTL is how long a login that must set a new
	// password has to do it before starting over.
	passwordChangeChallengeTTL = 10 * time.Minute

	// invalidChangeChallengeMessage is identical for an unknown, expired or
	// consumed challenge.
	invalidChangeChallengeMessage = "invalid or expired request, sign in again"
)

// totpCodePattern distinguishes a six-digit TOTP value from a recovery code.
var totpCodePattern = regexp.MustCompile(`^[0-9]{6}$`)

// AuthHandler groups all authentication-related HTTP handlers.
type AuthHandler struct {
	svc           *auth.AuthService
	users         repositories.UserRepository
	challenges    repositories.TwoFactorChallengeRepository
	recoveryCodes repositories.RecoveryCodeRepository
	// passwordChanges holds the step of a login that must set a new password.
	passwordChanges repositories.PasswordChangeChallengeRepository
	auditRepo       repositories.AuditRepository
	// twoFactorAccounts counts second-factor codes per account (ADR 0022).
	twoFactorAccounts *RateLimiter
	logger            *zap.Logger
	secure            bool // true in production (HTTPS), false in development
}

// NewAuthHandler creates a new AuthHandler.
func NewAuthHandler(
	svc *auth.AuthService,
	users repositories.UserRepository,
	challenges repositories.TwoFactorChallengeRepository,
	recoveryCodes repositories.RecoveryCodeRepository,
	passwordChanges repositories.PasswordChangeChallengeRepository,
	auditRepo repositories.AuditRepository,
	logger *zap.Logger,
	secure bool,
) *AuthHandler {
	return &AuthHandler{
		svc:             svc,
		users:           users,
		challenges:      challenges,
		recoveryCodes:   recoveryCodes,
		passwordChanges: passwordChanges,
		auditRepo:       auditRepo,
		// In memory, like the address rate limits: one server replica
		// (ADR 0005), cleared by a restart.
		twoFactorAccounts: NewRateLimiter(maxTwoFactorAccountAttempts, twoFactorAccountWindow),
		logger:            logger.Named("auth_handler"),
		secure:            secure,
	}
}

// -----------------------------------------------------------------------------
// Local auth
// -----------------------------------------------------------------------------

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type loginResponse struct {
	AccessToken string `json:"access_token,omitempty"`
	ExpiresIn   int    `json:"expires_in,omitempty"`

	// TwoFactorRequired and ChallengeToken are set instead of AccessToken when
	// the password was correct but the account needs a second factor. The
	// client posts ChallengeToken back to /auth/login/2fa with the code.
	TwoFactorRequired bool   `json:"two_factor_required,omitempty"`
	ChallengeToken    string `json:"challenge_token,omitempty"`

	// PasswordChangeRequired is set, with ChallengeToken, when the account must
	// set a new password before a session is issued. The client posts the
	// token back to /auth/login/password with the new password.
	PasswordChangeRequired bool `json:"password_change_required,omitempty"`
}

// Login handles POST /api/v1/auth/login.
func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if req.Email == "" || req.Password == "" {
		ErrBadRequest(w, "email and password are required")
		return
	}

	pair, err := h.svc.LoginLocal(r.Context(), auth.LoginRequest{
		Email:    req.Email,
		Password: req.Password,
	})
	if err != nil {
		var twoFactor *auth.TwoFactorRequiredError
		if errors.As(err, &twoFactor) {
			h.startTwoFactorChallenge(w, r, twoFactor.UserID)
			return
		}
		var passwordChange *auth.PasswordChangeRequiredError
		if errors.As(err, &passwordChange) {
			h.startPasswordChangeChallenge(w, r, passwordChange.UserID)
			return
		}
		if errors.Is(err, auth.ErrInvalidCredentials) || errors.Is(err, auth.ErrUserDisabled) {
			ErrUnauthorized(w)
			return
		}
		h.logger.Error("login failed", zap.String("email", req.Email), zap.Error(err))
		ErrInternal(w)
		return
	}

	// Log the login event. The JWT claims must be parsed from the issued token
	// because the Authenticate middleware hasn't run yet at this point.
	if claims, err := h.svc.ValidateAccessToken(pair.AccessToken); err == nil {
		if uid, parseErr := uuid.Parse(claims.UserID); parseErr == nil {
			logAuditDirect(r, h.auditRepo, h.logger, uid, claims.Email, "auth.login", "user", claims.UserID, map[string]any{"email": req.Email})
		}
	}

	h.setRefreshCookie(w, pair.RefreshToken, pair.RefreshTokenExpiresAt)
	Ok(w, loginResponse{
		AccessToken: pair.AccessToken,
		ExpiresIn:   int(time.Until(pair.AccessTokenExpiresAt).Seconds()),
	})
}

// Logout handles POST /api/v1/auth/logout. The route is public: the refresh
// cookie is what ends the session, and it must be revoked even when the
// access token has already expired, or the session would outlive the logout
// on a shared machine (SEC-13). A valid access token, when sent, is revoked
// too and identifies the user for the audit log.
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	var claims *auth.Claims
	if raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		if c, err := h.svc.ValidateAccessToken(raw); err == nil {
			claims = c
			// Revoke the access token immediately so it cannot be reused
			// within its remaining TTL window, even from another device or tab.
			if claims.ID != "" {
				h.svc.RevokeAccessToken(claims.ID, claims.ExpiresAt.Time)
			}
		}
	}

	cookie, err := r.Cookie(refreshTokenCookie)
	if err != nil {
		NoContent(w)
		return
	}

	if err := h.svc.Logout(r.Context(), cookie.Value); err != nil {
		h.logger.Warn("logout error", zap.Error(err))
	}

	h.clearRefreshCookie(w)
	if claims != nil {
		if uid, err := uuid.Parse(claims.UserID); err == nil {
			logAuditDirect(r, h.auditRepo, h.logger, uid, claims.Email, "auth.logout", "user", "", map[string]any{})
		}
	}
	NoContent(w)
}

// Refresh handles POST /api/v1/auth/refresh.
func (h *AuthHandler) Refresh(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(refreshTokenCookie)
	if err != nil {
		errJSON(w, http.StatusUnauthorized, "authentication required", codeNoRefreshToken)
		return
	}

	pair, err := h.svc.RefreshToken(r.Context(), cookie.Value)
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrRefreshTokenNotFound):
		// Most often another tab, or another request of this one, rotated
		// the token a moment ago and its response set a newer cookie:
		// clearing the cookie here could drop that one too (G-01).
		ErrUnauthorized(w)
		return
	case errors.Is(err, auth.ErrTokenExpired), errors.Is(err, auth.ErrUserNotFound), errors.Is(err, auth.ErrUserDisabled):
		h.clearRefreshCookie(w)
		ErrUnauthorized(w)
		return
	default:
		// A failure of the server says nothing about the session: the
		// client keeps it and tries again.
		h.logger.Error("token refresh failed", zap.Error(err))
		ErrInternal(w)
		return
	}

	h.setRefreshCookie(w, pair.RefreshToken, pair.RefreshTokenExpiresAt)
	Ok(w, loginResponse{
		AccessToken: pair.AccessToken,
		ExpiresIn:   int(time.Until(pair.AccessTokenExpiresAt).Seconds()),
	})
}

// -----------------------------------------------------------------------------
// OIDC flow
// -----------------------------------------------------------------------------

// oidcProviderSummary is the public shape returned by ListOIDCProviders.
// Only id and name are exposed — no credentials or configuration details.
type oidcProviderSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ListOIDCProviders handles GET /api/v1/auth/oidc/providers (public).
// Returns the list of enabled providers so the login page can render one
// SSO button per provider. Only id and name are returned.
func (h *AuthHandler) ListOIDCProviders(w http.ResponseWriter, r *http.Request) {
	providers, err := h.svc.ListEnabledProviders(r.Context())
	if err != nil {
		h.logger.Error("failed to list enabled OIDC providers", zap.Error(err))
		ErrInternal(w)
		return
	}

	summaries := make([]oidcProviderSummary, len(providers))
	for i, p := range providers {
		summaries[i] = oidcProviderSummary{ID: p.ID.String(), Name: p.Name}
	}

	Ok(w, summaries)
}

// OIDCLogin handles GET /api/v1/auth/oidc/login?provider_id={id}.
// Generates the authorization URL for the given provider and redirects the
// user to the identity provider. Stores state, code verifier, and provider ID
// in short-lived httpOnly cookies for CSRF protection and PKCE.
func (h *AuthHandler) OIDCLogin(w http.ResponseWriter, r *http.Request) {
	providerIDStr := r.URL.Query().Get("provider_id")
	providerID, err := uuid.Parse(providerIDStr)
	if err != nil {
		ErrBadRequest(w, "missing or invalid provider_id")
		return
	}

	redirectURL, state, codeVerifier, err := h.svc.AuthorizationURL(r.Context(), providerID, requestCallbackURL(r))
	if err != nil {
		if errors.Is(err, auth.ErrProviderNotFound) {
			ErrBadRequest(w, "OIDC provider not found")
			return
		}
		h.logger.Error("failed to generate OIDC authorization URL", zap.Error(err))
		ErrInternal(w)
		return
	}

	expires := time.Now().Add(oidcCookieTTL)

	for _, c := range []struct{ name, value string }{
		{oidcStateCookie, state},
		{oidcVerifierCookie, codeVerifier},
		{oidcProviderCookie, providerID.String()},
	} {
		http.SetCookie(w, &http.Cookie{
			Name:     c.name,
			Value:    c.value,
			Expires:  expires,
			HttpOnly: true,
			Secure:   h.secure,
			SameSite: http.SameSiteLaxMode,
			Path:     "/",
		})
	}

	http.Redirect(w, r, redirectURL, http.StatusFound)
}

// OIDCCallback handles GET /auth/oidc/callback (registered at the root, outside
// /api/v1, so the redirect URI configured at the identity provider is short).
// Completes the Authorization Code + PKCE flow using the provider ID, state,
// and verifier stored in the session cookies set by OIDCLogin.
func (h *AuthHandler) OIDCCallback(w http.ResponseWriter, r *http.Request) {
	stateCookie, err := r.Cookie(oidcStateCookie)
	if err != nil {
		ErrBadRequest(w, "missing OIDC state cookie")
		return
	}

	verifierCookie, err := r.Cookie(oidcVerifierCookie)
	if err != nil {
		ErrBadRequest(w, "missing OIDC verifier cookie")
		return
	}

	providerCookie, err := r.Cookie(oidcProviderCookie)
	if err != nil {
		ErrBadRequest(w, "missing OIDC provider cookie")
		return
	}

	h.clearOIDCCookies(w)

	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")

	if code == "" || state == "" {
		ErrBadRequest(w, "missing code or state parameter")
		return
	}

	pair, err := h.svc.ExchangeCode(r.Context(), auth.OIDCCallbackRequest{
		ProviderID:   providerCookie.Value,
		CallbackURL:  requestCallbackURL(r),
		Code:         code,
		State:        state,
		SessionState: stateCookie.Value,
		CodeVerifier: verifierCookie.Value,
	})
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			ErrUnauthorized(w)
			return
		}
		// A two-factor account completes its login on the login page's code
		// step, with the same challenge a local login gets.
		var twoFactor *auth.TwoFactorRequiredError
		if errors.As(err, &twoFactor) {
			raw, err := h.createTwoFactorChallenge(r.Context(), twoFactor.UserID, twoFactor.SessionExpiresAt)
			if err != nil {
				h.logger.Error("OIDC login: creating the 2fa challenge failed", zap.Error(err))
				ErrInternal(w)
				return
			}
			http.Redirect(w, r, "/login?challenge="+url.QueryEscape(raw), http.StatusFound)
			return
		}
		// The browser is mid-redirect here, so a JSON error would leave the
		// user on a raw API response: send them to the callback page, which
		// shows the reason. Both messages are safe to disclose.
		var reason string
		switch {
		case errors.Is(err, auth.ErrOIDCLinkRefused):
			reason = strings.TrimPrefix(err.Error(), "auth: ")
		case errors.Is(err, auth.ErrOIDCGroupDenied):
			reason = strings.TrimPrefix(auth.ErrOIDCGroupDenied.Error(), "auth: ")
		case errors.Is(err, auth.ErrProviderNotFound):
			reason = "this sign-in provider is not available"
		}
		if reason != "" {
			h.logger.Warn("OIDC login refused", zap.Error(err))
			http.Redirect(w, r, "/auth/callback?error="+url.QueryEscape(reason), http.StatusFound)
			return
		}
		h.logger.Error("OIDC code exchange failed", zap.Error(err))
		ErrInternal(w)
		return
	}

	h.setRefreshCookie(w, pair.RefreshToken, pair.RefreshTokenExpiresAt)

	expiresIn := int(time.Until(pair.AccessTokenExpiresAt).Seconds())
	redirectURL := fmt.Sprintf("/auth/callback?token=%s&expires_in=%d", pair.AccessToken, expiresIn)
	http.Redirect(w, r, redirectURL, http.StatusFound)
}

// -----------------------------------------------------------------------------
// Two-factor login (step two)
// -----------------------------------------------------------------------------

// startTwoFactorChallenge issues the interim challenge after a correct password
// on a two-factor account and returns it to the client.
func (h *AuthHandler) startTwoFactorChallenge(w http.ResponseWriter, r *http.Request, userID uuid.UUID) {
	raw, err := h.createTwoFactorChallenge(r.Context(), userID, nil)
	if err != nil {
		h.logger.Error("2fa login: creating the challenge failed", zap.Error(err))
		ErrInternal(w)
		return
	}
	Ok(w, loginResponse{TwoFactorRequired: true, ChallengeToken: raw})
}

// createTwoFactorChallenge persists a new challenge for a user whose first
// factor was accepted and returns its raw token. Any outstanding challenge
// for the user is deleted first, so only the newest login attempt can be
// completed. sessionExpiresAt is the OIDC session deadline the tokens issued
// after the code must keep, nil for a local login.
func (h *AuthHandler) createTwoFactorChallenge(ctx context.Context, userID uuid.UUID, sessionExpiresAt *time.Time) (string, error) {
	// GenerateResetToken is the package's generic 32-byte opaque token helper;
	// the name reflects its first caller, not a restriction.
	raw, err := auth.GenerateResetToken()
	if err != nil {
		return "", fmt.Errorf("generate challenge token: %w", err)
	}
	if err := h.challenges.DeleteByUserID(ctx, userID); err != nil {
		return "", fmt.Errorf("clear old challenges: %w", err)
	}
	if err := h.challenges.Create(ctx, &db.TwoFactorChallenge{
		UserID:           userID,
		TokenHash:        auth.HashToken(raw),
		ExpiresAt:        time.Now().Add(twoFactorChallengeTTL),
		SessionExpiresAt: sessionExpiresAt,
	}); err != nil {
		return "", fmt.Errorf("persist challenge: %w", err)
	}
	return raw, nil
}

type loginTwoFactorRequest struct {
	ChallengeToken string `json:"challenge_token"`
	Code           string `json:"code"`
}

// LoginTwoFactor handles POST /api/v1/auth/login/2fa.
// It completes a login started by Login, accepting either a TOTP code or a
// recovery code. Failures return 400 rather than 401: the GUI's api() wrapper
// treats 401 as an expired session and silently retries after a token refresh,
// which would swallow the error.
func (h *AuthHandler) LoginTwoFactor(w http.ResponseWriter, r *http.Request) {
	var req loginTwoFactorRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ChallengeToken == "" || req.Code == "" {
		ErrBadRequest(w, "challenge_token and code are required")
		return
	}

	ctx := r.Context()

	challenge, err := h.challenges.GetUnusedByHash(ctx, auth.HashToken(req.ChallengeToken))
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrBadRequest(w, invalidTwoFactorMessage)
			return
		}
		h.logger.Error("2fa login: challenge lookup failed", zap.Error(err))
		ErrInternal(w)
		return
	}

	if time.Now().After(challenge.ExpiresAt) {
		ErrBadRequest(w, invalidTwoFactorMessage)
		return
	}

	user, err := h.users.GetByID(ctx, challenge.UserID)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrBadRequest(w, invalidTwoFactorMessage)
			return
		}
		h.logger.Error("2fa login: user lookup failed", zap.Error(err))
		ErrInternal(w)
		return
	}

	if !user.IsActive {
		ErrUnauthorized(w)
		return
	}

	// Codes are also counted per account, from any address and across
	// challenges (S-28, ADR 0022). Only someone who knows the password gets a
	// challenge, so this limit cannot be used to keep a stranger's account
	// locked, unlike a lock on failed passwords.
	if !h.twoFactorAccounts.Allow(user.ID.String()) {
		h.logger.Warn("2fa login: too many codes for this account, refused until the window ends",
			zap.String("user_id", user.ID.String()))
		w.Header().Set("Retry-After", strconv.Itoa(int(twoFactorAccountWindow.Seconds())))
		http.Error(w, "too many attempts, try again later", http.StatusTooManyRequests)
		return
	}

	// The attempt is counted before the code is checked, in one conditional
	// update, so parallel requests cannot get more than maxTwoFactorAttempts
	// codes checked against one challenge.
	if err := h.challenges.ReserveAttempt(ctx, challenge.ID, maxTwoFactorAttempts); err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrBadRequest(w, invalidTwoFactorMessage)
			return
		}
		h.logger.Error("2fa login: counting the attempt failed", zap.Error(err))
		ErrInternal(w)
		return
	}

	valid, usedRecovery := h.verifySecondFactor(ctx, user, req.Code)
	if !valid {
		logAuditDirect(r, h.auditRepo, h.logger, user.ID, user.Email,
			"auth.2fa.challenge_failed", "user", user.ID.String(), map[string]any{})
		ErrBadRequest(w, invalidTwoFactorMessage)
		return
	}

	// Consume the challenge before issuing tokens so it cannot be replayed:
	// of parallel requests with a right code, only one gets a session.
	if err := h.challenges.Consume(ctx, challenge.ID); err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrBadRequest(w, invalidTwoFactorMessage)
			return
		}
		h.logger.Error("2fa login: consuming the challenge failed", zap.Error(err))
		ErrInternal(w)
		return
	}

	if usedRecovery {
		logAuditDirect(r, h.auditRepo, h.logger, user.ID, user.Email,
			"auth.2fa.recovery_used", "user", user.ID.String(), map[string]any{})
	}

	// The second factor is verified, but a local account that must set a new
	// password gets no session yet.
	if user.MustChangePassword && user.OIDCProvider == "" {
		h.startPasswordChangeChallenge(w, r, user.ID)
		return
	}

	pair, err := h.svc.IssueTokenPairForUser(ctx, user, challenge.SessionExpiresAt)
	if err != nil {
		h.logger.Error("2fa login: issuing tokens failed", zap.Error(err))
		ErrInternal(w)
		return
	}

	method := "totp"
	if usedRecovery {
		method = "recovery_code"
	}
	logAuditDirect(r, h.auditRepo, h.logger, user.ID, user.Email,
		"auth.login", "user", user.ID.String(), map[string]any{"email": user.Email, "method": method})

	h.setRefreshCookie(w, pair.RefreshToken, pair.RefreshTokenExpiresAt)
	Ok(w, loginResponse{
		AccessToken: pair.AccessToken,
		ExpiresIn:   int(time.Until(pair.AccessTokenExpiresAt).Seconds()),
	})
}

// verifySecondFactor accepts a six-digit TOTP value or a recovery code. The
// second return value reports whether a recovery code was consumed.
func (h *AuthHandler) verifySecondFactor(ctx context.Context, user *db.User, code string) (valid, usedRecovery bool) {
	if totpCodePattern.MatchString(code) {
		return auth.ValidateTOTPCode(string(user.TOTPSecret), code), false
	}

	stored, err := h.recoveryCodes.GetUnusedByHash(ctx, auth.HashToken(auth.NormaliseRecoveryCode(code)))
	if err != nil {
		return false, false
	}
	// A code belonging to another account must never satisfy this challenge.
	if stored.UserID != user.ID {
		return false, false
	}
	// Only one of parallel requests with the same code consumes it.
	if err := h.recoveryCodes.Consume(ctx, stored.ID); err != nil {
		if !errors.Is(err, repositories.ErrNotFound) {
			h.logger.Error("2fa login: consuming recovery code failed", zap.Error(err))
		}
		return false, false
	}
	return true, true
}

// -----------------------------------------------------------------------------
// Password change at login (after an admin's Set password)
// -----------------------------------------------------------------------------

// startPasswordChangeChallenge issues the interim step of a login whose
// account must set a new password: the credentials (and the second factor,
// when enabled) are verified, but no session is issued yet. Any outstanding
// challenge for the user is deleted first.
func (h *AuthHandler) startPasswordChangeChallenge(w http.ResponseWriter, r *http.Request, userID uuid.UUID) {
	raw, err := auth.GenerateResetToken()
	if err == nil {
		err = h.passwordChanges.DeleteByUserID(r.Context(), userID)
	}
	if err == nil {
		err = h.passwordChanges.Create(r.Context(), &db.PasswordChangeChallenge{
			UserID:    userID,
			TokenHash: auth.HashToken(raw),
			ExpiresAt: time.Now().Add(passwordChangeChallengeTTL),
		})
	}
	if err != nil {
		h.logger.Error("password change login: creating the challenge failed", zap.Error(err))
		ErrInternal(w)
		return
	}
	Ok(w, loginResponse{PasswordChangeRequired: true, ChallengeToken: raw})
}

type loginPasswordChangeRequest struct {
	ChallengeToken string `json:"challenge_token"`
	Password       string `json:"password"`
}

// LoginPasswordChange handles POST /api/v1/auth/login/password. It completes
// a login stopped by MustChangePassword: it sets the new password, clears the
// flag and issues the session. Failures return 400, not 401, for the same
// reason as LoginTwoFactor.
func (h *AuthHandler) LoginPasswordChange(w http.ResponseWriter, r *http.Request) {
	var req loginPasswordChangeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ChallengeToken == "" {
		ErrBadRequest(w, "challenge_token is required")
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}

	ctx := r.Context()

	challenge, err := h.passwordChanges.GetUnusedByHash(ctx, auth.HashToken(req.ChallengeToken))
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrBadRequest(w, invalidChangeChallengeMessage)
			return
		}
		h.logger.Error("password change login: challenge lookup failed", zap.Error(err))
		ErrInternal(w)
		return
	}
	if time.Now().After(challenge.ExpiresAt) {
		ErrBadRequest(w, invalidChangeChallengeMessage)
		return
	}

	user, err := h.users.GetByID(ctx, challenge.UserID)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrBadRequest(w, invalidChangeChallengeMessage)
			return
		}
		h.logger.Error("password change login: user lookup failed", zap.Error(err))
		ErrInternal(w)
		return
	}
	if !user.IsActive {
		ErrUnauthorized(w)
		return
	}
	// The flag may have been cleared meanwhile (password reset by email).
	if !user.MustChangePassword || user.OIDCProvider != "" {
		ErrBadRequest(w, invalidChangeChallengeMessage)
		return
	}
	// Checked before the challenge is consumed, so the user can try again.
	if auth.VerifyPassword(req.Password, string(user.Password)) {
		ErrBadRequest(w, "choose a password different from the one you were given")
		return
	}

	// Consume the challenge first: of two requests with the same token, only
	// one gets past this point.
	if err := h.passwordChanges.Consume(ctx, challenge.ID); err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrBadRequest(w, invalidChangeChallengeMessage)
			return
		}
		h.logger.Error("password change login: consuming the challenge failed", zap.Error(err))
		ErrInternal(w)
		return
	}

	hashed, err := auth.HashPassword(req.Password)
	if err != nil {
		h.logger.Error("password change login: hashing the password failed", zap.Error(err))
		ErrInternal(w)
		return
	}
	user.Password = db.EncryptedString(hashed)
	user.MustChangePassword = false
	if err := h.users.Update(ctx, user); err != nil {
		h.logger.Error("password change login: updating the password failed", zap.Error(err))
		ErrInternal(w)
		return
	}
	logAuditDirect(r, h.auditRepo, h.logger, user.ID, user.Email,
		"user.password_changed", "user", user.ID.String(), map[string]any{"required": true})

	pair, err := h.svc.IssueTokenPairForUser(ctx, user, nil)
	if err != nil {
		h.logger.Error("password change login: issuing tokens failed", zap.Error(err))
		ErrInternal(w)
		return
	}
	logAuditDirect(r, h.auditRepo, h.logger, user.ID, user.Email,
		"auth.login", "user", user.ID.String(), map[string]any{"email": user.Email})

	h.setRefreshCookie(w, pair.RefreshToken, pair.RefreshTokenExpiresAt)
	Ok(w, loginResponse{
		AccessToken: pair.AccessToken,
		ExpiresIn:   int(time.Until(pair.AccessTokenExpiresAt).Seconds()),
	})
}

// -----------------------------------------------------------------------------
// Cookie helpers
// -----------------------------------------------------------------------------

func (h *AuthHandler) setRefreshCookie(w http.ResponseWriter, token string, expiresAt time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     refreshTokenCookie,
		Value:    token,
		Expires:  expiresAt,
		HttpOnly: true,
		Secure:   h.secure,
		SameSite: http.SameSiteStrictMode,
		Path:     "/api/v1/auth",
	})
}

func (h *AuthHandler) clearRefreshCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     refreshTokenCookie,
		Value:    "",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   h.secure,
		SameSite: http.SameSiteStrictMode,
		Path:     "/api/v1/auth",
	})
}

func (h *AuthHandler) clearOIDCCookies(w http.ResponseWriter) {
	for _, name := range []string{oidcStateCookie, oidcVerifierCookie, oidcProviderCookie} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Expires:  time.Unix(0, 0),
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   h.secure,
			SameSite: http.SameSiteLaxMode,
			Path:     "/",
		})
	}
}
