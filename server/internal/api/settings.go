package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/auth"
	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/destqueue"
	"github.com/arkeep-io/arkeep/server/internal/jobreport"
	"github.com/arkeep-io/arkeep/server/internal/logretention"
	"github.com/arkeep-io/arkeep/server/internal/notification"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
	"github.com/arkeep-io/arkeep/server/internal/snapshotsync"
)

// LogPruner runs an on-demand job_logs retention sweep. Satisfied by
// *logretention.Service.
type LogPruner interface {
	RunOnce(ctx context.Context) (int64, error)
}

// JobReportScheduler reschedules the job report email after its settings
// change. Satisfied by *jobreport.Service.
type JobReportScheduler interface {
	Reload(ctx context.Context) error
}

// SettingsHandler groups settings-related HTTP handlers.
// All routes in this handler are admin-only, enforced by RequireRole("admin")
// in the router. Two configuration namespaces are supported:
//   - OIDC: stored in the oidc_providers table via OIDCProviderRepository
//   - SMTP: stored as key-value pairs in the settings table via SettingsRepository
type SettingsHandler struct {
	oidcRepo     repositories.OIDCProviderRepository
	settingsRepo repositories.SettingsRepository
	auditRepo    repositories.AuditRepository
	logPruner    LogPruner
	jobReport    JobReportScheduler
	logger       *zap.Logger
}

// NewSettingsHandler creates a new SettingsHandler. logPruner may be nil, in
// which case the manual log-prune endpoint is unavailable. jobReport may be
// nil, in which case a change of the job report settings takes effect at the
// next server start.
func NewSettingsHandler(
	oidcRepo repositories.OIDCProviderRepository,
	settingsRepo repositories.SettingsRepository,
	auditRepo repositories.AuditRepository,
	logPruner LogPruner,
	jobReport JobReportScheduler,
	logger *zap.Logger,
) *SettingsHandler {
	return &SettingsHandler{
		oidcRepo:     oidcRepo,
		settingsRepo: settingsRepo,
		auditRepo:    auditRepo,
		logPruner:    logPruner,
		jobReport:    jobReport,
		logger:       logger.Named("settings_handler"),
	}
}

// =============================================================================
// OIDC
// =============================================================================

// oidcProviderResponse is the JSON representation of an OIDC provider config.
// ClientSecret is intentionally omitted — it is write-only and never returned.
// CallbackURL is computed server-side and returned read-only for the admin to
// copy into the identity provider's application settings.
type oidcProviderResponse struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Issuer          string `json:"issuer"`
	ClientID        string `json:"client_id"`
	CallbackURL     string `json:"callback_url"` // read-only, computed from base_url
	Scopes          string `json:"scopes"`
	Enabled         bool   `json:"enabled"`
	GroupsClaim     string `json:"groups_claim"`
	AllowedGroups   string `json:"allowed_groups"`
	AdminGroups     string `json:"admin_groups"`
	SessionMaxHours int    `json:"session_max_hours"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

func (h *SettingsHandler) oidcToResponse(p *db.OIDCProvider, callbackURL string) oidcProviderResponse {
	return oidcProviderResponse{
		ID:              p.ID.String(),
		Name:            p.Name,
		Issuer:          p.Issuer,
		ClientID:        p.ClientID,
		CallbackURL:     callbackURL,
		Scopes:          p.Scopes,
		Enabled:         p.Enabled,
		GroupsClaim:     p.GroupsClaim,
		AllowedGroups:   p.AllowedGroups,
		AdminGroups:     p.AdminGroups,
		SessionMaxHours: p.SessionMaxHours,
		CreatedAt:       p.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:       p.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

const (
	// defaultOIDCSessionMaxHours is the session cap of a provider created
	// without one, matching the column default.
	defaultOIDCSessionMaxHours = 12
	// maxOIDCSessionMaxHours is the refresh token lifetime: a longer cap
	// would never be reached.
	maxOIDCSessionMaxHours = 168
)

// oidcAccessFields are the group restrictions and session cap of an OIDC
// provider, shared by the create and update requests.
type oidcAccessFields struct {
	GroupsClaim   string `json:"groups_claim"`
	AllowedGroups string `json:"allowed_groups"` // comma-separated
	AdminGroups   string `json:"admin_groups"`   // comma-separated
	// SessionMaxHours is optional: omitted keeps the stored value on update
	// and uses defaultOIDCSessionMaxHours on create.
	SessionMaxHours *int `json:"session_max_hours"`
}

// normalize trims the claim name and rewrites the group lists as
// comma-separated names without blank entries, then validates them. It
// returns a message for the client when the fields are invalid.
func (f *oidcAccessFields) normalize() string {
	f.GroupsClaim = strings.TrimSpace(f.GroupsClaim)
	f.AllowedGroups = strings.Join(auth.SplitGroups(f.AllowedGroups), ", ")
	f.AdminGroups = strings.Join(auth.SplitGroups(f.AdminGroups), ", ")

	if f.GroupsClaim == "" && (f.AllowedGroups != "" || f.AdminGroups != "") {
		return "groups_claim is required when allowed_groups or admin_groups is set"
	}
	if f.SessionMaxHours != nil && (*f.SessionMaxHours < 1 || *f.SessionMaxHours > maxOIDCSessionMaxHours) {
		return fmt.Sprintf("session_max_hours must be between 1 and %d", maxOIDCSessionMaxHours)
	}
	return ""
}

// oidcAuditDetails returns the provider settings recorded in the audit log.
// The group restrictions and session cap decide who can sign in and as what,
// so they are recorded alongside the name and issuer.
func oidcAuditDetails(p *db.OIDCProvider) map[string]any {
	return map[string]any{
		"name":              p.Name,
		"issuer":            p.Issuer,
		"groups_claim":      p.GroupsClaim,
		"allowed_groups":    p.AllowedGroups,
		"admin_groups":      p.AdminGroups,
		"session_max_hours": p.SessionMaxHours,
	}
}

// ListOIDC handles GET /api/v1/settings/oidc (admin only).
// Returns all configured OIDC providers.
func (h *SettingsHandler) ListOIDC(w http.ResponseWriter, r *http.Request) {
	providers, err := h.oidcRepo.List(r.Context())
	if err != nil {
		h.logger.Error("failed to list OIDC providers", zap.Error(err))
		ErrInternal(w)
		return
	}

	cbURL := requestCallbackURL(r)
	resp := make([]oidcProviderResponse, len(providers))
	for i, p := range providers {
		resp[i] = h.oidcToResponse(p, cbURL)
	}

	Ok(w, resp)
}

// createOIDCRequest is the JSON body for POST /api/v1/settings/oidc.
// ClientSecret is required on creation.
type createOIDCRequest struct {
	Name         string `json:"name"`
	Issuer       string `json:"issuer"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	Scopes       string `json:"scopes"`
	Enabled      bool   `json:"enabled"`
	oidcAccessFields
}

