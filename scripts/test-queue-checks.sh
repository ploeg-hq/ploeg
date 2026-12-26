#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
fail() { echo "queue checks: $1" >&2; exit 1; }

mkdir -p "$fixture/bin" "$fixture/repository"
cat > "$fixture/bin/gh" <<'GH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$ASKED"
printf '%s' "$ANSWER"
exit "$STATUS"
GH
chmod +x "$fixture/bin/gh"
cd "$fixture/repository"
git init --quiet
git -c user.name=test -c user.email=test@example.invalid commit --quiet --allow-empty -m candidate
git tag v0.2.0-rc.1
git tag v0.2.0
commit=$(git rev-parse HEAD)

passed() {
  : > "$fixture/output"
  : > "$fixture/asked"
  PATH="$fixture/bin:$PATH" ASKED="$fixture/asked" ANSWER="$2" STATUS="$3" GITHUB_REPOSITORY=ploeg-hq/ploeg GITHUB_OUTPUT="$fixture/output" \
    bash "$root/scripts/queue-checks.sh" "$1" > "$fixture/said" || fail "$1 stopped the release on the answer '$2'"
  cat "$fixture/output"
}

[[ "$(passed v0.2.0-rc.1 1 0)" == passed=true ]] || fail 'a commit the merge queue passed is checked again'
[[ "$(< "$fixture/asked")" == "api repos/ploeg-hq/ploeg/actions/workflows/ci.yml/runs?head_sha=$commit&event=merge_group&status=success&per_page=1 --jq .total_count" ]] \
  || fail 'it asks about something else than a merge queue run of CI that passed on exactly this commit'
[[ "$(passed v0.2.0-rc.1 0 0)" == passed=false ]] || fail 'a commit no queue run passed is not checked'
[[ "$(passed v0.2.0-rc.1 '' 0)" == passed=false ]] || fail 'an empty answer counts as passed'
[[ "$(passed v0.2.0-rc.1 null 0)" == passed=false ]] || fail 'an answer without a number counts as passed'
[[ "$(passed v0.2.0-rc.1 1 1)" == passed=false ]] || fail 'a refused question counts as passed'
[[ "$(passed v0.2.0 1 0)" == passed=false ]] || fail 'a stable release is not checked'
[[ ! -s "$fixture/asked" ]] || fail 'a stable release asks what the queue did'

cd "$root"
uv run --no-project --with pyyaml==6.0.3 python - <<'PY'
import sys
import yaml

def workflow(name):
    with open(f'.github/workflows/{name}') as file:
        return yaml.safe_load(file)

problems = []
release = workflow('release.yml')['jobs']['release']
steps = release['steps']
asks = next((index for index, step in enumerate(steps) if step.get('run') == 'bash scripts/queue-checks.sh "$RELEASE_TAG"'), None)
validates = next(index for index, step in enumerate(steps) if step.get('run') == 'bash scripts/release.sh validate "$RELEASE_TAG"')
if asks is None or steps[asks].get('id') != 'queue' or asks < validates:
    problems.append('release.yml does not ask what the queue did after it validated the tag')
skipped = [step for step in steps if 'steps.queue' in str(step.get('if', ''))]
for step in skipped:
    if step['if'] != "steps.queue.outputs.passed != 'true'":
        problems.append(f'release.yml skips a step on {step["if"]}')
checks = ['mise run verify', 'mise run docs-check']
if [step['run'] for step in skipped if step.get('run') in checks] != checks:
    problems.append('release.yml does not leave exactly verify and docs-check to the queue')
if any(step.get('if') for step in steps if step not in skipped):
    problems.append('release.yml skips a step for another reason')
publish = next(step for step in steps if 'release.sh publish' in str(step.get('run', '')))
if publish.get('if'):
    problems.append('release.yml can skip the publication and its CVE gate')
queued = workflow('ci.yml')['jobs']['verify']
runs = [step.get('run') for step in queued['steps'] if not step.get('if')]
if queued.get('if') or any(check not in runs for check in checks):
    problems.append('the merge queue can pass without the checks the release leaves to it')
for name, job in (('release.yml', release), ('release-candidate.yml', workflow('release-candidate.yml')['jobs']['publish'])):
    if job['permissions'].get('actions') != 'read':
        problems.append(f'{name} may not ask what the queue did')
for problem in problems:
    print(f'queue checks: {problem}', file=sys.stderr)
sys.exit(bool(problems))
PY
echo 'queue checks: ok'
