package connection

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/runname"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

// rotationMargin is how long before its expiry a service account's token
// that is made for days days is rotated (ADR-0203): 30 days, and for a short
// token half of the days it lasts at least, so a new token is never due.
func rotationMargin(days int) time.Duration {
	return min(30*24*time.Hour, time.Duration(days-1)*12*time.Hour)
}

// newSigningToken is a webhook secret in GitLab's signing token format,
// whsec_ and the base64 of 32 random bytes, which also serves as a plain
// X-Gitlab-Token.
func newSigningToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "whsec_" + base64.StdEncoding.EncodeToString(b)
}

// serviceAccountNameMax is the longest name after the ploeg- prefix.
const serviceAccountNameMax = 48

// serviceAccountUsername derives the service account's username from the
// connection id or label the flow names, else from the group, so a second
// flow for the same connection reuses the account. A name too long to keep
// whole ends in a hash of that name and the group, so two groups whose names
// start alike keep their own accounts. former is the username releases before
// the hash gave a cut name, and is empty when nothing was cut.
func serviceAccountUsername(start StartRequest, group string) (username, former string) {
	base := start.ID
	if base == "" && start.Connection != "" {
		base = start.Connection
	}
	if base == "" {
		base = start.Label
	}
	if base == "" {
		base = group
	}
	name := accountName(base)
	if len(name) > serviceAccountNameMax {
		sum := sha256.Sum256([]byte(name + "\n" + strings.ToLower(strings.Trim(group, "/"))))
		suffix := "-" + hex.EncodeToString(sum[:4])
		return "ploeg-" + strings.Trim(name[:serviceAccountNameMax-len(suffix)], "-") + suffix,
			"ploeg-" + strings.Trim(name[:serviceAccountNameMax], "-")
	}
	if name == "" {
		name = "connection"
	}
	return "ploeg-" + name, ""
}