// CreateOIDC handles POST /api/v1/settings/oidc (admin only).
func (h *SettingsHandler) CreateOIDC(w http.ResponseWriter, r *http.Request) {
	var req createOIDCRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if req.Name == "" {
		ErrBadRequest(w, "name is required")
		return
	}
	if req.Issuer == "" {
		ErrBadRequest(w, "issuer is required")
		return
	}
	if req.ClientID == "" {
		ErrBadRequest(w, "client_id is required")
		return
	}
	if req.ClientSecret == "" {
		ErrBadRequest(w, "client_secret is required")
		return
	}
	if msg := req.normalize(); msg != "" {
		ErrBadRequest(w, msg)
		return
	}

	if req.Scopes == "" {
		req.Scopes = "openid email profile"
	}
	sessionMaxHours := defaultOIDCSessionMaxHours
	if req.SessionMaxHours != nil {
		sessionMaxHours = *req.SessionMaxHours
	}

	provider := &db.OIDCProvider{
		Name:            req.Name,
		Issuer:          req.Issuer,
		ClientID:        req.ClientID,
		ClientSecret:    db.EncryptedString(req.ClientSecret),
		Scopes:          req.Scopes,
		Enabled:         req.Enabled,
		GroupsClaim:     req.GroupsClaim,
		AllowedGroups:   req.AllowedGroups,
		AdminGroups:     req.AdminGroups,
		SessionMaxHours: sessionMaxHours,
	}

	if err := h.oidcRepo.Create(r.Context(), provider); err != nil {
		h.logger.Error("failed to create OIDC provider", zap.Error(err))
		ErrInternal(w)
		return
	}

	logAudit(r, h.auditRepo, h.logger, "settings.oidc.create", "settings", provider.ID.String(), oidcAuditDetails(provider))
	Created(w, h.oidcToResponse(provider, requestCallbackURL(r)))
}

// GetOIDCByID handles GET /api/v1/settings/oidc/{id} (admin only).
func (h *SettingsHandler) GetOIDCByID(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}

	provider, err := h.oidcRepo.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return
		}
		h.logger.Error("failed to get OIDC provider", zap.Error(err))
		ErrInternal(w)
		return
	}

	Ok(w, h.oidcToResponse(provider, requestCallbackURL(r)))
}

// updateOIDCRequest is the JSON body for PUT /api/v1/settings/oidc/{id}.
// ClientSecret is optional — omit or send empty string to keep the existing value.
type updateOIDCRequest struct {
	Name         string `json:"name"`
	Issuer       string `json:"issuer"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"` // optional: empty = keep existing
	Scopes       string `json:"scopes"`
	Enabled      bool   `json:"enabled"`
	oidcAccessFields
}

