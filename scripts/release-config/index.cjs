'use strict';

const { STANDARD_TYPES, MINIMUM_WAIVER_SHA_LENGTH, isWaiverSha } = require('./lib/conventional-commits.cjs');

const COMMIT_ANALYZER_PLUGIN = require.resolve('./lib/commit-analyzer.cjs');

const BRANCHES = ['main', { name: 'development', prerelease: 'rc', channel: false }];

const RELEASE_RULES = [
  { breaking: true, release: 'minor' },
  { revert: true, release: 'patch' },
  { type: 'feat', release: 'minor' },
  { type: 'fix', release: 'patch' },
  { type: 'perf', release: 'patch' },
  { type: 'refactor', release: 'patch' },
  { type: 'chore', scope: 'deps', release: 'patch' },
  { type: 'build', scope: 'deps', release: 'patch' },
];

const NOTES_TYPES = [
  { type: 'chore', scope: 'deps', section: 'Dependencies' },
  { type: 'build', scope: 'deps', section: 'Dependencies' },
  { type: 'feat', section: 'Added' },
  { type: 'fix', section: 'Fixed' },
  { type: 'perf', section: 'Performance' },
  { type: 'refactor', section: 'Changed' },
  { type: 'revert', section: 'Reverts' },
  { type: 'docs', section: 'Docs' },
  { type: 'test', section: 'Tests' },
  { type: 'build', section: 'Build' },
  { type: 'ci', section: 'CI' },
  { type: 'style', section: 'Style' },
  { type: 'chore', section: 'Internal' },
];

const PARSER_OPTIONS = {
  noteKeywords: ['BREAKING CHANGE', 'BREAKING CHANGES', 'BREAKING'],
  breakingHeaderPattern: '^(\\w*)(?:\\((?!(?:deps|gitops)\\))([^)]*)\\))?!: (.+)$',
};

const OUTPUT_CMD =
  'echo "version=${nextRelease.version}" >> "$GITHUB_OUTPUT" && ' +
  'echo "tag=${nextRelease.gitTag}" >> "$GITHUB_OUTPUT"';

function assertWaivedCommits(waivedCommits) {
  if (Array.isArray(waivedCommits) && waivedCommits.every(isWaiverSha)) return;
  throw new Error(
    `ploeg-release-config: waivedCommits must list lowercase commit shas of at least ${MINIMUM_WAIVER_SHA_LENGTH} characters.`
  );
}

/**
 * Builds the semantic-release configuration that cuts Ploeg's candidates (ADR 0115): a tag on the merged commit and
 * a draft GitHub release, with nothing committed back. `waivedCommits` lists merged commits whose header is not
 * conventional and that a release may pass over.
 */
function makeConfig({ waivedCommits = [] } = {}) {
  assertWaivedCommits(waivedCommits);
  return {
    branches: BRANCHES,
    tagFormat: 'v${version}',
    plugins: [
      [
        COMMIT_ANALYZER_PLUGIN,
        {
          preset: 'conventionalcommits',
          releaseRules: RELEASE_RULES,
          parserOpts: PARSER_OPTIONS,
          allowedTypes: STANDARD_TYPES,
          waivedCommits,
        },
      ],
      [
        '@semantic-release/release-notes-generator',
        { preset: 'conventionalcommits', presetConfig: { types: NOTES_TYPES }, parserOpts: PARSER_OPTIONS },
      ],
      [
        '@semantic-release/exec',
        { verifyReleaseCmd: 'bash scripts/release.sh check ${nextRelease.gitTag}', successCmd: OUTPUT_CMD },
      ],
      ['@semantic-release/github', { successCommentCondition: false, failCommentCondition: false, releasedLabels: false, draftRelease: true }],
    ],
  };
}

module.exports = { makeConfig };
