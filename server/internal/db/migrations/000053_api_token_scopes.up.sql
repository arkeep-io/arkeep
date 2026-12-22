-- Migration: 000053_api_token_scopes
-- API token scopes (ADR 0030). api_tokens.scope (000048) now holds 'read',
-- 'operate' or 'write'; existing tokens keep 'read', so they stay read-only.
--
-- Every entry of the audit log written for a request made with an API token
-- records which token: api_token_id and api_token_name, the name at the time,
-- so the entry still says which token it was after the token is revoked. No FK:
-- revoking a token deletes its row, and the audit log keeps its entries. Both
-- stay NULL and '' for a session.
ALTER TABLE audit_log ADD COLUMN api_token_id TEXT;
ALTER TABLE audit_log ADD COLUMN api_token_name TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_audit_log_api_token_id ON audit_log (api_token_id);