// UpdateOIDC handles PUT /api/v1/settings/oidc/{id} (admin only).
// If client_secret is empty the stored encrypted secret is preserved.
func (h *SettingsHandler) UpdateOIDC(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}

	var req updateOIDCRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if req.Name == "" {
		ErrBadRequest(w, "name is required")
		return
	}
	if req.Issuer == "" {
		ErrBadRequest(w, "issuer is required")
		return
	}
	if req.ClientID == "" {
		ErrBadRequest(w, "client_id is required")
		return
	}
	if msg := req.normalize(); msg != "" {
		ErrBadRequest(w, msg)
		return
	}

	if req.Scopes == "" {
		req.Scopes = "openid email profile"
	}

	existing, err := h.oidcRepo.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return
		}
		h.logger.Error("failed to get OIDC provider for update", zap.Error(err))
		ErrInternal(w)
		return
	}

	existing.Name = req.Name
	existing.Issuer = req.Issuer
	existing.ClientID = req.ClientID
	existing.Scopes = req.Scopes
	existing.Enabled = req.Enabled
	existing.GroupsClaim = req.GroupsClaim
	existing.AllowedGroups = req.AllowedGroups
	existing.AdminGroups = req.AdminGroups
	if req.SessionMaxHours != nil {
		existing.SessionMaxHours = *req.SessionMaxHours
	}

	// Only overwrite the stored secret if a new one was provided.
	if req.ClientSecret != "" {
		existing.ClientSecret = db.EncryptedString(req.ClientSecret)
	}

	if err := h.oidcRepo.Update(r.Context(), existing); err != nil {
		h.logger.Error("failed to update OIDC provider", zap.Error(err))
		ErrInternal(w)
		return
	}

	logAudit(r, h.auditRepo, h.logger, "settings.oidc.update", "settings", id.String(), oidcAuditDetails(existing))
	Ok(w, h.oidcToResponse(existing, requestCallbackURL(r)))
}

// DeleteOIDC handles DELETE /api/v1/settings/oidc/{id} (admin only).
func (h *SettingsHandler) DeleteOIDC(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}

	// Fetch name before deletion for the audit record.
	existing, _ := h.oidcRepo.GetByID(r.Context(), id)

	if err := h.oidcRepo.Delete(r.Context(), id); err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return
		}
		h.logger.Error("failed to delete OIDC provider", zap.Error(err))
		ErrInternal(w)
		return
	}

	name := ""
	if existing != nil {
		name = existing.Name
	}
	logAudit(r, h.auditRepo, h.logger, "settings.oidc.delete", "settings", id.String(), map[string]any{"name": name})
	NoContent(w)
}

// =============================================================================
// SMTP
// =============================================================================

type smtpResponse struct {
	// Configured is false when no SMTP server was ever saved: the other
	// fields are then empty and password is "" instead of "***".
	Configured bool     `json:"configured"`
	Host       string   `json:"host"`
	Port       int      `json:"port"`
	Username   string   `json:"username"`
	Password   string   `json:"password"` // always "***" on read
	From       string   `json:"from"`
	FromName   string   `json:"from_name"` // optional sender display name
	TLS        bool     `json:"tls"`
	Recipients []string `json:"recipients"`
}

// GetSMTP handles GET /api/v1/settings/smtp (admin only).
func (h *SettingsHandler) GetSMTP(w http.ResponseWriter, r *http.Request) {
	settings, err := h.settingsRepo.GetMany(r.Context(), "smtp.")
	if err != nil {
		h.logger.Error("failed to load smtp settings", zap.Error(err))
		ErrInternal(w)
		return
	}

	// Nothing configured is a valid state, answered like the other settings
	// rather than with an error the GUI would log.
	if len(settings) == 0 {
		Ok(w, smtpResponse{Recipients: []string{}})
		return
	}

	notifSettings, err := h.settingsRepo.GetMany(r.Context(), "notification.")
	if err != nil {
		h.logger.Error("failed to load notification settings", zap.Error(err))
		ErrInternal(w)
		return
	}

	idx := settingsToMap(settings)
	notifIdx := settingsToMap(notifSettings)
	port, _ := strconv.Atoi(idx[notification.KeySMTPPort])

	Ok(w, smtpResponse{
		Configured: true,
		Host:       idx[notification.KeySMTPHost],
		Port:       port,
		Username:   idx[notification.KeySMTPUsername],
		Password:   "***",
		From:       idx[notification.KeySMTPFrom],
		FromName:   idx[notification.KeySMTPFromName],
		TLS:        idx[notification.KeySMTPTLS] == "true",
		Recipients: splitRecipients(notifIdx[notification.KeyNotificationRecipients]),
	})
}

type upsertSMTPRequest struct {
	Host       string   `json:"host"`
	Port       int      `json:"port"`
	Username   string   `json:"username"`
	Password   string   `json:"password"`
	From       string   `json:"from"`
	FromName   string   `json:"from_name"`
	TLS        bool     `json:"tls"`
	Recipients []string `json:"recipients"`
}

