-- ADR-0235: every tool call of a Run without its text, so dashboards and
-- people can count what agents run, how long it takes and what goes wrong.
-- ploegd derives the rows from run_transcript_entries, again when a Run's
-- transcript grew or when a newer ploegd reads outputs better. call_id is the
-- Harness's own text, so dashboards do not get it.
CREATE TABLE run_tool_calls (
    run_id          BIGINT      NOT NULL REFERENCES agent_runs (id) ON DELETE CASCADE,
    call_id         TEXT        NOT NULL,
    seq             INTEGER     NOT NULL,
    started_at      TIMESTAMPTZ NOT NULL,
    finished_at     TIMESTAMPTZ,
    tool            TEXT        NOT NULL,
    kind            TEXT        NOT NULL,
    program         TEXT        NOT NULL,
    missing_program TEXT        NOT NULL,
    skill           TEXT        NOT NULL,
    status          TEXT        NOT NULL,
    exit_code       INTEGER,
    symptom         TEXT        NOT NULL,
    failure         TEXT        NOT NULL,
    output_bytes    BIGINT      NOT NULL,
    PRIMARY KEY (run_id, call_id)
);

CREATE INDEX run_tool_calls_started ON run_tool_calls (started_at);

ALTER TABLE run_transcript_totals
    ADD COLUMN calls_entries INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN calls_reader  INTEGER NOT NULL DEFAULT 0;

CREATE VIEW run_offered_skills AS
SELECT r.id AS run_id, s.name, s.source, COALESCE(s."from", '') AS comes_from
FROM agent_runs r CROSS JOIN LATERAL jsonb_to_recordset(r.equipment -> 'skills') AS s (name TEXT, source TEXT, "from" TEXT)
WHERE jsonb_typeof(r.equipment -> 'skills') = 'array';

CREATE VIEW run_offered_tools AS
SELECT r.id AS run_id, t.name, t.source
FROM agent_runs r CROSS JOIN LATERAL jsonb_to_recordset(r.equipment -> 'tools') AS t (name TEXT, source TEXT)
WHERE jsonb_typeof(r.equipment -> 'tools') = 'array';

-- One row per Run with the figures every dashboard counts with, so two boards
-- cannot disagree about them. result says who ended the Run: the agent
-- (finished, stuck, agent_failed), the platform under it (platform_failed) or
-- a person (yielded). read_tokens is all input the model read: Claude Code
-- reports its cached input beside inputTokens, the other agents inside it, and
-- an ACP agent that tells only how full its context is told no input at all.
CREATE VIEW run_facts AS
SELECT r.id AS run_id, r.work_item_id, r.shift_id, r.team, r.role, r.round, r.writes, r.shadow, r.verdict,
    COALESCE(NULLIF(r.harness_profile, ''), NULLIF(r.harness, ''), 'unknown') AS agent,
    COALESCE(NULLIF(r.harness_version, ''), 'unknown') AS agent_version,
    COALESCE(NULLIF(r.model_selected, ''), NULLIF(r.configured_model, ''), 'unknown') AS model,
    COALESCE(NULLIF(r.ploegd_version, ''), 'unknown') AS ploegd_version,
    r.outcome, r.failure_reason,
    CASE
        WHEN r.state = 'running' THEN 'running'
        WHEN r.outcome = 'yielded' THEN 'yielded'
        WHEN r.outcome = 'stuck' THEN 'stuck'
        WHEN r.outcome = 'failed' AND r.failure_reason IN ('infra_node', 'infra_llm', 'lease_lost', 'shared_budget_spent') THEN 'platform_failed'
        WHEN r.outcome = 'failed' THEN 'agent_failed'
        ELSE 'finished'
    END AS result,
    r.started_at, r.prompt_started_at, r.finished_at,
    EXTRACT(EPOCH FROM r.prompt_started_at - r.started_at)::float8 AS start_seconds,
    EXTRACT(EPOCH FROM r.finished_at - COALESCE(r.prompt_started_at, r.started_at))::float8 AS work_seconds,
    (r.usage ->> 'apiDurationMs')::float8 / 1000 AS model_seconds,
    (r.usage ->> 'turns')::bigint AS turns,
    CASE
        WHEN u.input IS NULL OR u.input = 0 THEN NULL
        WHEN u.output = 0 AND u.input = u.peak THEN NULL
        WHEN r.harness = 'claude-code' THEN u.input + COALESCE(u.cached, 0) + COALESCE(u.cache_written, 0)
        ELSE u.input
    END AS read_tokens,
    u.cached AS cached_tokens, NULLIF(u.output, 0) AS written_tokens,
    u.peak AS peak_context_tokens, NULLIF(u.context_window, 0) AS context_window_tokens,
    COALESCE(a.settled_spend, a.reconciled_spend, a.observed_spend)::float8 AS cost_usd
FROM agent_runs r
LEFT JOIN run_llm_accounts a ON a.run_token = r.run_token
CROSS JOIN LATERAL (SELECT
    (r.usage ->> 'inputTokens')::bigint AS input, COALESCE((r.usage ->> 'outputTokens')::bigint, 0) AS output,
    (r.usage ->> 'cacheReadInputTokens')::bigint AS cached, (r.usage ->> 'cacheCreationInputTokens')::bigint AS cache_written,
    (r.usage ->> 'peakContextTokens')::bigint AS peak, (r.usage ->> 'contextWindowTokens')::bigint AS context_window) u
