SELECT setseed(0.42);

CREATE TEMP TABLE invented_agents (name TEXT, harness TEXT, share INT, old_version TEXT, new_version TEXT,
    shell TEXT, reads TEXT, edits TEXT, searches TEXT, think FLOAT, slip FLOAT, opens FLOAT, refused FLOAT);
INSERT INTO invented_agents VALUES
    ('claude-code',            'claude-code',            26, '2.1.340', '2.1.358', 'Bash',     'Read',        'Edit',        'Grep',   11, 0.05, 0.75, 0.002),
    ('opencode',               'acp',                    22, '2.6.5',   '2.6.7',   'bash',     'read',        'edit',        'grep',   12, 0.07, 0.35, 0.006),
    ('openhands',              'acp',                    20, '1.15.2',  '1.16.0',  'terminal', 'file_editor', 'file_editor', 'grep',   17, 0.09, 0.20, 0.060),
    ('openhands-agent-server', 'openhands-agent-server', 10, '1.72.0',  '1.73.1',  'terminal', 'file_editor', 'file_editor', 'glob',   15, 0.07, 0.30, 0.008),
    ('codex',                  'acp',                    8,  '2.17.1',  '2.18.0',  'shell',    'shell',       'apply_patch', 'shell',  13, 0.05, 0.25, 0.004),
    ('pi',                     'acp',                    5,  '1.11.4',  '1.12.0',  'bash',     'read',        'edit',        'bash',   9,  0.08, 0.10, 0.010),
    ('goose',                  'acp',                    4,  '1.40.0',  '1.42.1',  'shell',    'text_editor', 'text_editor', 'shell',  16, 0.11, 0.05, 0.020),
    ('qwen-code',              'acp',                    3,  '0.31.2',  '0.32.0',  'run_shell_command', 'read_file', 'replace', 'grep_search', 14, 0.12, 0.15, 0.030),
    ('hermes',                 'acp',                    2,  '0.9.1',   '0.9.3',   'terminal', 'read_file',   'patch',       'search_files', 18, 0.14, 0.05, 0.030);

CREATE TEMP TABLE invented_programs (name TEXT, share INT, seconds FLOAT, output INT, exits FLOAT);
INSERT INTO invented_programs VALUES
    ('git', 26, 0.5, 900, 0.02), ('ls', 12, 0.1, 700, 0.03), ('rg', 11, 0.3, 4200, 0.04), ('cat', 9, 0.1, 6500, 0.02),
    ('npm', 9, 38, 7800, 0.16), ('php', 7, 6, 1800, 0.10), ('go', 6, 52, 5200, 0.14), ('sed', 5, 0.1, 5400, 0.01),
    ('find', 4, 1.4, 3000, 0.03), ('python3', 4, 2.2, 1100, 0.08), ('node', 3, 4, 1500, 0.09), ('curl', 2, 7, 900, 0.30),
    ('make', 2, 24, 3600, 0.20), ('other', 2, 1.5, 1300, 0.10);

CREATE TEMP TABLE invented_skills (name TEXT, source TEXT, comes_from TEXT, wanted FLOAT);
INSERT INTO invented_skills VALUES
    ('working-on-a-task', 'ploeg', '', 0.9), ('code-review', 'registry', 'shared', 0.45), ('testing', 'registry', 'shared', 0.4),
    ('design-tokens', 'repository', '.agents/skills', 0.3), ('glossary', 'repository', '.agents/skills', 0.12),
    ('database-changes', 'repository', '.agents/skills', 0.1), ('release-notes', 'repository', '.agents/skills', 0.02),
    ('video-encoding', 'repository', '.agents/skills', 0), ('mobile-release', 'repository', '.agents/skills', 0),
    ('accessibility', 'plugin', 'design', 0.05), ('charts', 'plugin', 'design', 0), ('email-templates', 'plugin', 'design', 0);

CREATE FUNCTION pg_temp.pick_program() RETURNS TEXT LANGUAGE sql VOLATILE AS
$$ SELECT name FROM invented_programs ORDER BY -ln(1 - random()) / share LIMIT 1 $$;

DO $$
DECLARE
    a invented_agents; prog invented_programs; skill RECORD;
    item BIGINT; run BIGINT; began TIMESTAMPTZ; clock TIMESTAMPTZ; done TIMESTAMPTZ;
    n INT; calls INT; pick FLOAT; took FLOAT; slow FLOAT; tool TEXT; kind TEXT; program TEXT; missing TEXT; failure TEXT; code INT; size BIGINT;
    model TEXT; result TEXT; reason TEXT; reads BIGINT; wrote BIGINT; peak BIGINT; team TEXT; role TEXT; writer BOOLEAN; token TEXT; opened TEXT;
    model_seconds FLOAT; versions INT; first_item BIGINT; many BOOLEAN;
