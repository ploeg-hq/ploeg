'use strict';

const { assertConventional } = require('./conventional-commits.cjs');
const { mergeCommitHashes } = require('./merge-commits.cjs');

async function analyzeCommits(pluginConfig, context) {
  const { allowedTypes, waivedCommits, ...analyzerConfig } = pluginConfig;
  assertConventional(context.commits, {
    allowedTypes,
    waivedCommits,
    mergeCommits: mergeCommitHashes(context.commits, { cwd: context.cwd }),
  });
  const { analyzeCommits: analyze } = await import('@semantic-release/commit-analyzer');
  return analyze(analyzerConfig, context);
}

module.exports = { analyzeCommits };
