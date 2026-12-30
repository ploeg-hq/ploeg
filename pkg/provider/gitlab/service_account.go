package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gitlabavatar"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/oauthconn"
	"github.com/ploeg-hq/ploeg/pkg/runname"
)

// maintainerAccess is GitLab's Maintainer role: the least that may create a
// project access token and manage a project's webhooks.
const maintainerAccess = 40

// reporterAccess is GitLab's Reporter role: the least that reads a private
// project's files, which a pipeline's user needs for every project its
// configuration includes.
const reporterAccess = 20

// ServiceAccountScopes are the scopes of a service account's token: api to
// mint project access tokens and manage webhooks, self_rotate to rotate
// itself without an Owner.
var ServiceAccountScopes = []string{"api", "self_rotate"}

// ServiceAccountTokenName is the name of the token Ploeg creates for a
// service account, as GitLab's UI shows it.
const ServiceAccountTokenName = "ploeg-connection"

type gitlabGroup struct {
	ID       int64  `json:"id"`
	FullPath string `json:"full_path"`
}

type gitlabProject struct {
	ID       int64  `json:"id"`
	FullPath string `json:"path_with_namespace"`
}

type gitlabUser struct {
	ID        int64  `json:"id"`
	Username  string `json:"username"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
}

type gitlabToken struct {
	ID        int64    `json:"id"`
	Token     string   `json:"token"`
	Scopes    []string `json:"scopes"`
	ExpiresAt string   `json:"expires_at"`
	UserID    int64    `json:"user_id"`
	Active    bool     `json:"active"`
	Revoked   bool     `json:"revoked"`
}

func refused(step, reason string) error {
	return fmt.Errorf("%w: %s: %s", provider.ErrServiceAccountRefused, step, reason)
}

func (Connector) group(ctx context.Context, api, token, path string) (gitlabGroup, error) {
	var g gitlabGroup
	err := rest(ctx, http.MethodGet, api+"/groups/"+url.PathEscape(path)+"?with_projects=false", token, nil, &g)
	switch statusOf(err) {
	case 0:
		return g, err
	case http.StatusNotFound, http.StatusForbidden:
		return g, refused("read group "+path, "the group does not exist or the token cannot see it")
	}
	return g, err
}

func (Connector) projectAt(ctx context.Context, api, token, path string) (gitlabProject, error) {
	var p gitlabProject
	err := rest(ctx, http.MethodGet, api+"/projects/"+url.PathEscape(path), token, nil, &p)
	switch statusOf(err) {
	case http.StatusNotFound, http.StatusForbidden:
		return p, refused("read project "+path, "the project does not exist or the token cannot see it")
	}
	return p, err
}

// ownerPath is the API path of the group or project a service account
// belongs to, and memberPath of the one it is a member of.
func ownerPath(api string, grant provider.ServiceAccountGrant) string {
	if grant.TopGroupID == "" {
		return api + "/projects/" + grant.ProjectID
	}
	return api + "/groups/" + grant.TopGroupID
}

func memberPath(api string, grant provider.ServiceAccountGrant) string {
	if grant.ProjectID != "" {
		return api + "/projects/" + grant.ProjectID
	}
	return api + "/groups/" + grant.GroupID
}

// home finds where the service account of req belongs and what it reaches:
// one project, or a group with the account in its top-level group. An account
// that also reads other projects belongs to the top-level group, because
// GitLab lets a project's own account into no other project.
func (c Connector) home(ctx context.Context, api string, req provider.ServiceAccountRequest) (provider.ServiceAccountGrant, error) {
	grant := provider.ServiceAccountGrant{}
	if req.Project != "" {
		project, err := c.projectAt(ctx, api, req.OwnerToken, strings.Trim(req.Project, "/"))
		if err != nil {
			return grant, err
		}
		grant.ProjectID = strconv.FormatInt(project.ID, 10)
		grant.Group = path.Dir(project.FullPath)
		grant.TopGroup, _, _ = strings.Cut(project.FullPath, "/")
		if len(req.Reads) == 0 {
			return grant, nil
		}
		top, err := c.group(ctx, api, req.OwnerToken, grant.TopGroup)
		if err != nil {
			return grant, err
		}
		grant.TopGroupID = strconv.FormatInt(top.ID, 10)
		for _, name := range req.Reads {
			read, err := c.projectAt(ctx, api, req.OwnerToken, strings.Trim(name, "/"))
			if err != nil {
				return grant, err
			}
			grant.Reads = append(grant.Reads, provider.ServiceAccountRead{Project: read.FullPath, ProjectID: strconv.FormatInt(read.ID, 10)})
		}
		return grant, nil
	}
	group, err := c.group(ctx, api, req.OwnerToken, strings.Trim(req.Group, "/"))
	if err != nil {
		return grant, err
	}
	top, _, _ := strings.Cut(group.FullPath, "/")
	topGroup := group
	if top != group.FullPath {
		if topGroup, err = c.group(ctx, api, req.OwnerToken, top); err != nil {
			return grant, err
		}
	}
	grant.Group, grant.GroupID = group.FullPath, strconv.FormatInt(group.ID, 10)
	grant.TopGroup, grant.TopGroupID = topGroup.FullPath, strconv.FormatInt(topGroup.ID, 10)
	return grant, nil
}

// BootstrapServiceAccount makes a service account Ploeg acts as (ADR-0203).
// For req.Group it reuses or creates the account in the top-level group and
// makes it a Maintainer of req.Group. For req.Project it reuses or creates an
// account that belongs to that project, which GitLab lets into no other
// project, and makes it a Maintainer there. With req.Reads that account
// belongs to the top-level group instead and is also a Reporter of those
// projects. An account it reuses gets req.Name when GitLab lets it; the
// connection works as well under another name. Then it creates the account's token with ServiceAccountScopes. A
// failure part-way undoes what this call made.
func (c Connector) BootstrapServiceAccount(ctx context.Context, inst provider.ConnectionInstance, req provider.ServiceAccountRequest) (provider.ServiceAccountGrant, error) {
	api := apiRoot(inst)
	grant, err := c.home(ctx, api, req)
	if err != nil {
		return grant, err
	}
	ofProject := grant.TopGroupID == ""
	accounts := ownerPath(api, grant) + "/service_accounts"
	user, found, err := findServiceAccount(ctx, accounts, req.OwnerToken, req.Username, ofProject)
	if err != nil {
		return grant, err
	}
	if !found && grant.GroupID != "" && req.FormerUsername != "" {
		if user, found, err = findMember(ctx, api, accounts, req.OwnerToken, req.FormerUsername, grant.GroupID); err != nil {
			return grant, err
		}
	}
	if !found {
		err := rest(ctx, http.MethodPost, accounts, req.OwnerToken, map[string]string{"name": req.Name, "username": req.Username}, &user)
		switch statusOf(err) {
		case 0:
			if err != nil {
				return grant, err
			}
		case http.StatusForbidden:
			if ofProject {
				return grant, refused("create service account", "the token's person is not a Maintainer of "+req.Project+", or its plan has no service accounts")
			}
			return grant, refused("create service account", "the token's person is not an Owner of "+grant.TopGroup+", or the group's plan has no service accounts")
		default:
			return grant, refused("create service account", err.Error())
		}
		grant.CreatedUser = true
	}
	if found && user.Name != req.Name {
		_ = rename(ctx, accounts, req.OwnerToken, user.ID, req.Name)
	}
	grant.Account = provider.ConnectionAccount{ID: strconv.FormatInt(user.ID, 10), Login: user.Username}
	undo := func(cause error) (provider.ServiceAccountGrant, error) {
		if uerr := c.UndoServiceAccount(context.WithoutCancel(ctx), inst, req.OwnerToken, grant); uerr != nil {
			return provider.ServiceAccountGrant{}, errors.Join(cause, fmt.Errorf("gitlab: undo the service account bootstrap: %w", uerr))
		}
		return provider.ServiceAccountGrant{}, cause
	}
	if err := c.ensureMaintainer(ctx, api, req.OwnerToken, &grant); err != nil {
		return undo(err)
	}
	if err := c.ensureReads(ctx, api, req.OwnerToken, &grant); err != nil {
		return undo(err)
	}
	tok, err := createServiceAccountToken(ctx, accounts+"/"+grant.Account.ID+"/personal_access_tokens", req.OwnerToken, req.ExpiresAt)
	if err != nil {
		return undo(err)
	}
	grant.Token, grant.TokenID = tok.Token, strconv.FormatInt(tok.ID, 10)
	grant.ExpiresAt = parseDate(tok.ExpiresAt, req.ExpiresAt)
	return grant, nil
}

func findServiceAccount(ctx context.Context, accounts, token, username string, ofProject bool) (gitlabUser, bool, error) {
	for page := 1; page <= 50; page++ {
		var batch []gitlabUser
		err := rest(ctx, http.MethodGet, accounts+"?per_page=100&order_by=username&sort=asc&page="+strconv.Itoa(page), token, nil, &batch)
		switch statusOf(err) {
		case 0:
			if err != nil {
				return gitlabUser{}, false, err
			}
		case http.StatusForbidden, http.StatusNotFound:
			if ofProject {
				return gitlabUser{}, false, refused("list service accounts", "the token's person is not a Maintainer of the project, or this GitLab is older than 18.11 and has no service accounts of a project")
			}
			return gitlabUser{}, false, refused("list service accounts", "the token's person is not an Owner of the top-level group, or the group's plan has no service accounts")
		default:
			return gitlabUser{}, false, err
		}
		for _, u := range batch {
			if strings.EqualFold(u.Username, username) {
				return u, true, nil
			}
		}
		if len(batch) < 100 {
			return gitlabUser{}, false, nil
		}
	}
	return gitlabUser{}, false, nil
}

// findMember finds the service account username only when it is a direct
// member of the group groupID.
func findMember(ctx context.Context, api, accounts, token, username, groupID string) (gitlabUser, bool, error) {
	user, found, err := findServiceAccount(ctx, accounts, token, username, false)
	if err != nil || !found {
		return gitlabUser{}, false, err
	}
	err = rest(ctx, http.MethodGet, api+"/groups/"+groupID+"/members/"+strconv.FormatInt(user.ID, 10), token, nil, nil)
	if statusOf(err) == http.StatusNotFound {
		return gitlabUser{}, false, nil
	}
	return user, err == nil, err
}

func (Connector) ensureMaintainer(ctx context.Context, api, token string, grant *provider.ServiceAccountGrant) error {
	reach := grant.Group
	if grant.ProjectID != "" {
		reach = "its project"
	}
	var err error
	grant.AddedMember, grant.PreviousLevel, err = ensureMember(ctx, memberPath(api, *grant), token, grant.Account.ID, reach, maintainerAccess, "Maintainer")
	return err
}

func (Connector) ensureReads(ctx context.Context, api, token string, grant *provider.ServiceAccountGrant) error {
	for i := range grant.Reads {
		read := &grant.Reads[i]
		var err error
		if read.Added, read.PreviousLevel, err = ensureMember(ctx, api+"/projects/"+read.ProjectID, token, grant.Account.ID, read.Project, reporterAccess, "Reporter"); err != nil {
			return err
		}
	}
	return nil
}

// ensureMember makes account a member of the group or project at home with at
// least level. changed says it added or raised the membership, and previous
// is the level it had, 0 for none.
func ensureMember(ctx context.Context, home, token, account, reach string, level int, role string) (changed bool, previous int, err error) {
	members := home + "/members"
	err = rest(ctx, http.MethodPost, members, token, map[string]any{"user_id": account, "access_level": level}, nil)
	switch statusOf(err) {
	case 0:
		return err == nil, 0, err
	case http.StatusConflict:
	default:
		return false, 0, refused("add the service account to "+reach, err.Error())
	}
	var member struct {
		AccessLevel int `json:"access_level"`
	}
	if err := rest(ctx, http.MethodGet, members+"/"+account, token, nil, &member); err != nil {
		return false, 0, err
	}
	if member.AccessLevel >= level {
		return false, member.AccessLevel, nil
	}
	if err := rest(ctx, http.MethodPut, members+"/"+account, token, map[string]any{"access_level": level}, nil); err != nil {
		return false, member.AccessLevel, refused("raise the service account to "+role+" on "+reach, err.Error())
	}
	return true, member.AccessLevel, nil
}

func undoMember(ctx context.Context, home, token, account string, previous int) error {
	member := home + "/members/" + account
	if previous == 0 {
		return rest(ctx, http.MethodDelete, member, token, nil, nil)
	}
	return rest(ctx, http.MethodPut, member, token, map[string]any{"access_level": previous}, nil)
}

func createServiceAccountToken(ctx context.Context, tokens, ownerToken string, expires time.Time) (gitlabToken, error) {
	scopes := ServiceAccountScopes
	for {
		var tok gitlabToken
		body := map[string]any{"name": ServiceAccountTokenName, "scopes": scopes, "expires_at": expires.UTC().Format(time.DateOnly)}
		err := rest(ctx, http.MethodPost, tokens, ownerToken, body, &tok)
		if statusOf(err) == http.StatusBadRequest && len(scopes) > 1 && strings.Contains(err.Error(), "scopes") {
			scopes = []string{"api"}
			continue
		}
		if statusOf(err) != 0 {
			return tok, refused("create the service account's token", err.Error())
		}
		if err != nil {
			return tok, err
		}
		if tok.Token == "" {
			return tok, refused("create the service account's token", "GitLab answered no token")
		}
		return tok, nil
	}
}

func parseDate(raw string, fallback time.Time) time.Time {
	if at, err := time.Parse(time.DateOnly, raw); err == nil {
		return at.UTC()
	}
	return fallback.UTC()
}

// UndoServiceAccount removes what a bootstrap made: the token it created,
// the account when it created it, and otherwise the memberships it added or
// raised. A step GitLab reports gone is done.
func (Connector) UndoServiceAccount(ctx context.Context, inst provider.ConnectionInstance, ownerToken string, grant provider.ServiceAccountGrant) error {
	api := apiRoot(inst)
	if grant.Account.ID == "" {
		return nil
	}
	account := ownerPath(api, grant) + "/service_accounts/" + grant.Account.ID
	var errs []error
	gone := func(err error) error {
		if statusOf(err) == http.StatusNotFound {
			return nil
		}
		return err
	}
	if grant.TokenID != "" {
		errs = append(errs, gone(rest(ctx, http.MethodDelete, account+"/personal_access_tokens/"+grant.TokenID, ownerToken, nil, nil)))
	}
	if grant.CreatedUser {
		errs = append(errs, gone(rest(ctx, http.MethodDelete, account+"?hard_delete=true", ownerToken, nil, nil)))
		return errors.Join(errs...)
	}
	if grant.AddedMember {
		errs = append(errs, gone(undoMember(ctx, memberPath(api, grant), ownerToken, grant.Account.ID, grant.PreviousLevel)))
	}
	for _, read := range grant.Reads {
		if read.Added {
			errs = append(errs, gone(undoMember(ctx, api+"/projects/"+read.ProjectID, ownerToken, grant.Account.ID, read.PreviousLevel)))
		}
	}
	return errors.Join(errs...)
}

// RevokeOwnToken revokes token with itself through DELETE
// /personal_access_tokens/self. A token GitLab no longer accepts is dead
// already, which is the end this call wants.
func (Connector) RevokeOwnToken(ctx context.Context, inst provider.ConnectionInstance, token string) error {
	err := rest(ctx, http.MethodDelete, apiRoot(inst)+"/personal_access_tokens/self", token, nil, nil)
	if statusOf(err) == http.StatusUnauthorized {
		return nil
	}
	return err
}

// RotateOwnToken rotates token with itself through POST
// /personal_access_tokens/self/rotate. GitLab revokes token at once.
func (Connector) RotateOwnToken(ctx context.Context, inst provider.ConnectionInstance, token string, expiresAt time.Time) (provider.RotatedToken, error) {
	var tok gitlabToken
	err := rest(ctx, http.MethodPost, apiRoot(inst)+"/personal_access_tokens/self/rotate", token,
		map[string]string{"expires_at": expiresAt.UTC().Format(time.DateOnly)}, &tok)
	if err != nil {
		return provider.RotatedToken{}, err
	}
	if tok.Token == "" {
		return provider.RotatedToken{}, fmt.Errorf("gitlab: rotation answered no token: %w", provider.ErrVendorUnavailable)
	}
	return provider.RotatedToken{Token: tok.Token, ID: strconv.FormatInt(tok.ID, 10), ExpiresAt: parseDate(tok.ExpiresAt, expiresAt)}, nil
}

func rename(ctx context.Context, accounts, token string, account int64, name string) error {
	return rest(ctx, http.MethodPatch, accounts+"/"+strconv.FormatInt(account, 10), token, map[string]string{"name": name}, nil)
}

// PresentAccount gives token's account Ploeg's name and picture. A picture
// somebody uploaded stays, and so does a name with Ploeg in it. A service
// account that belongs to a project is its Maintainer, which may rename it;
// one that belongs to a group keeps its name, because only an Owner of the
// top-level group may change that.
func (Connector) PresentAccount(ctx context.Context, inst provider.ConnectionInstance, token string) error {
	api := apiRoot(inst)
	var user gitlabUser
	if err := rest(ctx, http.MethodGet, api+"/user", token, nil, &user); err != nil {
		return err
	}
	var errs []error
	if gitlabavatar.Missing(user.AvatarURL) {
		errs = append(errs, gitlabavatar.Set(ctx, oauthconn.Client, api, token))
	}
	if !strings.Contains(user.Name, runname.Ploeg) {
		errs = append(errs, renameItself(ctx, api, token, user.ID))
	}
	return errors.Join(errs...)
}

func renameItself(ctx context.Context, api, token string, account int64) error {
	projects, err := maintained(ctx, api, token)
	if err != nil || len(projects) == 0 {
		return err
	}
	err = rename(ctx, api+"/projects/"+strconv.FormatInt(projects[0].ID, 10)+"/service_accounts", token, account, runname.Ploeg)
	if s := statusOf(err); s == http.StatusForbidden || s == http.StatusNotFound {
		return nil
	}
	return err
}

// tokenSelf reads the personal access token token is, with its scopes.
func tokenSelf(ctx context.Context, inst provider.ConnectionInstance, token string) (gitlabToken, error) {
	var tok gitlabToken
	err := rest(ctx, http.MethodGet, apiRoot(inst)+"/personal_access_tokens/self", token, nil, &tok)
	if s := statusOf(err); s == http.StatusForbidden || s == http.StatusNotFound || s == http.StatusBadRequest {
		return tok, fmt.Errorf("gitlab: the token is not a personal access token: %w", provider.ErrCredentialRefused)
	}
	return tok, err
}

// maintainerReach reports whether token's user is a Maintainer or above of
// at least one project, so it can create project access tokens.
func maintainerReach(ctx context.Context, inst provider.ConnectionInstance, token string) (bool, error) {
	projects, err := maintained(ctx, apiRoot(inst), token)
	return len(projects) > 0, err
}

// maintained returns one project token's user is a Maintainer or above of,
// and none when there is no such project.
func maintained(ctx context.Context, api, token string) ([]gitlabProject, error) {
	var projects []gitlabProject
	err := rest(ctx, http.MethodGet, api+"/projects?min_access_level=40&simple=true&per_page=1", token, nil, &projects)
	return projects, err
}
