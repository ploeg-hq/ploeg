// Package forgebroker is the credential seam between Ploeg and a git forge:
// mint a repo-scoped, write-scoped token for one writing Run, hand it over,
// and revoke it when the Run settles or its Lease lapses.
//
// ADR-0013 tier 2. Tier 1 gave readers a weaker static token, which closes
// the hole that matters — a reviewer cannot push to the branch it reviews.
// This closes the other one: the ZOMBIE WRITER. A pod partitioned from
// ploegd keeps running after its Lease expires, and with a shared static
// credential it can still push to a branch another Run has since taken over.
// Holding the Lease and being able to push become one fact rather than two
// that can disagree.
//
// Deliberately the same shape as pkg/llmbroker — mint, hand over, revoke,
// reconcile from the sweeper — because that pattern is proven here and a
// second novel one would be a second thing to get wrong. Callers speak run
// tokens; forge-specific identity stays inside the implementation.
//
// A minted token has no expiry: Forgejo's token API takes no lifetime, and
// a Forgejo access token lives until it is deleted. Revocation is the only
// bound. Every minted token carries its Run in its name, so the forge itself
// is the durable record of what was minted, and the sweeper revokes every
// token whose Run no longer holds a Lease.
package forgebroker

import (
	"context"
	"time"
)

// Broker mints and revokes per-run forge credentials.
type Broker interface {
	// Mint issues a credential scoped to one repository. The returned
	// Credential's ID is what Revoke needs and what the lease row stores.
	Mint(ctx context.Context, req MintRequest) (Credential, error)
	// Revoke is idempotent. A failed Revoke is retried by the sweeper,
	// because nothing else ever ends the token.
	Revoke(ctx context.Context, cred Credential) error
}

// Sweeper is ploegd's reconciliation view — the same two questions the LLM
// sweeper answers, for push rights.
type Sweeper interface {
	// RevokeByID revokes one previously minted credential (lease expiry).
	RevokeByID(ctx context.Context, id string) error
	// SweepOrphans revokes every ploeg-minted forge token whose Run ended
	// reports, returning how many were revoked. It lists the forge's tokens
	// BEFORE it calls ended, so a token minted while the sweep runs is
	// either missing from the listing or belongs to a Run that has not
	// ended: a claim takes its Lease before it mints. A token of a Run this
	// installation never ran belongs to another installation that mints as
	// the same user, and stays.
	SweepOrphans(ctx context.Context, ended EndedRuns) (int, error)
}

// EndedRuns returns which of runs, each a run token's first 12 characters,
// this installation ran and has ended.
type EndedRuns func(ctx context.Context, runs []string) ([]string, error)

// MintRequest describes the forge rights one Run needs.
type MintRequest struct {
	// RunToken identifies the Run; its first 12 hex go with the token, so
	// a token in the forge's UI can be traced to a Run, a Shift and a ticket
	// the same way the LiteLLM alias is.
	RunToken string
	// Name is what people call the Run (runname.Run.Account). GitLab shows a
	// token's name as the author of what the Run does there; the brokers of
	// forges that do not show it leave it out. Empty names the token by the
	// RunToken alone.
	Name string
	// Owner and Repo scope the token to exactly one repository. A credential
	// that can reach a second repo is the blast radius this package exists to
	// remove.
	Owner, Repo string
	// Forge is the forge id of the Run's Work Target; empty is the default
	// forge. A Router sends the mint to that forge's broker.
	Forge string
	// Connection is the runtime forge connection of the Run's Work Target
	// (ADR-0193); empty for a static target. A mint that names one is asked
	// of that connection alone.
	Connection string
	// RepositoryID is the forge's own id of Owner/Repo, stored when a runtime
	// target was registered; a connection's broker mints by it, so a token
	// can never land on a same-named repository of another account.
	RepositoryID string
	// Read asks for a credential that can only read the repository, for a
	// reading Run (ADR-0192). False asks for push rights.
	Read bool
}

// Credential is a minted per-run forge token.
type Credential struct {
	// ID is the forge's handle for the token — what Revoke and the sweeper
	// use. Stored on the lease row (leases.forge_token_id).
	ID string
	// Token is the secret. Handed to the worker over the run API and never
	// written to a log, an audit row or a Task Spec (R8).
	Token string
	// Name is the human-readable token name in the forge's UI.
	Name string
	// ExpiresAt is when the forge ends the token by itself; zero means never.
	ExpiresAt time.Time
}

// Static is the pre-tier-2 behaviour: one shared credential, no minting, no
// revocation. It is what a deployment gets when no forge admin credential is
// configured, and it keeps the worker path identical either way.
type Static struct{ Token string }

// Mint hands a writing Run the shared token and a reading Run nothing: the
// shared token can push, and a reader keeps the read-only token its pod
// mounts (ADR-0013 tier 1).
func (s Static) Mint(_ context.Context, req MintRequest) (Credential, error) {
	if req.Read {
		return Credential{}, nil
	}
	return Credential{Token: s.Token}, nil
}

// Revoke does nothing: a shared credential outlives every run by definition,
// which is precisely the property tier 2 removes.
func (s Static) Revoke(context.Context, Credential) error { return nil }
