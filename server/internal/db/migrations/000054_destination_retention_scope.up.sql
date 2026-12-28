-- Retention scope per destination (issue #559).
--
-- retention_scope is 'policies' (a sweep forgets the snapshots of the
-- attached policies only, one policy tag at a time) or 'repository' (the
-- sweep then runs one more forget over the whole repository, so imported
-- snapshots and those of detached policies are pruned too). The repository
-- pass groups snapshots by retention_group_by ('host,paths,tags' or
-- 'host,paths') and is narrowed by retention_hosts and retention_tags, JSON
-- arrays, empty for every snapshot.
--
-- Every existing destination keeps the 'policies' scope, so its sweeps
-- forget exactly what they did.
ALTER TABLE destinations ADD COLUMN retention_scope TEXT NOT NULL DEFAULT 'policies';
ALTER TABLE destinations ADD COLUMN retention_group_by TEXT NOT NULL DEFAULT 'host,paths,tags';
ALTER TABLE destinations ADD COLUMN retention_hosts TEXT NOT NULL DEFAULT '[]';
ALTER TABLE destinations ADD COLUMN retention_tags TEXT NOT NULL DEFAULT '[]';

-- Whether the agent reported AgentCapabilities.repository_retention at its
-- last registration: it runs the repository-wide pass and its preview.
ALTER TABLE agents ADD COLUMN repository_retention_available BOOLEAN NOT NULL DEFAULT FALSE;