// UpsertSMTP handles PUT /api/v1/settings/smtp (admin only).
func (h *SettingsHandler) UpsertSMTP(w http.ResponseWriter, r *http.Request) {
	var req upsertSMTPRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if err := validateUpsertSMTP(&req); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}

	ctx := r.Context()

	pairs := []struct {
		key   string
		value string
	}{
		{notification.KeySMTPHost, req.Host},
		{notification.KeySMTPPort, strconv.Itoa(req.Port)},
		{notification.KeySMTPUsername, req.Username},
		{notification.KeySMTPFrom, req.From},
		{notification.KeySMTPFromName, req.FromName},
		{notification.KeySMTPTLS, strconv.FormatBool(req.TLS)},
		{notification.KeyNotificationRecipients, strings.Join(req.Recipients, ",")},
	}

	if req.Username == "" {
		// Auth disabled — clear stored password so it doesn't linger in the DB.
		pairs = append(pairs, struct{ key, value string }{notification.KeySMTPPassword, ""})
	} else if req.Password != "" {
		// Auth enabled with a new password provided.
		pairs = append(pairs, struct{ key, value string }{notification.KeySMTPPassword, req.Password})
	} else {
		// Auth enabled but password field left blank → keep the stored value,
		// but only for the stored server: saving another host first would
		// otherwise get around the same check in TestSMTP (S-17).
		stored, err := h.settingsRepo.GetMany(ctx, "smtp.")
		if err != nil {
			h.logger.Error("failed to load smtp settings", zap.Error(err))
			ErrInternal(w)
			return
		}
		idx := settingsToMap(stored)
		if idx[notification.KeySMTPPassword] != "" && !sameSMTPHost(idx[notification.KeySMTPHost], req.Host) {
			ErrBadRequest(w, "the server changed: enter the password again for "+req.Host)
			return
		}
	}

	for _, p := range pairs {
		if err := h.settingsRepo.Set(ctx, p.key, db.EncryptedString(p.value)); err != nil {
			h.logger.Error("failed to save smtp setting",
				zap.String("key", p.key),
				zap.Error(err),
			)
			ErrInternal(w)
			return
		}
	}

	h.logger.Info("smtp settings updated")

	logAudit(r, h.auditRepo, h.logger, "settings.smtp.update", "settings", "", map[string]any{"host": req.Host, "port": req.Port})
	Ok(w, smtpResponse{
		Configured: true,
		Host:       req.Host,
		Port:       req.Port,
		Username:   req.Username,
		Password:   "***",
		From:       req.From,
		FromName:   req.FromName,
		TLS:        req.TLS,
		Recipients: req.Recipients,
	})
}

// TestSMTP handles POST /api/v1/settings/smtp/test (admin only). It sends a
// test email with the values of the form, saved or not, to the signed-in admin
// only, so it cannot be used to mail anyone else. A blank password means the
// stored one, but only for the stored server: it is never sent to another host.
func (h *SettingsHandler) TestSMTP(w http.ResponseWriter, r *http.Request) {
	var req upsertSMTPRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := validateUpsertSMTP(&req); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}
	claims := claimsFromCtx(r.Context())
	if claims == nil || claims.Email == "" {
		ErrUnauthorized(w)
		return
	}

	password := req.Password
	if req.Username != "" && password == "" {
		stored, err := h.settingsRepo.GetMany(r.Context(), "smtp.")
		if err != nil {
			h.logger.Error("failed to load smtp settings", zap.Error(err))
			ErrInternal(w)
			return
		}
		idx := settingsToMap(stored)
		if !sameSMTPHost(idx[notification.KeySMTPHost], req.Host) {
			ErrBadRequest(w, "enter the password to test a server other than the saved one")
			return
		}
		password = idx[notification.KeySMTPPassword]
	}

	err := notification.SendTestEmail(r.Context(), notification.SMTPConfig{
		Host:     req.Host,
		Port:     req.Port,
		Username: req.Username,
		Password: password,
		From:     req.From,
		FromName: req.FromName,
		TLS:      req.TLS,
	}, claims.Email)
	logAudit(r, h.auditRepo, h.logger, "settings.smtp.test", "settings", "",
		map[string]any{"host": req.Host, "port": req.Port, "ok": err == nil})
	if err != nil {
		ErrUnprocessable(w, err.Error())
		return
	}
	Ok(w, map[string]string{"sent_to": claims.Email})
}

