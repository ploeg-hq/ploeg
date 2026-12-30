package main

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/gitlabavatar"
	"github.com/ploeg-hq/ploeg/pkg/runname"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const refusedClickUpToken = "pk_1_THISTOKENWASREVOKEDATCLICKUP0000"

func (q *pairQualification) expect(got operatorAnswer, status int, what string) {
	q.Helper()
	if got.Status != status {
		q.Fatalf("%s = %d %v", what, got.Status, got.Body)
	}
}

func (q *pairQualification) refusedWith(got operatorAnswer, status int, code, what string) {
	q.Helper()
	if got.Status != status || got.text("error.code") != code {
		q.Fatalf("%s = %d %v, want %d %s", what, got.Status, got.Body, status, code)
	}
}

func (q *pairQualification) account(token string) gitLabPerson {
	return gitLabPerson{q.in.accounts.gitLabURL, token}
}

func (q *pairQualification) tokenDies(token, what string) {
	q.Helper()
	eventually(q.T, q.in.accounts.patience, what+" still works", func() error {
		if status := q.account(token).call(http.MethodGet, "/user", nil, nil); status != http.StatusUnauthorized {
			return fmt.Errorf("GET /user answered %d", status)
		}
		return nil
	})
}

func (q *pairQualification) nextOwnerToken() string {
	token := q.in.accounts.gitLabOwners[q.ownerTokenPosition]
	q.ownerTokenPosition++
	return token
}