func accountName(base string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// projectAccountUsername derives the username of a project's own service
// account from the project's path. It always ends in a hash of that path,
// because usernames are one namespace across a GitLab and acme/web-app and
// acme/web/app would otherwise ask for the same one. An account that also
// reads other projects belongs to the top-level group, so it has a name of its
// own beside the one that belongs to the project.
func projectAccountUsername(start StartRequest, project string, reads bool) string {
	project = strings.ToLower(strings.Trim(project, "/"))
	name := accountName(project)
	if start.ID != "" {
		name = accountName(start.ID)
	}
	hashed := project
	if reads {
		hashed += "\nreads"
	}
	sum := sha256.Sum256([]byte(hashed))
	suffix := "-" + hex.EncodeToString(sum[:4])
	if longest := serviceAccountNameMax - len(suffix); len(name) > longest {
		name = strings.Trim(name[:longest], "-")
	}
	return "ploeg-" + name + suffix
}

func readPaths(reads []provider.ServiceAccountRead) []string {
	var paths []string
	for _, read := range reads {
		paths = append(paths, read.Project)
	}
	return paths
}

// ownServiceAccount is the username of the service account the connection id
// already acts as, which a reconnect must keep.
func (s *Service) ownServiceAccount(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	row, err := s.Store.Connection(ctx, s.tenant(), id)
	if err != nil || row.Method != MethodGitLabServiceAccount {
		return ""
	}
	var account provider.ConnectionAccount
	_ = json.Unmarshal(row.Account, &account)
	return account.Login
}

// present makes the service account token belongs to look like Ploeg to the
// people of the forge. The connection works the same without it.
func (s *Service) present(ctx context.Context, kind string, inst provider.ConnectionInstance, token string) {
	presenter := s.Connectors[kind].Presenter
	if presenter == nil {
		return
	}
	if err := presenter.PresentAccount(ctx, inst, token); err != nil {
		s.log().Warn("a service account did not get Ploeg's name and picture; the next hourly pass tries again", "kind", kind, "instance", inst.ID, "err", err)
	}
}

// completeServiceAccount turns the short-lived token of a group Owner or a
// project Maintainer into a GitLab service account of that group or project
// with its own token (ADR-0203). The Owner's
// token is used only for the bootstrap and revoked with itself at the end,
// whether the connection was made or not; a failure to revoke it is a
// warning in the answer and an audit row, never silent.
func (s *Service) completeServiceAccount(ctx context.Context, caller Caller, flow store.ConnectionFlow, start StartRequest, req CompleteRequest) (Completed, *Error) {
	inst := s.Instances[start.Instance]
	conn := s.Connectors[start.Kind]
	if conn.ServiceAccounts == nil {
		return Completed{}, refuse(422, "capability_missing", "This kind cannot bootstrap a service account (ServiceAccountBootstrapper).")
	}
	expires := s.now().UTC().AddDate(0, 0, s.Config.serviceAccountDays(start.Instance))
	ownerToken, group, project := req.Token, req.Group, req.Project
	username, former := serviceAccountUsername(start, group)
	if project != "" {
		username, former = projectAccountUsername(start, project, len(req.Reads) > 0), ""
	}
	if own := s.ownServiceAccount(ctx, start.Connection); own != "" {
		username, former = own, ""
	}
	out, e := func() (Completed, *Error) {
		grant, err := conn.ServiceAccounts.BootstrapServiceAccount(ctx, inst, provider.ServiceAccountRequest{OwnerToken: ownerToken, Group: group, Project: project, Reads: req.Reads,
			Username: username, FormerUsername: former, Name: runname.Ploeg, ExpiresAt: expires})
		switch {
		case errors.Is(err, provider.ErrVendorUnavailable):
			return Completed{}, s.vendorUnavailable("Whatever was made was undone, because GitLab could not be reached to make the service account", start.Kind, start.Instance, err)
		case errors.Is(err, provider.ErrCredentialRefused):
			return Completed{}, &Error{Status: 422, Code: "probe_failed", Message: "GitLab refused the Owner's token.",
				Checks: []Check{{Name: "owner_token_accepted", Result: "fail"}}}
		case errors.Is(err, provider.ErrServiceAccountRefused):
			return Completed{}, &Error{Status: 422, Code: "probe_failed", Message: "GitLab refused a step of the service account bootstrap; whatever was made was undone.",
				Checks: []Check{{Name: "service_account", Result: "fail", Detail: err.Error()}}}
		case err != nil:
			return Completed{}, refuse(503, "vendor_unavailable", "The service account bootstrap failed; whatever was made was undone.")
		}
		undo := func() {
			if err := conn.ServiceAccounts.UndoServiceAccount(context.WithoutCancel(ctx), inst, ownerToken, grant); err != nil {
				s.log().Error("service account bootstrap not undone at GitLab", "instance", inst.ID, "account", grant.Account.Login, "err", err)
			}
		}
		at := grant.ExpiresAt.UTC()
		account := grant.Account
		c := credential{values: map[string]string{"access_token": grant.Token, "token_id": grant.TokenID}, token: grant.Token,
			expires: &at, undo: undo, account: &account}
		done, e := s.finishCredential(ctx, caller, flow, start, c)
		if e != nil {
			return Completed{}, e
		}
		s.present(ctx, start.Kind, inst, grant.Token)
		done.ServiceAccount = &ServiceAccount{Username: grant.Account.Login, Group: grant.Group, TopGroup: grant.TopGroup, Project: project, Reads: readPaths(grant.Reads), Created: grant.CreatedUser, TokenExpiresAt: at}
		return done, nil
	}()
	if err := conn.ServiceAccounts.RevokeOwnToken(context.WithoutCancel(ctx), inst, ownerToken); err != nil {
		detail := map[string]any{"flow": flow.ID, "kind": start.Kind, "instance": start.Instance, "method": flow.Method, "group": group}
		if project != "" {
			detail["project"] = project
			detail["reads"] = req.Reads
		}
		if out.Connection != nil {
			detail["connection"] = out.Connection.ID
		}
		if aerr := s.Store.AuditConnection(ctx, s.audit(caller.Person, "connection.owner_token_not_revoked", &caller, detail)); aerr != nil {
			s.log().Error("owner token revocation failure not audited", "flow", flow.ID, "err", aerr)
		}
		s.log().Warn("the Owner's token could not be revoked; revoke it at GitLab", "flow", flow.ID, "err", err)
		if e == nil {
			out.Warnings = append(out.Warnings, Warning{Code: "owner_token_not_revoked",
				Message: "Ploeg could not revoke the token it was given; revoke it at GitLab under the person's access tokens."})
		}
	}
	return out, e
}
