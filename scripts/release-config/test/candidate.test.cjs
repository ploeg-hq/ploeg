'use strict';

const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { after, before, test } = require('node:test');

const ROOT = path.resolve(__dirname, '../../..');
const SEMANTIC_RELEASE = path.join(ROOT, 'scripts/release-config/node_modules/semantic-release/bin/semantic-release.js');
const REPOSITORY = 'ploeg-hq/ploeg';
const FORGE_URL = `https://github.com/${REPOSITORY}`;

let api;
let apiUrl;
let scratch;
let createdReleases = [];

function answer(request, response, body) {
  const route = `${request.method} ${request.url.split('?', 1)[0]}`;
  const reply = (status, value) => {
    response.writeHead(status, { 'content-type': 'application/json' });
    response.end(JSON.stringify(value));
  };
  if (route === `GET /repos/${REPOSITORY}`) {
    return reply(200, { permissions: { push: true }, clone_url: `${FORGE_URL}.git`, full_name: REPOSITORY });
  }
  if (route === `POST /repos/${REPOSITORY}/releases`) {
    createdReleases.push(JSON.parse(body));
    return reply(201, { id: 1, html_url: `${FORGE_URL}/releases/1`, upload_url: `${apiUrl}/upload{?name,label}` });
  }
  return reply(404, { message: `unexpected ${route}` });
}

before(async () => {
  scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'ploeg-release-config-'));
  api = http.createServer((request, response) => {
    const chunks = [];
    request.on('data', (chunk) => chunks.push(chunk));
    request.on('end', () => answer(request, response, Buffer.concat(chunks).toString('utf8')));
  });
  await new Promise((resolve) => api.listen(0, '127.0.0.1', resolve));
  apiUrl = `http://127.0.0.1:${api.address().port}`;
});

after(() => {
  api.close();
  fs.rmSync(scratch, { recursive: true, force: true });
});

function repositoryEnvironment(remote) {
  const settings = [
    ['user.name', 'Release config test'],
    ['user.email', 'release-test@example.invalid'],
    ['commit.gpgsign', 'false'],
    ['protocol.file.allow', 'always'],
    [`url.${remote}.insteadOf`, FORGE_URL],
  ];
  const environment = {
    PATH: process.env.PATH,
    HOME: scratch,
    GIT_CONFIG_NOSYSTEM: '1',
    GIT_CONFIG_COUNT: String(settings.length),
  };
  settings.forEach(([key, value], index) => {
    environment[`GIT_CONFIG_KEY_${index}`] = key;
    environment[`GIT_CONFIG_VALUE_${index}`] = value;
  });
  return environment;
}

function releaseRepository(releaseConfig = `module.exports = require(${JSON.stringify(path.join(ROOT, '.releaserc.cjs'))});\n`) {
  const directory = fs.mkdtempSync(path.join(scratch, 'repository-'));
  const remote = path.join(directory, 'remote.git');
  const checkout = path.join(directory, 'checkout');
  const environment = repositoryEnvironment(remote);
  const git = (...args) => execFileSync('git', args, { cwd: checkout, env: environment, encoding: 'utf8' }).trim();
  execFileSync('git', ['init', '--quiet', '--bare', '-b', 'main', remote], { env: environment });
  fs.mkdirSync(path.join(checkout, 'scripts'), { recursive: true });
  fs.copyFileSync(path.join(ROOT, 'scripts/release.sh'), path.join(checkout, 'scripts/release.sh'));
  fs.writeFileSync(path.join(checkout, '.releaserc.cjs'), releaseConfig);
  git('init', '--quiet', '-b', 'main');
  git('remote', 'add', 'origin', FORGE_URL);
  git('add', '--', 'scripts/release.sh', '.releaserc.cjs');
  git('commit', '--quiet', '-m', 'chore: start');
  git('tag', 'v0.1.0');
  git('switch', '--quiet', '-c', 'development');
  return {
    git,
    commit: (message) => git('commit', '--quiet', '--allow-empty', '-m', message),
    candidate(tag) {
      git('tag', tag);
      git('notes', '--ref', `semantic-release-${tag}`, 'add', '-f', '-m', '{"channels":[null]}', tag);
    },
    configure(source) {
      fs.writeFileSync(path.join(checkout, '.releaserc.cjs'), source);
    },
    async release(branch = 'development') {
      git('push', '--quiet', 'origin', 'main', 'development', '--tags');
      git('push', '--quiet', 'origin', 'refs/notes/*:refs/notes/*');
      git('switch', '--quiet', branch);
      const output = path.join(directory, 'output');
      fs.writeFileSync(output, '');
      createdReleases = [];
      const child = spawn(process.execPath, [SEMANTIC_RELEASE], {
        cwd: checkout,
        env: {
          ...environment,
          CI: 'true',
          GITHUB_ACTIONS: 'true',
          GITHUB_EVENT_NAME: 'push',
          GITHUB_REF: `refs/heads/${branch}`,
          GITHUB_REPOSITORY: REPOSITORY,
          GITHUB_API_URL: apiUrl,
          GITHUB_TOKEN: 'not-a-token',
          GITHUB_OUTPUT: output,
        },
      });
      let log = '';
      child.stdout.on('data', (chunk) => (log += chunk));
      child.stderr.on('data', (chunk) => (log += chunk));
      const status = await new Promise((resolve) => child.on('close', resolve));
      const remoteRefs = execFileSync('git', ['ls-remote', remote], { env: environment, encoding: 'utf8' });
      const remoteTags = new Map(
        remoteRefs
          .split('\n')
          .filter((line) => line.includes('refs/tags/'))
          .map((line) => line.split('\trefs/tags/').reverse())
      );
      return {
        status,
        log,
        remoteTags,
        remoteDevelopment: remoteRefs.split('\n').find((line) => line.endsWith('refs/heads/development')).split('\t')[0],
        outputs: fs.readFileSync(output, 'utf8').trim(),
        releases: createdReleases,
      };
    },
  };
}

