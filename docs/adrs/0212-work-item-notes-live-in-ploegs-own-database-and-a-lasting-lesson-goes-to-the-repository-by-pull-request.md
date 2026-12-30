---
status: proposed
date: 2026-12-27
decision-makers: Ryan Grippeling
supersedes: none
review-by: 2027-03-31
---

# Work Item Notes live in Ploeg's own database and a lasting lesson goes to the repository by pull request

## Context and Problem Statement

[0088](0088-a-run-writes-work-item-notes-without-review-and-a-wider-scope-is-a-promotion-a-person-accepts.md) lets a Run write notes for later Runs of the same work and keeps them in an Omnigraph graph per Tenant. ploegd already stores every note in `work_item_note_outbox` before it writes the graph, and the board, promotions, contradictions and Client purge read that table. The graph is asked only four things: the notes of a root Work Item, of a repository, on a subject, and whether a key exists. Those are indexed lookups, not graph queries. For them an installation runs a second server with its own credentials, backup, policies and stored queries, and a Run goes without notes while that server is down, although Ploeg holds them. Where should Work Item Notes live, and where does a lesson go that outlives the work?

## Decision Drivers

* A note has one home, so there is one copy to back up, purge and trust.
* A later Run reads a note within seconds, without a server besides Ploeg and its database.
* The rules of [0122](0122-every-note-carries-its-provenance-untrusted-text-is-quoted-and-a-wider-level-needs-evidence-or-a-person.md) hold unchanged: provenance, replacement, contradiction, Client isolation.
* An installation that has a notes graph keeps its notes when it moves.
* Knowledge that outlives the work is reviewed by a person and is readable without Ploeg.

## Considered Options

* Notes in Ploeg's database; lasting lessons in the repository, by pull request
* Notes in an Omnigraph graph per Tenant (0087, 0088)
* Runs write into an organization-wide knowledge store

## Decision Outcome

Proposed option: "**Notes in Ploeg's database; lasting lessons in the repository, by pull request**", because Ploeg already holds every note, and a repository's own docs are where people and other tools look.

* **The outbox row is the note.** `PLOEG_NOTES=on` (chart `notes.enabled`) makes ploegd settle each waiting note in its own database: it reconciles the note with the notes on its subject by the rules of 0122 and gives it a position. A Run reads only settled notes, through the same filter (`notes.ForRun`).
* **Revision.** A briefing names the highest settled position, as `notes-<n>`, where it named a graph commit.
* **Concurrent writers.** Settling is serialized by an advisory lock, and a decision based on an older read of the subject is refused and taken again.
* **Taking over.** Notes a graph already holds are settled in the order they were written, so what was replaced or retracted stays history. The graph is not read.
* **One home.** `PLOEG_NOTES=on` together with `PLOEG_NOTES_GRAPH` is a startup error. The notes graph stays supported while installations move, and is removed in a later release. Moving back leaves the notes settled since out of the graph.
* **Lasting lessons.** A writing Run is told to add a proven lesson that holds for the whole repository to the repository's `knowledge/` directory or docs in its own pull request, when such a place exists. The reviewer decides. Later Runs read `knowledge/` as before ([0065](0065-a-run-is-briefed-with-an-okf-knowledge-pack-written-outside-the-clone.md)).
* **Reviewed concepts.** `PLOEG_KNOWLEDGE_GRAPH` is unchanged and still optional. Without it, an accepted Client or Tenant promotion waits.

This changes where 0087 and 0088 keep notes, and leaves who may read and write them as it is. The query tool that [0209](0209-a-run-draws-on-the-scoped-omnigraph-knowledge-layer-before-and-during-its-work.md) proposes would read this store for notes.

### Consequences

* Good, because notes need no second server, token, policy or backup.
* Good, because a note is available whenever ploegd is.
* Bad, because Ploeg's database has no meaning-based search over notes; the pack still selects by the Work Item's words.
* Bad, because a lasting lesson adds lines to a pull request about something else, which its reviewer has to weigh.
* Neutral, because both homes are supported until the graph is removed.

### Confirmation

In the existing `go test ./...` CI step: `TestNotebook_ANoteReachesLaterRunsOfTheSameRootOnly`, `TestNotebook_FlagsADisagreementAndSupersedesWhenInformed`, `TestNotebook_AMergedPullRequestSharesTheNoteWithTheRepository`, `TestNotebook_RefusesAWriteDecidedOnAnOlderRead`, `TestNotebook_TakesOverTheNotesOfAnEarlierGraph` and `TestNoteHome_NotesHaveOneHome`. `scripts/helm-golden.sh check` pins the `notes` render, which holds no graph setting.

## Pros and Cons of the Options

### Notes in an Omnigraph graph per Tenant

* Good, because it is built, and a graph can hold relations beyond a subject.
* Bad, because no read uses those relations, and every note is stored twice.

### Runs write into an organization-wide knowledge store

* Good, because there is one place to search.
* Bad, because unreviewed text from a Run would reach everyone, and such a store is usually filled in batches, too late for the next Run.

## Re-evaluation triggers

* A Run needs notes by meaning or by relation rather than by Work Item, repository and subject.
* Settled notes pass 100,000 on one installation, or the notes read passes 1 s at p95.
* Reviewers remove lasting lessons from more than half of the pull requests that carry one.

## More Information

* Code: [notebook.go](../../pkg/store/notebook.go), [reconcile.go](../../pkg/notes/reconcile.go), [knowledge.go](../../cmd/ploegd/knowledge.go).
* 2026-12-30: amended in part by [0234](0234-ploeg-tells-an-agent-only-what-it-cannot-know-and-the-repository-decides-what-the-work-looks-like.md) (proposed): a writing Run is no longer told to add a lasting lesson to the repository's `knowledge/` directory or docs. A repository that wants that asks for it in its `AGENTS.md`.
