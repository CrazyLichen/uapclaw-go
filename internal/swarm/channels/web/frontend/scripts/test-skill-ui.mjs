import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('..', import.meta.url));
const npm = process.platform === 'win32' ? 'npm.cmd' : 'npm';
const suites = [
  'test:skill-panel-contract',
  'test:skill-graph-layout',
  'test:skill-graph-polling',
  'test:symphony-graph-action',
  'test:skill-hub-endpoint',
  'test:skill-package-prompt',
  'test:new-conversation-draft-preserve',
];

for (const suite of suites) {
  console.log(`\n> npm run ${suite}`);
  const result = spawnSync(npm, ['run', suite], { cwd: root, stdio: 'inherit' });
  if (result.error) throw result.error;
  if (result.status !== 0) process.exit(result.status ?? 1);
}