// sameSMTPHost reports whether two SMTP host names are the same server, the
// condition for reusing the stored password (host names are case-insensitive).
func sameSMTPHost(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func validateUpsertSMTP(req *upsertSMTPRequest) error {
	if req.Host == "" {
		return errors.New("host is required")
	}
	if req.Port < 1 || req.Port > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	if req.From == "" {
		return errors.New("from is required")
	}
	// These values end up in SMTP commands and email headers: reject control
	// characters outright instead of relying on later sanitization (CWE-93).
	if hasControlChars(req.Host) || strings.ContainsAny(req.Host, " /@") {
		return errors.New("host is not a valid hostname")
	}
	if hasControlChars(req.FromName) {
		return errors.New("from_name must not contain control characters")
	}
	if !notification.IsBareAddress(req.From) {
		return errors.New("from must be a plain email address, e.g. noreply@example.com")
	}
	return nil
}

// hasControlChars reports whether s contains any ASCII control character
// (including CR and LF) or DEL.
func hasControlChars(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
}

// =============================================================================
// Webhook
// =============================================================================

type webhookResponse struct {
	// Configured is false when no webhook was ever saved: the other fields
	// are then empty and secret is "" instead of "***".
	Configured bool   `json:"configured"`
	URL        string `json:"url"`
	Secret     string `json:"secret"` // always "***" on read
	Enabled    bool   `json:"enabled"`
}

// GetWebhook handles GET /api/v1/settings/webhook (admin only).
func (h *SettingsHandler) GetWebhook(w http.ResponseWriter, r *http.Request) {
	settings, err := h.settingsRepo.GetMany(r.Context(), "webhook.")
	if err != nil {
		h.logger.Error("failed to load webhook settings", zap.Error(err))
		ErrInternal(w)
		return
	}

	if len(settings) == 0 {
		Ok(w, webhookResponse{})
		return
	}

	idx := settingsToMap(settings)
	Ok(w, webhookResponse{
		Configured: true,
		URL:        idx[notification.KeyWebhookURL],
		Secret:     "***",
		Enabled:    idx[notification.KeyWebhookEnabled] == "true",
	})
}

type upsertWebhookRequest struct {
	URL     string `json:"url"`
	Secret  string `json:"secret"`
	Enabled bool   `json:"enabled"`
}

// UpsertWebhook handles PUT /api/v1/settings/webhook (admin only).
func (h *SettingsHandler) UpsertWebhook(w http.ResponseWriter, r *http.Request) {
	var req upsertWebhookRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if err := validateUpsertWebhook(&req); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}

	ctx := r.Context()

	pairs := []struct {
		key   string
		value string
	}{
		{notification.KeyWebhookURL, req.URL},
		{notification.KeyWebhookEnabled, strconv.FormatBool(req.Enabled)},
	}
	if req.Secret != "" {
		// Blank secret means "keep the existing one" — it is write-only and
		// never echoed back to the client (see webhookResponse.Secret).
		pairs = append(pairs, struct{ key, value string }{notification.KeyWebhookSecret, req.Secret})
	}

	for _, p := range pairs {
		if err := h.settingsRepo.Set(ctx, p.key, db.EncryptedString(p.value)); err != nil {
			h.logger.Error("failed to save webhook setting",
				zap.String("key", p.key),
				zap.Error(err),
			)
			ErrInternal(w)
			return
		}
	}

	h.logger.Info("webhook settings updated")

	logAudit(r, h.auditRepo, h.logger, "settings.webhook.update", "settings", "", map[string]any{"enabled": req.Enabled})
	Ok(w, webhookResponse{
		Configured: true,
		URL:        req.URL,
		Secret:     "***",
		Enabled:    req.Enabled,
	})
}

// TestWebhook handles POST /api/v1/settings/webhook/test (admin only). It posts
// a "test" event to the URL of the form, saved or not, signed like real events.
// A blank secret means the stored one: it is an HMAC key and never leaves the
// server, so it can sign a request to any URL.
func (h *SettingsHandler) TestWebhook(w http.ResponseWriter, r *http.Request) {
	var req upsertWebhookRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Enabled = true // a URL is required for a test, enabled or not
	if err := validateUpsertWebhook(&req); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}

	secret := req.Secret
	if secret == "" {
		stored, err := h.settingsRepo.Get(r.Context(), notification.KeyWebhookSecret)
		if err != nil && !errors.Is(err, repositories.ErrNotFound) {
			h.logger.Error("failed to load webhook secret", zap.Error(err))
			ErrInternal(w)
			return
		}
		if stored != nil {
			secret = string(stored.Value)
		}
	}

	err := notification.SendTestWebhook(r.Context(), notification.WebhookConfig{URL: req.URL, Secret: secret})
	logAudit(r, h.auditRepo, h.logger, "settings.webhook.test", "settings", "", map[string]any{"ok": err == nil})
	if err != nil {
		ErrUnprocessable(w, err.Error())
		return
	}
	Ok(w, map[string]bool{"ok": true})
}

func validateUpsertWebhook(req *upsertWebhookRequest) error {
	if req.Enabled && req.URL == "" {
		return errors.New("url is required when webhook is enabled")
	}
	if req.URL != "" {
		u, err := url.Parse(req.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("url must be a valid http(s) URL")
		}
	}
	return nil
}

// =============================================================================
// Notification event settings
// =============================================================================

type notificationSettingsResponse struct {
	JobSuccess   bool `json:"job_success"`
	JobFailure   bool `json:"job_failure"`
	AgentOffline bool `json:"agent_offline"`
	AgentOnline  bool `json:"agent_online"`
	// EmailEnabled turns event notifications by email on or off. The webhook
	// has its own switch in the webhook settings.
	EmailEnabled bool `json:"email_enabled"`
	// ReportFrequency is how often the job report email is sent: "off",
	// "hourly", "daily", "weekly" or "monthly". ReportTime is the time of the
	// daily, weekly and monthly report, "HH:MM" in the server's time zone.
	ReportFrequency string `json:"report_frequency"`
	ReportTime      string `json:"report_time"`
	// ReportMinute is the minute past the hour of the hourly report, 0 to 59.
	ReportMinute int `json:"report_minute"`
	// ReportWeekday is the day of the weekly report, 0 (Sunday) to 6.
	ReportWeekday int `json:"report_weekday"`
	// ReportDay is the day of the month of the monthly report, 1 to 28.
	ReportDay int `json:"report_day"`
	// ServerTimezone names the server's time zone (e.g. "CET", "UTC"), so the
	// GUI can say in which zone ReportTime is. Read-only.
	ServerTimezone string `json:"server_timezone"`
}