WHERE r.state <> 'pending' AND r.started_at IS NOT NULL;

CREATE OR REPLACE FUNCTION ploeg_grant_observer() RETURNS boolean
LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ploeg_observer') THEN
        RETURN false;
    END IF;

    GRANT SELECT ON shifts, pull_requests, pull_request_reviews, pull_request_events,
        pull_request_ci_runs, pull_request_deployments, pull_request_reverts,
        deployments, deployment_checks, status_transitions, inference_allowances,
        forge_ci_gates, run_transcript_totals
        TO ploeg_observer;

    GRANT SELECT (id, provider, external_id, revision, team, state, origin, priority,
        attempts, title, url, created_at, updated_at, next_eligible_at, infra_failures,
        external_scope, target_forge, target_owner, target_repo, target_base_branch,
        route_rule, operator_owned, source_work_item_id, source_branch, source_pr,
        source_run_id, root_work_item_id, depth, ready, created_kind, budget_usd,
        route_hint, tracker_created_at, estimate_seconds, tracker_checked_at,
        harness_requested, model_requested, dependencies_checked_at, acts_for, handed_by,
        review_requeues, acts_for_proof, acts_for_act, kind, team_id, version_of, role_choices)
        ON work_items TO ploeg_observer;

    GRANT SELECT (id, work_item_id, team, started_at, finished_at, outcome, links,
        usage, failure_reason, shift_id, role, round, writes, state, expires_at,
        authorized, verdict, evidence_version, delivery_source, trace_alias,
        configured_model, harness, harness_profile, plan_hash, ploegd_version, shadow,
        harness_version, harness_recorded_at, harness_requested, model_selected,
        prompt_started_at, limit_prompt_seconds, limit_idle_seconds, board_claimed_at,
        board_briefed_at, carrier, yields, yield_requested_at, team_id)
        ON agent_runs TO ploeg_observer;

    GRANT SELECT (work_item_id, team, shift_id, expires_at, renewed_at, team_id)
        ON leases TO ploeg_observer;

    GRANT SELECT (alias, authorized, models, ttl_seconds, state, observed_spend,
        reconciled_spend, updated_at, settled_at, settled_spend, corrections_until,
        cost_known, gateway_team_id, mcp_access_groups)
        ON run_llm_accounts TO ploeg_observer;

    GRANT SELECT (id, previous_spend, spend, recorded_at)
        ON run_llm_adjustments TO ploeg_observer;

    GRANT SELECT (shift_id, reserved) ON run_budget_holds TO ploeg_observer;

    GRANT SELECT (id, work_item_id, phase, created_at, node_name, pod_uid)
        ON checkpoints TO ploeg_observer;

    GRANT SELECT (id, work_item_id, gate, status, actor, at, received_at)
        ON gate_transitions TO ploeg_observer;

    GRANT SELECT (id, work_item_id, provider, repo, pr, reviewer, received_at, shift_id,
        round, state, head_sha)
        ON work_item_reviews TO ploeg_observer;

    GRANT SELECT (id, at, actor, action, work_item_id) ON audit_log TO ploeg_observer;

    GRANT SELECT (id, tenant, port, kind, instance, method, state, invalid_reason,
        expires_at, hand_over_agent, revision, created_at, updated_at, reconnected_at,
        last_probe_at, removed_at)
        ON connections TO ploeg_observer;

    IF to_regclass('tracker_bindings') IS NOT NULL THEN
        EXECUTE 'GRANT SELECT (id, tenant, team, connection, scope_id, default_target,
            allow_targets, harness, versions, role_choices, revision, state, invalid_reason, webhook_state, webhook_id,
            webhook_source, created_at, updated_at, removed_at, team_id, paused_at)
            ON tracker_bindings TO ploeg_observer';
    END IF;

    GRANT SELECT (id, work_item_id, shift_id, round, consumer, actor, audit_actor,
        expected_shift_id, branch, requested_at, yielded_at, yielded_commit,
        work_in_progress, pushed, handed_back_at, handed_back_shift_id)
        ON work_item_take_overs TO ploeg_observer;

    GRANT SELECT (id, tenant, team, connection, scope_id, default_target,
        allow_targets, harness, versions, role_choices, revision, state, invalid_reason, webhook_state, webhook_id,
        webhook_source, created_at, updated_at, removed_at, team_id, paused_at)
        ON tracker_bindings TO ploeg_observer;

    GRANT SELECT (id, tenant, target_key, connection, forge, repository, repository_id,
        branch, revision, state, invalid_reason, created_at, updated_at, removed_at)
        ON work_targets TO ploeg_observer;

    GRANT SELECT (id, tenant, source, revision, state, shadowed_by, invalid_reason,
        draining_since, created_at, updated_at, removed_at)
        ON teams TO ploeg_observer;

    GRANT SELECT (team_id, tenant, key, kind, since, released_at)
        ON team_keys TO ploeg_observer;

    GRANT SELECT (run_id, seq, started_at, finished_at, tool, kind, program,
        missing_program, skill, status, exit_code, symptom, failure, output_bytes)
        ON run_tool_calls TO ploeg_observer;

    GRANT SELECT ON run_facts, run_offered_skills, run_offered_tools TO ploeg_observer;

    RETURN true;
END
$$;

SELECT ploeg_grant_observer();
