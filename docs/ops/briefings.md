# Briefings: versions, catch-up, usefulness and replay

A Run's briefing is its view of the blackboard ([ADR-0124](../adrs/0124-agents-communicate-through-a-blackboard-of-four-owned-sources-that-ploeg-reads-at-a-version-vector.md)): what the forge, Ploeg, the Tenant's graphs and the tracker held when it was claimed. This page says what each Run records, how a Run catches up, how to tell whether Work Item Notes help, and how to replay a briefing.

## What a Run records

| Column on `agent_runs` | Written by | When |
| --- | --- | --- |
| `board_claimed_at`, `board_ploeg_sequence`, `board_tracker_revision` | ploegd | At the claim: the highest audit event id and the Work Item's tracker revision |
| `board_forge_commit`, `board_notes_commit`, `board_concepts_commit` | worker, `briefed` checkpoint | After the prompt is composed: the commit the clone stands on and the graph commits the knowledge was read at |
| `briefed_notes`, `briefed_concepts` | worker | The keys of the Work Item Notes and the paths of the concepts the briefing showed |
| `briefing_sections` | worker | Each section's fixed budget, bytes used, items shown and left out, and digest |

Every column is written once and is `NULL` for a Run claimed before migration `0063`, which reads as unknown. Each catch-up with changes, and every `before_finish`, is a row in `run_board_catch_ups`. A catch-up names Ploeg's events, people's instructions, new notes the Run may read (with their provenance), people's answers to questions and contradictions flagged on briefed notes.

## Sections and budgets

| Section | Budget | Holds |
| --- | --- | --- |
| `findings` | 8,000 bytes | People's operator notes, the ones given with a restart included, newest first; then earlier Rounds' findings, reviews, a restart and board changes left for the Round, newest Round first |
| `findings`, the forge's failing checks | 53,248 bytes, beside the 8,000 | In a fix Round, each failing check of the forge's CI, its link and on GitLab the end of its log. They come after the operator notes. The log is read at the claim and not stored, so a replay of such a Round does not match |
| `work-item` | 3/8 of the knowledge budget (9,000 of 24,000 bytes) | The Work Item's `work-item` notes, newest first, and concepts from its context |
| `repository` | 3/8 | The repository's `repository` notes, its own bundle and the graph's repository concepts |
| `client` | 1/8 | The graph's Client concepts |
| `tenant` | 1/8 | The graph's Tenant concepts and configured bundles (`PLOEG_KNOWLEDGE_DIRS`) |
| `review_findings` | 8,000 bytes | The last review's findings by id, with the writer's answers for a reader (ADR-0121) |
| `questions` | 4,000 bytes | Questions earlier Runs asked and their answers (ADR-0121) |
| `active_work` | 2,000 bytes | Other live Shifts on the same repository and the paths they touch, overlaps first (ADR-0123) |
| `open_pull_requests` | 4,000 bytes | The other pull requests open on the same base branch and the files each changes, newest first. Only for a writing Run of a Team with `fitOpenPullRequests` ([ADR-0226](../adrs/0226-a-writing-run-fits-its-pull-request-beside-the-others-that-are-open-before-review.md), proposed) |

`PLOEG_KNOWLEDGE_BUDGET_BYTES` sets the knowledge budget the four levels split. A level's unused budget is not lent to another.

## Catch-up per harness

The worker keeps `PLOEG_BOARD_FILE` current every two minutes and the prompt tells the agent to read it before it pushes and before it gives its findings or verdict. The file is read-only for the agent: a report written there would be lost at the next refresh. When the agent's turn ends the worker asks once more (`before_finish`):

| Harness | Board file | Before finish |
| --- | --- | --- |
| `acp` (OpenCode, Qwen Code, Goose, custom) | Yes | One further prompt turn with the changes, only when something changed |
| `claude-code`, `openhands`, `exec` | Yes | Recorded as `next_round`; the next Round's briefing carries it as "board changes during round N" |
| `claude-environment` | No (the session runs elsewhere) | Recorded as `next_round` |

## While an agent works

With `PLOEG_LIVE_MESSAGES=on` (chart `liveMessages.enabled`), or for one Team with `liveMessages: true` in `config.teams` ([ADR-0220](../adrs/0220-an-agent-is-told-things-at-its-next-step-and-says-things-while-it-works-and-ploeg-passes-nothing-on-by-itself.md), proposed), a Run is not told only at those moments. Every ten seconds the worker asks `POST /api/v1/runs/{token}/messages` what the agent should know now: instructions people left, answers they gave, and other active Work Items that change or plan to change a file it does too. A writing agent that has changes and said nothing yet is asked once to say what the agents beside it need to know. The worker hands each one over between two steps of the agent and records it in `run_board_catch_ups` with checkpoint `while_working` and delivery `message`; `before_finish` then leaves it out.