test('a fix cuts the next candidate as a tag on the merged commit and a draft prerelease', async () => {
  const repository = releaseRepository();
  repository.commit('feat: earlier');
  repository.candidate('v0.2.0-rc.3');
  repository.commit('fix(worker): stop a stray request');
  const merged = repository.git('rev-parse', 'HEAD');

  const result = await repository.release();

  assert.equal(result.status, 0, result.log);
  assert.equal(result.outputs, 'version=0.2.0-rc.4\ntag=v0.2.0-rc.4');
  assert.equal(result.remoteTags.get('v0.2.0-rc.4'), merged);
  assert.equal(result.remoteDevelopment, merged, 'a release writes nothing back to development');
  assert.equal(result.releases.length, 1);
  const [release] = result.releases;
  assert.equal(release.tag_name, 'v0.2.0-rc.4');
  assert.equal(release.draft, true);
  assert.equal(release.prerelease, true);
  assert.match(release.body, /### Fixed\n\n\* \*\*worker:\*\* stop a stray request/);
});

test('a breaking change raises the minor version, never the major', async () => {
  const repository = releaseRepository();
  repository.candidate('v0.2.0');
  repository.commit('feat(api)!: drop the old route\n\nBREAKING CHANGE: use the new route');

  const result = await repository.release();

  assert.equal(result.status, 0, result.log);
  assert.equal(result.outputs, 'version=0.3.0-rc.1\ntag=v0.3.0-rc.1');
  assert.match(result.releases[0].body, /BREAKING CHANGES[\s\S]*use the new route/);
});

test("a dependency's own breaking change is a patch", async () => {
  const repository = releaseRepository();
  repository.candidate('v0.2.0');
  repository.commit('fix(deps)!: raise a library');

  const result = await repository.release();

  assert.equal(result.status, 0, result.log);
  assert.equal(result.outputs, 'version=0.2.1-rc.1\ntag=v0.2.1-rc.1');
});

test('documentation, tests and workflow changes cut nothing', async () => {
  const repository = releaseRepository();
  repository.candidate('v0.2.0-rc.3');
  for (const message of ['docs: explain', 'test: cover', 'ci(release): pin', 'chore: tidy']) repository.commit(message);

  const result = await repository.release();

  assert.equal(result.status, 0, result.log);
  assert.equal(result.outputs, '');
  assert.equal(result.releases.length, 0);
  assert.deepEqual([...result.remoteTags.keys()].sort(), ['v0.1.0', 'v0.2.0-rc.3']);
});

test('a commit that is not conventional stops the release until its sha is waived', async () => {
  const repository = releaseRepository();
  repository.candidate('v0.2.0-rc.3');
  repository.commit('fix: a releasable change');
  repository.commit('Fixed something');
  const offender = repository.git('rev-parse', 'HEAD');

  const refused = await repository.release();

  assert.notEqual(refused.status, 0);
  assert.match(refused.log, new RegExp(offender.slice(0, 12)));
  assert.equal(refused.releases.length, 0);
  assert.equal(refused.remoteTags.has('v0.2.0-rc.4'), false);

  repository.configure(
    `module.exports = require(${JSON.stringify(path.join(ROOT, 'scripts/release-config'))}).makeConfig({ waivedCommits: ['${offender}'] });\n`
  );
  const waived = await repository.release();

  assert.equal(waived.status, 0, waived.log);
  assert.equal(waived.outputs, 'version=0.2.0-rc.4\ntag=v0.2.0-rc.4');
});

test('a push to main cuts no stable release', async () => {
  const repository = releaseRepository();
  repository.git('switch', '--quiet', 'main');
  repository.commit('fix: straight to main');

  const result = await repository.release('main');

  assert.notEqual(result.status, 0);
  assert.match(result.log, /needs a reviewed stable release/);
  assert.equal(result.releases.length, 0);
  assert.deepEqual([...result.remoteTags.keys()], ['v0.1.0']);
});