// notificationSettingsFrom builds the response from the stored settings,
// with defaults applied.
func notificationSettingsFrom(idx map[string]string) notificationSettingsResponse {
	resp := notificationSettingsResponse{
		JobSuccess:      boolSetting(idx, notification.KeyEventJobSuccess, true),
		JobFailure:      boolSetting(idx, notification.KeyEventJobFailure, true),
		AgentOffline:    boolSetting(idx, notification.KeyEventAgentOffline, true),
		AgentOnline:     boolSetting(idx, notification.KeyEventAgentOnline, false),
		EmailEnabled:    boolSetting(idx, notification.KeyEmailEnabled, true),
		ReportFrequency: idx[jobreport.KeyFrequency],
		ReportTime:      idx[jobreport.KeyTime],
		ReportWeekday:   int(jobreport.DefaultWeekday),
		ReportDay:       1,
		ServerTimezone:  notification.ServerZone(),
	}
	if !jobreport.ValidFrequency(resp.ReportFrequency) {
		resp.ReportFrequency = jobreport.FrequencyOff
	}
	if _, _, err := jobreport.ParseTime(resp.ReportTime); err != nil {
		resp.ReportTime = jobreport.DefaultTime
	}
	if m, err := jobreport.ParseMinute(idx[jobreport.KeyMinute]); err == nil {
		resp.ReportMinute = m
	}
	if d, err := jobreport.ParseWeekday(idx[jobreport.KeyWeekday]); err == nil {
		resp.ReportWeekday = int(d)
	}
	if d, err := jobreport.ParseDay(idx[jobreport.KeyDay]); err == nil {
		resp.ReportDay = d
	}
	return resp
}

// GetNotificationSettings handles GET /api/v1/settings/notifications (admin only).
// Returns the current per-event toggle configuration with defaults applied.
func (h *SettingsHandler) GetNotificationSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := h.settingsRepo.GetMany(r.Context(), "notification.")
	if err != nil {
		h.logger.Error("failed to load notification event settings", zap.Error(err))
		ErrInternal(w)
		return
	}

	Ok(w, notificationSettingsFrom(settingsToMap(settings)))
}

type upsertNotificationSettingsRequest struct {
	JobSuccess   bool `json:"job_success"`
	JobFailure   bool `json:"job_failure"`
	AgentOffline bool `json:"agent_offline"`
	AgentOnline  bool `json:"agent_online"`
	// EmailEnabled is optional: when omitted the stored value is kept, so
	// clients that predate it do not turn email notifications off.
	EmailEnabled *bool `json:"email_enabled"`
	// ReportFrequency, ReportTime, ReportMinute, ReportWeekday and ReportDay
	// are optional like EmailEnabled.
	ReportFrequency *string `json:"report_frequency"`
	ReportTime      *string `json:"report_time"`
	ReportMinute    *int    `json:"report_minute"`
	ReportWeekday   *int    `json:"report_weekday"`
	ReportDay       *int    `json:"report_day"`
}

