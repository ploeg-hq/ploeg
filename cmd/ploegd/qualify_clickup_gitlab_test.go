package main

import (
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const pairSettingPrefix = "PLOEG_PAIR_E2E"

type pairAccounts struct {
	listen, publicURL                          string
	clickUpAPI, clickUpMember, clickUpPerson   string
	list, unseenList, reviewStatus, doneStatus string
	gitLabURL, gitLabReviewer                  string
	gitLabOwners                               []string
	group, twinGroup, project, outsideProject  string
	patience                                   time.Duration
}

func (a pairAccounts) secrets() []string {
	return append([]string{a.clickUpMember, a.clickUpPerson, a.gitLabReviewer}, a.gitLabOwners...)
}

func (a pairAccounts) targetGroup() string {
	return a.project[:strings.LastIndex(a.project, "/")]
}

func TestQualificationAClickUpTicketBecomesAGitLabMergeRequest(t *testing.T) {
	clickUp, gitLab := newStandInClickUp(t), newStandInGitLab(t)
	qualifyClickUpWithGitLab(t, pairAccounts{
		clickUpAPI: clickUp.srv.URL + "/api", clickUpMember: "pk_member_standin", clickUpPerson: "pk_person_standin",
		list: standInList, unseenList: standInUnseenList, reviewStatus: "in review", doneStatus: "complete",
		gitLabURL: gitLab.srv.URL, gitLabReviewer: "glpat-reviewer-standin",
		gitLabOwners: []string{"glpat-owner-standin-1", "glpat-owner-standin-2", "glpat-owner-standin-3"},
		twinGroup:    standInTwinGroup, project: standInProject, outsideProject: standInOutsideProject, patience: 30 * time.Second,
	})
	clickUp.mu.Lock()
	defer clickUp.mu.Unlock()
	gitLab.mu.Lock()
	defer gitLab.mu.Unlock()
	services := 0
	for _, account := range gitLab.accounts {
		if account.service {
			services++
		}
	}
	if services != 2 {
		t.Errorf("%d service accounts at GitLab, want one for each connected group", services)
	}
	if len(clickUp.unserved) > 0 || len(gitLab.unserved) > 0 {
		t.Errorf("Ploeg called routes the stand-ins do not serve: %v %v", clickUp.unserved, gitLab.unserved)
	}
}

func TestQualificationLiveClickUpWithGitLab(t *testing.T) {
	if os.Getenv(pairSettingPrefix) != "1" {
		t.Skip(pairSettingPrefix + "=1 enables the qualification against a real ClickUp Workspace and a real GitLab group")
	}
	qualifyClickUpWithGitLab(t, livePairAccounts(t))
}

func livePairAccounts(t *testing.T) pairAccounts {
	t.Helper()
	var missing []string
	setting := func(name string) string {
		value := strings.TrimSpace(os.Getenv(pairSettingPrefix + "_" + name))
		if value == "" {
			missing = append(missing, pairSettingPrefix+"_"+name)
		}
		return value
	}
	settingOr := func(name, fallback string) string {
		if value := strings.TrimSpace(os.Getenv(pairSettingPrefix + "_" + name)); value != "" {
			return value
		}
		return fallback
	}
	tokens := func(name string) []string {
		file := setting(name)
		if file == "" {
			return nil
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("%s_%s does not name a readable file", pairSettingPrefix, name)
		}
		return strings.Fields(string(raw))
	}
	oneToken := func(name string) string {
		found := tokens(name)
		if len(found) != 1 {
			missing = append(missing, pairSettingPrefix+"_"+name+" (one token)")
			return ""
		}
		return found[0]
	}
	a := pairAccounts{
		listen: settingOr("LISTEN", "127.0.0.1:18080"), publicURL: strings.TrimRight(setting("PUBLIC_URL"), "/"),
		clickUpAPI: "https://api.clickup.com/api", clickUpMember: oneToken("CLICKUP_MEMBER_TOKEN_FILE"), clickUpPerson: oneToken("CLICKUP_PERSON_TOKEN_FILE"),
		list: setting("CLICKUP_LIST"), unseenList: setting("CLICKUP_UNSEEN_LIST"),
		reviewStatus: settingOr("CLICKUP_REVIEW_STATUS", "in review"), doneStatus: settingOr("CLICKUP_DONE_STATUS", "complete"),
		gitLabURL: strings.TrimRight(settingOr("GITLAB_URL", "https://gitlab.com"), "/"), gitLabReviewer: oneToken("GITLAB_REVIEWER_TOKEN_FILE"),
		gitLabOwners: tokens("GITLAB_OWNER_TOKENS_FILE"),
		twinGroup:    setting("GITLAB_TWIN_GROUP"), project: setting("GITLAB_PROJECT"), outsideProject: setting("GITLAB_OUTSIDE_PROJECT"), patience: 5 * time.Minute,
	}
	if len(a.gitLabOwners) != 3 {
		missing = append(missing, pairSettingPrefix+"_GITLAB_OWNER_TOKENS_FILE (three tokens, one per line)")
	}
	if !strings.Contains(a.project, "/") {
		missing = append(missing, pairSettingPrefix+"_GITLAB_PROJECT (the full path, group included)")
	}
	if len(missing) > 0 {
		t.Fatalf("the live qualification needs %s", strings.Join(slices.Compact(missing), ", "))
	}
	return a
}

type pairQualification struct {
	*testing.T
	in                 *pairInstallation
	person             clickUpPerson
	reviewer           gitLabPerson
	member             int64
	project            string
	clickUpID          string
	gitLabID           string
	gitLabUsername     string
	target             string
	binding            string
	texts              []string
	ownerTokenPosition int
}

func qualifyClickUpWithGitLab(t *testing.T, accounts pairAccounts) {
	in := startPairInstallation(t, accounts)
	q := &pairQualification{T: t, in: in, person: clickUpPerson{accounts.clickUpAPI, accounts.clickUpPerson},
		reviewer: gitLabPerson{accounts.gitLabURL, accounts.gitLabReviewer}, project: "/projects/" + url.PathEscape(accounts.project)}
	for _, step := range []struct {
		name string
		run  func(*pairQualification)
	}{
		{"connects ClickUp as the account the token belongs to", (*pairQualification).connectClickUp},
		{"connects GitLab with a service account of the group", (*pairQualification).connectGitLab},
		{"gives a second group whose name starts alike its own service account", (*pairQualification).connectTwinGroup},
		{"refuses a project the service account cannot see", (*pairQualification).refuseUnseen},
		{"registers the project and binds the List but no List the member cannot see", (*pairQualification).registerAndBind},
		{"turns an assigned ticket into a merge request and a merge into a closed ticket", (*pairQualification).ticketToMerge},
		{"takes no ticket while ClickUp refuses the token and continues after a reconnect", (*pairQualification).clickUpTokenRefused},
		{"pushes nothing while GitLab refuses the token and continues after a reconnect", (*pairQualification).gitLabTokenRefused},
		{"refuses a person below Owner", (*pairQualification).refuseBelowOwner},
		{"leaves no webhook behind", (*pairQualification).disconnect},
		{"never shows a token", (*pairQualification).showedNoToken},
	} {
		if !t.Run(step.name, func(t *testing.T) {
			q.T = t
			in.t = t
			step.run(q)
		}) {
			q.T = t
			in.t = t
			q.release()
			t.Fatalf("stopped at the first failing step; the log:\n%s", in.redactedLog())
		}
	}
}
