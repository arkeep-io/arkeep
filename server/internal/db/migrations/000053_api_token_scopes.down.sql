-- Tokens with a scope other than 'read' did not exist before 000053: drop
-- them rather than turn them into read-only tokens their owners did not ask for.
DELETE FROM api_tokens WHERE scope <> 'read';
DROP INDEX IF EXISTS idx_audit_log_api_token_id;
ALTER TABLE audit_log DROP COLUMN api_token_name;
ALTER TABLE audit_log DROP COLUMN api_token_id;