// UpsertNotificationSettings handles PUT /api/v1/settings/notifications (admin only).
func (h *SettingsHandler) UpsertNotificationSettings(w http.ResponseWriter, r *http.Request) {
	var req upsertNotificationSettingsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ReportFrequency != nil && !jobreport.ValidFrequency(*req.ReportFrequency) {
		ErrBadRequest(w, "report_frequency must be off, hourly, daily, weekly or monthly")
		return
	}
	if req.ReportTime != nil {
		if _, _, err := jobreport.ParseTime(*req.ReportTime); err != nil {
			ErrBadRequest(w, "report_time must be HH:MM")
			return
		}
	}
	if req.ReportMinute != nil && !jobreport.ValidMinute(*req.ReportMinute) {
		ErrBadRequest(w, "report_minute must be 0 to 59")
		return
	}
	if req.ReportWeekday != nil && !jobreport.ValidWeekday(*req.ReportWeekday) {
		ErrBadRequest(w, "report_weekday must be 0 (Sunday) to 6 (Saturday)")
		return
	}
	if req.ReportDay != nil && !jobreport.ValidDay(*req.ReportDay) {
		ErrBadRequest(w, "report_day must be 1 to "+strconv.Itoa(jobreport.MaxDay))
		return
	}

	ctx := r.Context()
	// The schedule before the change: the GUI sends it with every save, and
	// the report is rescheduled only when it changed.
	prev, err := h.settingsRepo.GetMany(ctx, "notification.")
	if err != nil {
		h.logger.Error("failed to load notification settings", zap.Error(err))
		ErrInternal(w)
		return
	}
	before := notificationSettingsFrom(settingsToMap(prev))

	pairs := []struct {
		key   string
		value string
	}{
		{notification.KeyEventJobSuccess, strconv.FormatBool(req.JobSuccess)},
		{notification.KeyEventJobFailure, strconv.FormatBool(req.JobFailure)},
		{notification.KeyEventAgentOffline, strconv.FormatBool(req.AgentOffline)},
		{notification.KeyEventAgentOnline, strconv.FormatBool(req.AgentOnline)},
	}
	if req.EmailEnabled != nil {
		pairs = append(pairs, struct {
			key   string
			value string
		}{notification.KeyEmailEnabled, strconv.FormatBool(*req.EmailEnabled)})
	}
	if req.ReportFrequency != nil {
		pairs = append(pairs, struct {
			key   string
			value string
		}{jobreport.KeyFrequency, *req.ReportFrequency})
	}
	if req.ReportTime != nil {
		pairs = append(pairs, struct {
			key   string
			value string
		}{jobreport.KeyTime, *req.ReportTime})
	}
	if req.ReportMinute != nil {
		pairs = append(pairs, struct {
			key   string
			value string
		}{jobreport.KeyMinute, strconv.Itoa(*req.ReportMinute)})
	}
	if req.ReportWeekday != nil {
		pairs = append(pairs, struct {
			key   string
			value string
		}{jobreport.KeyWeekday, strconv.Itoa(*req.ReportWeekday)})
	}
	if req.ReportDay != nil {
		pairs = append(pairs, struct {
			key   string
			value string
		}{jobreport.KeyDay, strconv.Itoa(*req.ReportDay)})
	}
	for _, p := range pairs {
		if err := h.settingsRepo.Set(ctx, p.key, db.EncryptedString(p.value)); err != nil {
			h.logger.Error("failed to save notification event setting",
				zap.String("key", p.key),
				zap.Error(err),
			)
			ErrInternal(w)
			return
		}
	}

	// Answer with the stored settings: the request may have left some out.
	stored, err := h.settingsRepo.GetMany(ctx, "notification.")
	if err != nil {
		h.logger.Error("failed to load notification settings", zap.Error(err))
		ErrInternal(w)
		return
	}
	resp := notificationSettingsFrom(settingsToMap(stored))

	// The settings are saved at this point. A failed reschedule is logged but
	// not answered as an error: the new schedule then applies at the next
	// server start.
	scheduleChanged := resp.ReportFrequency != before.ReportFrequency ||
		resp.ReportTime != before.ReportTime ||
		resp.ReportMinute != before.ReportMinute ||
		resp.ReportWeekday != before.ReportWeekday ||
		resp.ReportDay != before.ReportDay
	if scheduleChanged && h.jobReport != nil {
		if err := h.jobReport.Reload(ctx); err != nil {
			h.logger.Error("failed to reschedule job report, the saved schedule applies at the next server start", zap.Error(err))
		}
	}

	logAudit(r, h.auditRepo, h.logger, "settings.notifications.update", "settings", "",
		map[string]any{"email_enabled": resp.EmailEnabled, "report_frequency": resp.ReportFrequency, "report_time": resp.ReportTime, "report_minute": resp.ReportMinute,
			"report_weekday": resp.ReportWeekday, "report_day": resp.ReportDay})
	Ok(w, resp)
}

// =============================================================================
// Job-log retention settings
// =============================================================================

// maxRetentionDays caps the retention window at a sane upper bound (~10 years).
const maxRetentionDays = 3650

type logRetentionSettings struct {
	InfoDays      int `json:"info_days"`
	WarnErrorDays int `json:"warn_error_days"`
}

// GetLogRetention handles GET /api/v1/settings/logs (admin only).
// Returns the current retention windows in days. 0 means "keep forever".
func (h *SettingsHandler) GetLogRetention(w http.ResponseWriter, r *http.Request) {
	settings, err := h.settingsRepo.GetMany(r.Context(), "logs.retention.")
	if err != nil {
		h.logger.Error("failed to load log retention settings", zap.Error(err))
		ErrInternal(w)
		return
	}

	idx := settingsToMap(settings)
	Ok(w, logRetentionSettings{
		InfoDays:      intSetting(idx, logretention.KeyInfoRetentionDays),
		WarnErrorDays: intSetting(idx, logretention.KeyWarnErrorRetentionDays),
	})
}

// UpsertLogRetention handles PUT /api/v1/settings/logs (admin only).
func (h *SettingsHandler) UpsertLogRetention(w http.ResponseWriter, r *http.Request) {
	var req logRetentionSettings
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.InfoDays < 0 || req.WarnErrorDays < 0 {
		ErrBadRequest(w, "retention days must be zero or greater")
		return
	}
	if req.InfoDays > maxRetentionDays || req.WarnErrorDays > maxRetentionDays {
		ErrBadRequest(w, "retention days is too large")
		return
	}

	ctx := r.Context()
	pairs := []struct {
		key   string
		value string
	}{
		{logretention.KeyInfoRetentionDays, strconv.Itoa(req.InfoDays)},
		{logretention.KeyWarnErrorRetentionDays, strconv.Itoa(req.WarnErrorDays)},
	}
	for _, p := range pairs {
		if err := h.settingsRepo.Set(ctx, p.key, db.EncryptedString(p.value)); err != nil {
			h.logger.Error("failed to save log retention setting",
				zap.String("key", p.key),
				zap.Error(err),
			)
			ErrInternal(w)
			return
		}
	}

	logAudit(r, h.auditRepo, h.logger, "settings.logs.update", "settings", "", map[string]any{
		"info_days":       req.InfoDays,
		"warn_error_days": req.WarnErrorDays,
	})
	Ok(w, req)
}