func (q *pairQualification) connectClickUp() {
	var me, person struct {
		User struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	member := clickUpPerson{q.in.accounts.clickUpAPI, q.in.accounts.clickUpMember}
	if status := member.call(http.MethodGet, "/user", nil, &me); status != 200 {
		q.Fatalf("ClickUp refuses the member's token: %d", status)
	}
	if status := q.person.call(http.MethodGet, "/user", nil, &person); status != 200 {
		q.Fatalf("ClickUp refuses the person's token: %d", status)
	}
	if me.User.ID == person.User.ID {
		q.Fatal("the member and the person are the same ClickUp account; Ploeg must be an account of its own")
	}
	q.member = me.User.ID
	done := q.in.connectClickUp(q.in.accounts.clickUpMember, "")
	q.expect(done, 201, "connecting ClickUp")
	q.clickUpID = done.text("connection.id")
	if done.text("connection.state") != "active" || done.text("connection.account.id") != fmt.Sprint(q.member) {
		q.Fatalf("the ClickUp connection = %v", done.at("connection"))
	}
}

func (q *pairQualification) connectGitLab() {
	owner := q.nextOwnerToken()
	done := q.in.connectGitLab(owner, q.in.accounts.targetGroup(), "")
	q.expect(done, 201, "connecting GitLab")
	q.gitLabID, q.gitLabUsername = done.text("connection.id"), done.text("serviceAccount.username")
	if done.text("connection.state") != "active" || done.at("connection.canMint") != true || q.gitLabUsername == "" {
		q.Fatalf("the GitLab connection = %v", done.Body)
	}
	q.tokenDies(owner, "the Owner's token")
}

func (q *pairQualification) connectTwinGroup() {
	owner := q.nextOwnerToken()
	done := q.in.connectGitLab(owner, q.in.accounts.twinGroup, "")
	q.expect(done, 201, "connecting the second group")
	twin := done.text("serviceAccount.username")
	if twin == "" || twin == q.gitLabUsername {
		q.Fatalf("the second group acts as %q, the first as %q", twin, q.gitLabUsername)
	}
	q.tokenDies(owner, "the Owner's second token")
	id := done.text("connection.id")
	token := q.in.storedToken(id)
	if removed := q.in.operator(http.MethodDelete, "/forge-connections/"+id, nil); removed.Status >= 300 {
		q.Fatalf("disconnecting the second group = %d %v", removed.Status, removed.Body)
	}
	q.tokenDies(token, "the disconnected service account's token")
}

func (q *pairQualification) targetRequest(repository, key string) map[string]any {
	return map[string]any{"connection": q.gitLabID, "repository": repository, "key": key}
}

func (q *pairQualification) bindingRequest(list string) map[string]any {
	return map[string]any{"connection": q.clickUpID, "scope": map[string]any{"id": list}, "default": q.target,
		"statuses": map[string]string{"awaiting_review": q.in.accounts.reviewStatus, "done": q.in.accounts.doneStatus}}
}

func (q *pairQualification) registerAndBind() {
	registered := q.in.operator(http.MethodPost, "/targets", q.targetRequest(q.in.accounts.project, qualificationTarget))
	q.expect(registered, 201, "registering the project")
	q.target = registered.text("target.key")
	bound := q.in.operator(http.MethodPost, "/teams/"+qualificationTeam+"/tracker-bindings", q.bindingRequest(q.in.accounts.list))
	q.expect(bound, 201, "binding the List")
	q.binding = bound.text("binding.id")
	if bound.text("binding.state") != "active" || bound.text("binding.webhook.state") != "present" {
		q.Fatalf("the binding = %v", bound.at("binding"))
	}
	q.refusedWith(q.in.operator(http.MethodPost, "/teams/"+qualificationTeam+"/tracker-bindings", q.bindingRequest(q.in.accounts.unseenList)),
		422, "probe_failed", "binding a List the member cannot see")
}

func (q *pairQualification) refuseUnseen() {
	refused := q.in.operator(http.MethodPost, "/targets", q.targetRequest(q.in.accounts.outsideProject, "outside"))
	q.refusedWith(refused, 422, "repository_not_found", "registering a project outside the connected group")
}

func (q *pairQualification) newTicket(title string) string {
	q.Helper()
	var task struct {
		ID string `json:"id"`
	}
	if status := q.person.call(http.MethodPost, "/list/"+q.in.accounts.list+"/task", map[string]any{"name": title,
		"description": "Add one text file. Opened by the Ploeg qualification; safe to delete."}, &task); status != 200 || task.ID == "" {
		q.Fatalf("creating a ticket answered %d", status)
	}
	return task.ID
}

func (q *pairQualification) assign(ticket, change string) {
	q.Helper()
	if status := q.person.call(http.MethodPut, "/task/"+ticket, map[string]any{"assignees": map[string]any{change: []int64{q.member}}}, nil); status != 200 {
		q.Fatalf("changing the assignee of the ticket answered %d", status)
	}
}

func (q *pairQualification) handOver(ticket string) {
	q.Helper()
	q.assign(ticket, "add")
	q.reaches(ticket, work.StateQueued, work.StateActive)
}

func (q *pairQualification) reaches(ticket string, states ...work.State) {
	q.Helper()
	eventually(q.T, q.in.accounts.patience, fmt.Sprintf("the Work Item is not %v", states), func() error {
		state, err := q.in.itemState(ticket)
		if err != nil || !slices.Contains(states, work.State(state)) {
			return fmt.Errorf("it is %q: %v", state, err)
		}
		return nil
	})
}

func (q *pairQualification) ticketSays(ticket, status, comment string) {
	q.Helper()
	eventually(q.T, q.in.accounts.patience, "the ticket does not show the result", func() error {
		var task struct {
			Status struct {
				Status string `json:"status"`
			} `json:"status"`
		}
		var comments struct {
			Comments []struct {
				Text string `json:"comment_text"`
			} `json:"comments"`
		}
		if code := q.person.call(http.MethodGet, "/task/"+ticket, nil, &task); code != 200 {
			return fmt.Errorf("reading the ticket answered %d", code)
		}
		if code := q.person.call(http.MethodGet, "/task/"+ticket+"/comment", nil, &comments); code != 200 {
			return fmt.Errorf("reading the comments answered %d", code)
		}
		said := false
		for _, c := range comments.Comments {
			q.texts = append(q.texts, c.Text)
			said = said || strings.Contains(c.Text, comment)
		}
		if !strings.EqualFold(task.Status.Status, status) || !said {
			return fmt.Errorf("status %q, %d comments, names %s: %t", task.Status.Status, len(comments.Comments), comment, said)
		}
		return nil
	})
}

type openMerge struct {
	IID    int    `json:"iid"`
	WebURL string `json:"web_url"`
	State  string `json:"state"`
	Title  string `json:"title"`
	Text   string `json:"description"`
}

func (q *pairQualification) mergesOf(ticket string) []openMerge {
	q.Helper()
	var merges []openMerge
	if status := q.reviewer.call(http.MethodGet, q.project+"/merge_requests?state=all&source_branch="+url.QueryEscape("agent/CU-"+ticket), nil, &merges); status != 200 {
		q.Fatalf("listing merge requests answered %d", status)
	}
	for _, m := range merges {
		q.texts = append(q.texts, m.Title, m.Text)
	}
	return merges
}

func (q *pairQualification) deliver(ticket string) openMerge {
	q.Helper()
	before := len(q.in.mintedTokens())
	eventually(q.T, q.in.accounts.patience, "no Run delivered the ticket", func() error {
		if err := q.in.work(q.in.deliverOneLine(ticket)); err != nil {
			return err
		}
		if state, _ := q.in.itemState(ticket); work.State(state) != work.StateAwaitingReview {
			return fmt.Errorf("the Work Item is %s", state)
		}
		return nil
	})
	merges := q.mergesOf(ticket)
	if len(merges) != 1 {
		q.Fatalf("%d merge requests for the ticket", len(merges))
	}
	q.ticketSays(ticket, q.in.accounts.reviewStatus, merges[0].WebURL)
	q.readNotes(merges[0])
	minted := q.in.mintedTokens()[before:]
	if len(minted) == 0 {
		q.Fatal("the Run was given no token of its own")
	}
	for _, token := range minted {
		q.tokenDies(token, "the token of a settled Run")
	}
	q.authorIsARunOfPloeg(merges[0])
	return merges[0]
}

func (q *pairQualification) authorIsARunOfPloeg(merge openMerge) {
	q.Helper()
	var opened struct {
		Author struct {
			State     string `json:"state"`
			Name      string `json:"name"`
			AvatarURL string `json:"avatar_url"`
		} `json:"author"`
	}
	status := q.reviewer.call(http.MethodGet, fmt.Sprintf("%s/merge_requests/%d", q.project, merge.IID), nil, &opened)
	if status != 200 || opened.Author.State != "active" {
		q.Fatalf("the merge request's author is %q (%d) once its Run settled; GitLab fails the pipelines of a blocked user", opened.Author.State, status)
	}
	if _, ok := runname.OfAccount(opened.Author.Name); !ok || gitlabavatar.Missing(opened.Author.AvatarURL) {
		q.Fatalf("the merge request's author is called %q with the picture %q; people must see which Run of Ploeg it was", opened.Author.Name, opened.Author.AvatarURL)
	}
}

func (q *pairQualification) readNotes(merge openMerge) {
	q.Helper()
	var notes []struct {
		Body string `json:"body"`
	}
	if status := q.reviewer.call(http.MethodGet, fmt.Sprintf("%s/merge_requests/%d/notes", q.project, merge.IID), nil, &notes); status != 200 {
		q.Fatalf("reading the merge request's notes answered %d", status)
	}
	for _, note := range notes {
		q.texts = append(q.texts, note.Body)
	}
}

func (q *pairQualification) ticketToMerge() {
	ticket := q.newTicket("Qualification: one line from a ticket")
	if state, err := q.in.itemState(ticket); err == nil {
		q.Fatalf("an unassigned ticket became a Work Item in state %s", state)
	}
	q.handOver(ticket)
	merge := q.deliver(ticket)
	eventually(q.T, q.in.accounts.patience, "GitLab does not merge", func() error {
		if status := q.reviewer.call(http.MethodPut, fmt.Sprintf("%s/merge_requests/%d/merge", q.project, merge.IID), map[string]any{}, nil); status != 200 {
			return fmt.Errorf("the merge answered %d", status)
		}
		return nil
	})
	q.reaches(ticket, work.StateDone)
	q.ticketSays(ticket, q.in.accounts.doneStatus, merge.WebURL)
}

func (q *pairQualification) clickUpTokenRefused() {
	eventually(q.T, q.in.accounts.patience, "Ploeg did not read what is assigned in the List it was bound to", func() error {
		return q.in.assignmentsRead(q.in.accounts.list)
	})
	ticket := q.newTicket("Qualification: handed over during an outage")
	q.in.secrets.goStale(credentialPath(q.clickUpID), refusedClickUpToken)
	q.assign(ticket, "add")
	eventually(q.T, q.in.accounts.patience, "ClickUp did not deliver the assignment", func() error {
		if len(q.in.handOverAnswers(ticket)) == 0 {
			return fmt.Errorf("no delivery")
		}
		return nil
	})
	for _, status := range q.in.handOverAnswers(ticket) {
		if status == http.StatusUnauthorized || status == http.StatusGone {
			q.Fatalf("Ploeg answered %d, for which ClickUp suspends the webhook", status)
		}
	}
	if state, err := q.in.itemState(ticket); err == nil {
		q.Fatalf("a ticket Ploeg could not read became a Work Item in state %s", state)
	}
	if state := q.in.probedState("tracker", q.clickUpID); state != "invalid" {
		q.Fatalf("a connection whose token ClickUp refuses is %q", state)
	}
	done := q.in.connectClickUp(q.in.accounts.clickUpMember, q.clickUpID)
	if done.Status >= 300 || done.text("connection.id") != q.clickUpID || done.text("connection.state") != "active" {
		q.Fatalf("reconnecting ClickUp = %d %v", done.Status, done.Body)
	}
	q.reaches(ticket, work.StateQueued, work.StateActive)
	q.closeUnmerged(q.deliver(ticket))
	q.retire(ticket)
}

func (q *pairQualification) closeUnmerged(merge openMerge) {
	q.Helper()
	if status := q.reviewer.call(http.MethodPut, fmt.Sprintf("%s/merge_requests/%d", q.project, merge.IID), map[string]any{"state_event": "close"}, nil); status != 200 {
		q.Fatalf("closing the merge request answered %d", status)
	}
}

func (q *pairQualification) retire(ticket string) {
	q.Helper()
	q.assign(ticket, "rem")
	if status := q.person.call(http.MethodPut, "/task/"+ticket, map[string]any{"status": q.in.accounts.doneStatus}, nil); status != 200 {
		q.Fatalf("closing the ticket answered %d", status)
	}
}

func (q *pairQualification) gitLabTokenRefused() {
	ticket := q.newTicket("Qualification: queued when GitLab starts to refuse the token")
	q.handOver(ticket)
	token := q.in.storedToken(q.gitLabID)
	if status := q.account(token).call(http.MethodDelete, "/personal_access_tokens/self", nil, nil); status != 204 {
		q.Fatalf("revoking the service account's token answered %d", status)
	}
	q.tokenDies(token, "the revoked service account token")
	before := len(q.in.mintedTokens())
	started := false
	err := q.in.work(q.in.countStart(&started))
	if started || len(q.in.mintedTokens()) != before {
		q.Fatalf("a Run started without a token of its own (%v)", err)
	}
	if merges := q.mergesOf(ticket); len(merges) != 0 {
		q.Fatalf("%d merge requests without a token", len(merges))
	}
	if state := q.in.probedState("forge", q.gitLabID); state != "invalid" {
		q.Fatalf("a connection whose token GitLab refuses is %q", state)
	}
	late := q.newTicket("Qualification: handed over after GitLab refused the token")
	q.handOver(late)
	if team, err := q.in.itemTeam(late); err != nil || team != qualificationTeam {
		q.Fatalf("a ticket handed over while GitLab is cut off is work of Team %q: %v", team, err)
	}
	q.retire(late)
	owner := q.nextOwnerToken()
	done := q.in.connectGitLab(owner, q.in.accounts.targetGroup(), q.gitLabID)
	if done.Status >= 300 || done.text("connection.id") != q.gitLabID || done.text("connection.state") != "active" {
		q.Fatalf("reconnecting GitLab = %d %v", done.Status, done.Body)
	}
	if name := done.text("serviceAccount.username"); name != q.gitLabUsername || done.at("serviceAccount.created") != false {
		q.Fatalf("the reconnect acts as %q, not as %q", name, q.gitLabUsername)
	}
	q.tokenDies(owner, "the Owner's third token")
	q.closeUnmerged(q.deliver(ticket))
	q.retire(ticket)
}

func (q *pairQualification) refuseBelowOwner() {
	refused := q.in.connectGitLab(q.in.accounts.gitLabReviewer, q.in.accounts.targetGroup(), "")
	q.refusedWith(refused, 422, "probe_failed", "connecting with a token of a person who is no Owner")
	q.tokenDies(q.in.accounts.gitLabReviewer, "the refused person's token")
}

func (q *pairQualification) disconnect() {
	token := q.in.storedToken(q.gitLabID)
	hooks := func() (int, error) {
		var found []map[string]any
		status := q.account(token).call(http.MethodGet, q.project+"/hooks", nil, &found)
		if status != 200 {
			return 0, fmt.Errorf("listing GitLab webhooks answered %d", status)
		}
		n := 0
		for _, h := range found {
			if raw, _ := h["url"].(string); strings.HasPrefix(raw, q.in.accounts.publicURL) {
				n++
			}
		}
		return n, nil
	}
	if n, err := hooks(); err != nil || n != 1 {
		q.Fatalf("%d GitLab webhooks point at Ploeg (%v)", n, err)
	}
	for _, path := range []string{"/teams/" + qualificationTeam + "/tracker-bindings/" + q.binding, "/targets/" + q.target} {
		if removed := q.in.operator(http.MethodDelete, path, nil); removed.Status >= 300 {
			q.Fatalf("removing %s = %d %v", path, removed.Status, removed.Body)
		}
	}
	if n, err := hooks(); err != nil || n != 0 {
		q.Errorf("%d GitLab webhooks still point at Ploeg (%v)", n, err)
	}
	if n := q.clickUpHooks(); n != 0 {
		q.Errorf("%d ClickUp webhooks still point at Ploeg", n)
	}
	for _, path := range []string{"/tracker-connections/" + q.clickUpID, "/forge-connections/" + q.gitLabID} {
		if removed := q.in.operator(http.MethodDelete, path, nil); removed.Status >= 300 {
			q.Fatalf("removing %s = %d %v", path, removed.Status, removed.Body)
		}
	}
	q.tokenDies(token, "the disconnected service account's token")
}

func (q *pairQualification) clickUpHooks() int {
	q.Helper()
	member := clickUpPerson{q.in.accounts.clickUpAPI, q.in.accounts.clickUpMember}
	var teams struct {
		Teams []struct {
			ID string `json:"id"`
		} `json:"teams"`
	}
	if status := member.call(http.MethodGet, "/team", nil, &teams); status != 200 {
		q.Fatalf("listing ClickUp Workspaces answered %d", status)
	}
	n := 0
	for _, team := range teams.Teams {
		var hooks struct {
			Webhooks []struct {
				Endpoint string `json:"endpoint"`
			} `json:"webhooks"`
		}
		if status := member.call(http.MethodGet, "/team/"+team.ID+"/webhook", nil, &hooks); status != 200 {
			q.Fatalf("listing ClickUp webhooks answered %d", status)
		}
		for _, h := range hooks.Webhooks {
			if strings.HasPrefix(h.Endpoint, q.in.accounts.publicURL) {
				n++
			}
		}
	}
	return n
}

func (q *pairQualification) release() {
	q.in.secrets.recover(credentialPath(q.clickUpID))
	for _, path := range []string{"/teams/" + qualificationTeam + "/tracker-bindings/" + q.binding, "/targets/" + q.target,
		"/tracker-connections/" + q.clickUpID, "/forge-connections/" + q.gitLabID} {
		if !strings.HasSuffix(path, "/") {
			q.in.operator(http.MethodDelete, path, nil)
		}
	}
}

func (q *pairQualification) showedNoToken() {
	secrets := slices.Concat(q.in.accounts.secrets(), q.in.mintedTokens(), q.in.secrets.everHeld())
	shown := map[string]string{"the log": q.in.log.String(), "an operator answer": strings.Join(q.in.answers, "\n"), "a ticket or merge request": strings.Join(q.texts, "\n")}
	for _, secret := range secrets {
		if len(secret) < 12 {
			continue
		}
		for where, text := range shown {
			if strings.Contains(text, secret) {
				q.Errorf("%s shows a token", where)
			}
		}
	}
}

func (in *pairInstallation) redactedLog() string {
	text := in.log.String()
	for _, secret := range slices.Concat(in.accounts.secrets(), in.mintedTokens(), in.secrets.everHeld()) {
		if len(secret) >= 8 {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text[max(0, len(text)-20000):]
}
