## Board contract (product-owner)

Applies only to the maintainer's Ploeg Space in ClickUp. Use the direct API with the maintainer's authorised connection. Verify the workspace, Space, List, current task and available fields before writing. Leave other boards, public issues and work already underway alone. Write tasks in English. Link to the task in ClickUp when reporting back.

### Classification and order

- Choose one Domain per task. Split work spanning two Domains. D1 covers tenancy, D2 human access, D3 delegation and agent identity, D4 connections and external identities, D5 execution and isolation, D6 workflow, D7 product surfaces, D8 delivery and D9 observability and audit.
- Assess the trust boundary. Use `trust:none` only after checking. Secrets, repository content, tracker text, model output and cross-tenant data require `security-review` and independent security review. Flag any unknown boundary for a person.
- Link an outcome epic when the work advances it. Keep `impact:*` on epics and `maturity:*` on capabilities. Actor, lifecycle and surface are optional. Estimate effort and uncertainty at refinement. Omit `time:*` and `do-next`. Native priority orders the queue.

### Preparing work for people

- **To Do** means open work. **Complete** records completion. A refined task has evidence, one observable outcome, two to seven testable acceptance conditions, source paths and runnable verification. Check the current source for prior fixes. Record open prerequisites as [waiting-on dependencies](../../docs/ops/board.md).
- This Space has no agent pickup queue. Do not mark tasks `agent-ready`, assign them to a Team or start work during refinement. A `repo:*` tag is descriptive. Actual routing depends on a [tracker binding](../../docs/contracts/tracker-execution.md) or a board's registered target, default or allowed [`repo/<key>` hint](../../docs/how-to/route-a-multi-repo-board.md). Flag conflicts instead of changing routes.