// PruneLogsNow handles POST /api/v1/settings/logs/prune (admin only). It runs a
// retention sweep immediately using the currently saved settings, so an admin
// with an already-bloated database does not have to wait for the daily run.
func (h *SettingsHandler) PruneLogsNow(w http.ResponseWriter, r *http.Request) {
	if h.logPruner == nil {
		ErrServiceUnavailable(w, "log retention is not available")
		return
	}
	deleted, err := h.logPruner.RunOnce(r.Context())
	if err != nil {
		h.logger.Error("manual log prune failed", zap.Error(err))
		ErrInternal(w)
		return
	}
	logAudit(r, h.auditRepo, h.logger, "settings.logs.prune", "settings", "", map[string]any{
		"deleted": deleted,
	})
	Ok(w, map[string]any{"deleted": deleted})
}

// =============================================================================
// Job queue settings
// =============================================================================

// jobQueueSettings configures the destination queue (issue #285): how long a
// job may wait for a busy destination before it is failed. 0 disables the
// timeout.
type jobQueueSettings struct {
	TimeoutMinutes int `json:"timeout_minutes"`
}

// GetJobQueue handles GET /api/v1/settings/jobs-queue (admin only).
func (h *SettingsHandler) GetJobQueue(w http.ResponseWriter, r *http.Request) {
	Ok(w, jobQueueSettings{TimeoutMinutes: destqueue.TimeoutMinutes(r.Context(), h.settingsRepo)})
}

// UpsertJobQueue handles PUT /api/v1/settings/jobs-queue (admin only).
func (h *SettingsHandler) UpsertJobQueue(w http.ResponseWriter, r *http.Request) {
	var req jobQueueSettings
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.TimeoutMinutes < 0 || req.TimeoutMinutes > destqueue.MaxTimeoutMinutes {
		ErrBadRequest(w, fmt.Sprintf("timeout_minutes must be between 0 and %d", destqueue.MaxTimeoutMinutes))
		return
	}

	if err := h.settingsRepo.Set(r.Context(), destqueue.KeyTimeoutMinutes, db.EncryptedString(strconv.Itoa(req.TimeoutMinutes))); err != nil {
		h.logger.Error("failed to save job queue setting", zap.Error(err))
		ErrInternal(w)
		return
	}

	logAudit(r, h.auditRepo, h.logger, "settings.jobs_queue.update", "settings", "", map[string]any{
		"timeout_minutes": req.TimeoutMinutes,
	})
	Ok(w, req)
}

// =============================================================================
// Snapshot sync settings
// =============================================================================

// maxSnapshotSyncIntervalHours caps the periodic snapshot sync interval at 30 days.
const maxSnapshotSyncIntervalHours = 720

type snapshotSyncSettings struct {
	IntervalHours int `json:"interval_hours"`
}

// GetSnapshotSync handles GET /api/v1/settings/snapshot-sync (admin only).
// Returns how often, in hours, every destination is synced with its
// repository. 0 means the periodic sync is disabled.
func (h *SettingsHandler) GetSnapshotSync(w http.ResponseWriter, r *http.Request) {
	settings, err := h.settingsRepo.GetMany(r.Context(), snapshotsync.KeyIntervalHours)
	if err != nil {
		h.logger.Error("failed to load snapshot sync settings", zap.Error(err))
		ErrInternal(w)
		return
	}

	Ok(w, snapshotSyncSettings{
		IntervalHours: intSetting(settingsToMap(settings), snapshotsync.KeyIntervalHours),
	})
}

// UpsertSnapshotSync handles PUT /api/v1/settings/snapshot-sync (admin only).
func (h *SettingsHandler) UpsertSnapshotSync(w http.ResponseWriter, r *http.Request) {
	var req snapshotSyncSettings
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.IntervalHours < 0 || req.IntervalHours > maxSnapshotSyncIntervalHours {
		ErrBadRequest(w, "interval_hours must be between 0 and "+strconv.Itoa(maxSnapshotSyncIntervalHours))
		return
	}

	if err := h.settingsRepo.Set(r.Context(), snapshotsync.KeyIntervalHours, db.EncryptedString(strconv.Itoa(req.IntervalHours))); err != nil {
		h.logger.Error("failed to save snapshot sync setting", zap.Error(err))
		ErrInternal(w)
		return
	}

	logAudit(r, h.auditRepo, h.logger, "settings.snapshot_sync.update", "settings", "", map[string]any{
		"interval_hours": req.IntervalHours,
	})
	Ok(w, req)
}

// =============================================================================
// Internal helpers
// =============================================================================

func splitRecipients(raw string) []string {
	if raw == "" {
		return []string{}
	}
	var out []string
	for _, r := range strings.Split(raw, ",") {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out
}

// intSetting parses a stored setting as a non-negative int, returning 0 when the
// key is absent or unparseable.
func intSetting(idx map[string]string, key string) int {
	v, ok := idx[key]
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func boolSetting(idx map[string]string, key string, defaultVal bool) bool {
	v, ok := idx[key]
	if !ok {
		return defaultVal
	}
	return v == "true"
}

func settingsToMap(settings []db.Setting) map[string]string {
	m := make(map[string]string, len(settings))
	for _, s := range settings {
		m[s.Key] = string(s.Value)
	}
	return m
}
