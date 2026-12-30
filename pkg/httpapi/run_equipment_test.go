package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestThePromptStartedCheckpointRecordsEquipmentThatTheDetailReadsServe(t *testing.T) {
	s, bootstrap := secureWorkerFixture(t, &managedBrokerFixture{})
	consumers, operator := operatorTestConsumers(t, []string{"bronze"}, false)
	s.OperatorConfig = OperatorConfig{Consumers: consumers}
	w := workerRequest(s, "POST", "/api/v1/claim", bootstrap, "pod", `{"team":"bronze","role":"reviewer","harness":"acp","harnessProfile":"openhands","forgeTokenIsolation":"proxy","llmKeyIsolation":"proxy"}`)
	var claim struct {
		RunToken     string `json:"runToken"`
		ControlToken string `json:"controlToken"`
	}
	if w.Code != 200 || json.NewDecoder(w.Body).Decode(&claim) != nil {
		t.Fatalf("claim=%d %s", w.Code, w.Body.String())
	}
	body := `{"phase":"prompt_started","equipment":{"skills":[{"name":"review","source":"registry","from":"house","digest":"sha256:ab"}],"tools":[{"name":"tracker","source":"registry"},{"name":"docs","source":"gateway"}],"plugins":[],"instructions":["AGENTS.md",".claude/rules/php.md"],"omitted":0}}`
	if w := workerRequest(s, "POST", "/api/v1/runs/"+claim.RunToken+"/checkpoint", claim.ControlToken, "pod", body); w.Code != 204 {
		t.Fatalf("checkpoint=%d %s", w.Code, w.Body.String())
	}
	runID := runIDOf(t, claim.RunToken)
	itemID, _ := runConfigEndpoints(t, runID)
	want := []string{`"name":"review"`, `"from":"house"`, `"source":"gateway"`, `".claude/rules/php.md"`}
	for _, endpoint := range []string{fmt.Sprintf("runs/%d", runID), fmt.Sprintf("work-items/%d", itemID)} {
		compact := strings.NewReplacer(" ", "", "\n", "").Replace(string(operatorSchemaGET(t, s, operator, endpoint)))
		for _, part := range want {
			if !strings.Contains(compact, part) {
				t.Errorf("%s lacks %s: %s", endpoint, part, compact)
			}
		}
	}
	if raw := string(operatorSchemaGET(t, s, operator, "runs")); strings.Contains(raw, `"equipment"`) {
		t.Errorf("the Run list carries equipment: %s", raw)
	}
}
