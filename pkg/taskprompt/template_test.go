package taskprompt

import (
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

func TestAWriterFillsInTheTemplateOfItsForge(t *testing.T) {
	for forge, template := range map[string]string{
		harness.ForgeGitLab: "template for a merge request, such as .gitlab/merge_request_templates/Default.md",
		harness.ForgeGitHub: "template for a pull request, such as .github/pull_request_template.md",
		"":                  "template for a pull request, such as .forgejo/pull_request_template.md",
	} {
		spec := limitedSpec(harness.RunLimits{})
		spec.Repo.Forge = forge
		if prompt := Compose(spec, true, "", false); !strings.Contains(prompt, template) {
			t.Errorf("forge %q: the prompt does not say %q", forge, template)
		}
	}
}
