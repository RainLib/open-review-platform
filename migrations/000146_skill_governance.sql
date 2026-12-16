-- Empty scope denotes the workspace default. No wildcard repository matching.
ALTER TABLE policy_skill_bindings ADD CONSTRAINT policy_skill_scope_shape CHECK (
 (provider='' AND api_base_url='' AND repository='') OR
 (provider<>'' AND api_base_url<>'' AND repository<>'')
);
ALTER TABLE policy_skills ADD COLUMN samples jsonb NOT NULL DEFAULT '[]'
 CHECK(jsonb_typeof(samples)='array');
CREATE INDEX policy_skill_resolve ON policy_skill_bindings(tenant_id,stage,provider,api_base_url,repository,branch) WHERE active;
CREATE INDEX policy_skill_version_usage ON policy_skill_bindings(tenant_id,skill_id) WHERE active;
ALTER TABLE agent_task_attempts ADD COLUMN skill_skipped text[] NOT NULL DEFAULT '{}';
ALTER TABLE agent_session_turns ADD COLUMN skill_skipped text[] NOT NULL DEFAULT '{}';
ALTER TABLE agent_session_turns ADD COLUMN skill_missing text[] NOT NULL DEFAULT '{}';
ALTER TABLE policy_skill_bindings ADD COLUMN rule_version_id uuid REFERENCES rule_versions(id);
ALTER TABLE policy_skill_bindings ADD CONSTRAINT policy_skill_rule_stage CHECK (rule_version_id IS NULL OR stage='review');