BEGIN
    FOR n IN 1..620 LOOP
        many := n % 9 = 0;
        first_item := NULL;
        FOR versions IN 1..(CASE WHEN many THEN 3 ELSE 1 END) LOOP
            SELECT * INTO a FROM invented_agents ORDER BY -ln(1 - random()) / share LIMIT 1;
            IF many THEN
                SELECT * INTO a FROM invented_agents WHERE name = (ARRAY['claude-code', 'opencode', 'openhands'])[versions];
            END IF;
            began := date_trunc('day', now()) - make_interval(days => 13 - (n * 14 / 621)) + make_interval(secs => 25200 + random() * 39600);
            IF began > now() - interval '2 hours' THEN began := now() - make_interval(secs => 7200 + random() * 14400); END IF;
            team := (ARRAY['shop', 'portal', 'platform'])[1 + (n % 3)];
            IF first_item IS NULL OR many THEN
                INSERT INTO work_items (provider, external_id, team, state, title, target_owner, target_repo, created_at, version_of)
                VALUES ('invented', n || '-' || versions, team, 'done', 'Invented task ' || n, 'invented', team, began - interval '10 minutes', first_item)
                RETURNING id INTO item;
                first_item := COALESCE(first_item, item);
            END IF;
            FOREACH role IN ARRAY ARRAY['builder', 'tester', 'reviewer'] LOOP
                CONTINUE WHEN role = 'tester' AND random() < 0.4;
                writer := role <> 'reviewer';
                token := md5('invented-' || n || '-' || versions || '-' || role);
                model := CASE WHEN role = 'reviewer' AND n % 4 = 0 THEN 'cloud-large' WHEN n % 11 = 0 THEN 'cloud-large' ELSE 'local-medium' END;
                calls := GREATEST(3, (CASE role WHEN 'builder' THEN 48 WHEN 'tester' THEN 26 ELSE 14 END * (0.4 + random() * 1.3))::int);
                clock := began + make_interval(secs => 20 + random() * 90);
                pick := random();
                result := CASE WHEN pick < 0.87 - a.slip * 0.6 THEN CASE WHEN writer THEN 'pr_opened' ELSE 'no_change_needed' END
                    WHEN pick < 0.94 THEN 'stuck' ELSE 'failed' END;
                reason := CASE WHEN result = 'failed' THEN (ARRAY['agent_error', 'timeout', 'idle', 'infra_llm', 'lease_lost', 'agent_error'])[1 + floor(random() * 6)::int] END;
                INSERT INTO agent_runs (work_item_id, team, run_token, role, writes, state, started_at, prompt_started_at, finished_at, outcome, failure_reason,
                    harness, harness_profile, harness_version, configured_model, ploegd_version, equipment)
                VALUES (item, team, token, role, writer, 'finished', began, clock, clock, result, reason,
                    a.harness, a.name, CASE WHEN began > now() - make_interval(days => 5 + length(a.name) % 4) THEN a.new_version ELSE a.old_version END, model,
                    CASE WHEN began > now() - interval '4 days' THEN 'v0.2.0' ELSE 'v0.1.9' END,
                    jsonb_build_object('skills', (SELECT jsonb_agg(jsonb_build_object('name', s.name, 'source', s.source, 'from', s.comes_from))
                            FROM invented_skills s WHERE s.source <> 'plugin' OR a.name = 'claude-code'),
                        'tools', jsonb_build_array(jsonb_build_object('name', 'issue-tracker', 'source', 'registry'), jsonb_build_object('name', 'read-docs', 'source', 'gateway'))))
                RETURNING id INTO run;
                peak := 14000; reads := 0; wrote := 0; model_seconds := 0; opened := NULL;
                FOR skill IN SELECT s.name FROM invented_skills s WHERE (s.source <> 'plugin' OR a.name = 'claude-code') AND random() < s.wanted * a.opens LOOP
                    clock := clock + make_interval(secs => 3 + random() * 6);
                    size := 2000 + random() * 6000;
                    INSERT INTO run_tool_calls VALUES (run, 'skill-' || skill.name, (SELECT count(*) FROM run_tool_calls c WHERE c.run_id = run) + 1, clock,
                        clock + interval '40 milliseconds', CASE WHEN a.name = 'claude-code' THEN 'Skill' ELSE a.reads END, 'read', '', '', skill.name, 'completed', NULL, '', '', size);
                    peak := peak + size / 4;
                END LOOP;
                FOR pick IN SELECT random() FROM generate_series(1, calls) LOOP
                    slow := a.think * (0.3 + random() * 1.5) * CASE WHEN model = 'local-medium' AND extract(hour FROM began) BETWEEN 12 AND 15 THEN 2.6 ELSE 1 END;
                    clock := clock + make_interval(secs => slow);
                    model_seconds := model_seconds + slow;
                    program := ''; missing := ''; failure := ''; code := NULL; took := 0.05 + random() * 0.2; size := 400 + random() * 5000;
                    IF pick < 0.52 THEN
                        tool := a.shell; kind := 'execute'; program := pg_temp.pick_program();
                        SELECT * INTO prog FROM invented_programs p WHERE p.name = program;
                        took := prog.seconds * (0.3 + random() * 1.9); size := prog.output * (0.2 + random() * 3); code := 0;
                        IF program = 'python3' AND a.name = 'claude-code' AND began < now() - interval '3 days' THEN
                            missing := 'python3'; failure := 'command_not_found'; code := 127; took := 0.03; size := 60;
                        ELSIF random() < 0.012 THEN
                            missing := (ARRAY['jq', 'composer', 'yarn', 'docker'])[1 + floor(random() * 4)::int]; program := 'other'; failure := 'command_not_found'; code := 127; size := 60;
                        ELSIF program = 'curl' AND random() < prog.exits THEN failure := 'no_route'; code := 6;
                        ELSIF random() < prog.exits THEN failure := 'nonzero_exit'; code := 1 + floor(random() * 2)::int;
                        ELSIF random() < 0.004 THEN failure := 'timed_out'; took := 600; code := NULL;
                        END IF;
                    ELSIF pick < 0.76 THEN tool := a.reads; kind := 'read'; size := 1500 + random() * 14000;
                        IF random() < a.slip * 0.7 THEN failure := 'missing_file'; size := 90; END IF;
                    ELSIF pick < 0.92 THEN tool := a.edits; kind := 'edit'; size := 200 + random() * 700;
                        IF random() < a.slip * 1.4 THEN failure := 'edit_mismatch'; END IF;
                    ELSIF pick < 0.985 THEN tool := a.searches; kind := 'search'; size := 600 + random() * 9000;
                    ELSE tool := 'issue-tracker_get'; kind := 'other'; took := 0.6 + random(); size := 900 + random() * 1500;
                    END IF;
                    IF failure = '' AND random() < a.refused THEN failure := 'invalid_arguments'; size := 300; took := 0.01; code := NULL; END IF;
                    done := clock + make_interval(secs => took);
                    INSERT INTO run_tool_calls VALUES (run, 'call-' || pick, (SELECT count(*) FROM run_tool_calls c WHERE c.run_id = run) + 1, clock, done, tool, kind, program, missing, '',
                        CASE WHEN failure IN ('', 'nonzero_exit') THEN 'completed' ELSE 'failed' END, code, CASE WHEN failure = 'nonzero_exit' THEN '' ELSE failure END, failure, size)
                    ON CONFLICT DO NOTHING;
                    clock := done;
                    peak := LEAST(peak + size / 4 + 150, 190000);
                    reads := reads + peak;
                    wrote := wrote + 90 + random() * 400;
                END LOOP;
                UPDATE agent_runs SET finished_at = clock + make_interval(secs => 5 + random() * 30),
                    verdict = CASE WHEN writer OR result <> 'no_change_needed' THEN '' WHEN random() < 0.6 THEN 'approve' ELSE 'request_changes' END,
                    usage = CASE WHEN a.name IN ('goose', 'hermes') THEN jsonb_build_object('inputTokens', peak, 'peakContextTokens', peak)
                        ELSE jsonb_build_object('inputTokens', CASE WHEN a.name = 'claude-code' THEN reads / 12 ELSE reads END, 'outputTokens', wrote,
                            'turns', calls + 1, 'peakContextTokens', peak, 'contextWindowTokens', 200000,
                            'cacheReadInputTokens', (reads * (0.55 + random() * 0.4))::bigint, 'apiDurationMs', (model_seconds * 1000)::bigint) END
                WHERE id = run;
                INSERT INTO run_llm_accounts (run_token, alias, authorized, models, ttl_seconds, state, observed_spend)
                VALUES (token, 'ploeg-' || left(token, 12), 5, '[]', 3600, 'blocked',
                    LEAST(9, CASE WHEN model = 'cloud-large' THEN reads * 0.0000006 + wrote * 0.00001 ELSE 0 END));
                began := clock + make_interval(secs => 40 + random() * 200);
            END LOOP;
            INSERT INTO pull_requests (forge, repo_owner, repo_name, number, work_item_id, state, merged_at, ci_state, first_seen_at, additions, deletions, changed_files)
            SELECT 'forge', 'invented', team, n * 10 + versions, item, s.state, CASE WHEN s.state = 'merged' THEN began + interval '3 hours' END,
                CASE WHEN random() < 0.82 - a.slip THEN 'success' ELSE 'failure' END, began, 20 + random() * 300, random() * 90, 1 + random() * 12
            FROM (SELECT CASE WHEN random() < CASE WHEN many THEN 0.33 ELSE 0.72 - a.slip END THEN 'merged' WHEN random() < 0.5 THEN 'open' ELSE 'closed' END AS state) s;
        END LOOP;
    END LOOP;
END
$$;

UPDATE agent_runs SET state = 'running', finished_at = NULL, outcome = NULL, failure_reason = NULL, usage = NULL, verdict = ''
WHERE id IN (SELECT id FROM agent_runs WHERE writes ORDER BY started_at DESC LIMIT 3);