| Harness | How the agent gets it |
| --- | --- |
| `acp` with `codex` or `pi`, or another agent that declares steering in its `initialize` answer | `_session/steering` during the prompt turn |
| `openhands-agent-server` | A user message in the running conversation |
| `claude-code` | A user message on its standard input. What it was not told yet, it gets in a further turn before it finishes |
| Other `acp` agents, `openhands`, `exec` | Not during the turn. The board file has it at once instead of after two minutes |
| `claude-environment` | Not at all; its prompt does not mention it |

The same exchange carries what the agent says to others and which files it plans to change, which it writes to `PLOEG_OUTBOX_FILE`. Every 30 seconds the worker adds the files the Run changed in its checkout, so that an agent that names none still shows where it works. When another Run changes one of those files too, the worker also sends how its own Run changed it, and the other agent is shown that: a warning alone sent agents looking for a version that is on no branch yet. ploegd keeps the messages in `run_messages` and lists them in the Work Item's detail as `messages`. It passes none of them on: an operator consumer decides who gets one and leaves it as a note.

## Fitting beside the other open pull requests

A Team with `fitOpenPullRequests: true` ([how to](../how-to/let-pull-requests-fit-beside-each-other.md)) has its writing Runs merged on trial with the other open pull requests. The worker reads them when the Run starts, every five minutes, and once more before it delivers. The agent gets what concerns it in three places:

| When | What |
| --- | --- |
| In the prompt | The list, with the files each pull request changes |
| When it changes a file one of them changes too | How the other changed it, within seconds of its next step, or in the board file for a Harness that takes nothing during a turn. This needs no `PLOEG_LIVE_MESSAGES` |
| When its turn ends and the trial finds a conflict | One further turn, together with the catch-up above. `exec` and `openhands` take none |

## Do Work Item Notes help?

`ploeg_runs_briefed_total{notes="with"}` against `{notes="without"}` shows how many Runs saw notes. To relate a note to the Rounds and cost of the Shifts it briefed, run against Ploeg's database:

```sql
-- Per note: how many Runs it briefed, and the Rounds and spend of their Shifts,
-- next to the Shifts of the same Team whose Runs were briefed with no note.
WITH briefed AS (
  SELECT unnest(r.briefed_notes) AS note, r.shift_id
  FROM agent_runs r
  WHERE r.board_briefed_at IS NOT NULL AND r.shift_id IS NOT NULL
), shift_cost AS (
  SELECT s.id, s.team, s.round AS rounds, s.spent AS spent_usd
  FROM shifts s
  WHERE s.closed_at IS NOT NULL
), without_notes AS (
  SELECT c.team, avg(c.rounds) AS rounds, avg(c.spent_usd) AS spent_usd
  FROM shift_cost c
  WHERE NOT EXISTS (SELECT 1 FROM agent_runs r WHERE r.shift_id = c.id AND cardinality(COALESCE(r.briefed_notes, '{}')) > 0)
    AND EXISTS (SELECT 1 FROM agent_runs r WHERE r.shift_id = c.id AND r.board_briefed_at IS NOT NULL)
  GROUP BY c.team
)
SELECT b.note, c.team, count(DISTINCT c.id) AS shifts,
       round(avg(c.rounds), 2) AS avg_rounds, round(avg(c.spent_usd), 2) AS avg_spent_usd,
       round(w.rounds, 2) AS team_avg_rounds_without_notes, round(w.spent_usd, 2) AS team_avg_spent_usd_without_notes
FROM briefed b JOIN shift_cost c ON c.id = b.shift_id LEFT JOIN without_notes w ON w.team = c.team
GROUP BY b.note, c.team, w.rounds, w.spent_usd
ORDER BY shifts DESC, b.note;
```

A note whose Shifts take fewer Rounds and less spend than the Team's Shifts without notes is earning its place; one that never changes either is a candidate to supersede. Treat a handful of Shifts as anecdote: the comparison needs tens of Shifts per Team before it means anything.

## Replay a briefing

`GET /api/v1/operator/runs/{id}/briefing` answers the Run's version vector, its sections, the findings section rebuilt from the records its claim read with `matches` (true when the digest equals the one the worker reported), `replayed` with the review findings, questions and active work sections rebuilt from what Ploeg holds now (active work is live, so it matches only while nothing changed), the notes it showed read back by key with their provenance, the concepts as paths at `versions.conceptsCommit`, and every catch-up it was given. `matches` false means a record the claim read changed afterwards or the worker rendered differently; the rebuilt text shows what Ploeg holds now.
