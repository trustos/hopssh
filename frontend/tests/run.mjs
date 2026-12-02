// Runs every tests/*.test.mjs, each in its own process (the files end with
// process.exit). npm test runs this, so a new test file is run without being
// added to a list: three were once written and left out of the list.
import { readdirSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const dir = dirname(fileURLToPath(import.meta.url));
const files = readdirSync(dir)
	.filter((f) => f.endsWith('.test.mjs'))
	.sort();
if (files.length === 0) {
	console.error(`no *.test.mjs in ${dir}`);
	process.exit(1);
}

const failed = [];
for (const f of files) {
	console.log(`\n== ${f}`);
	const r = spawnSync(process.execPath, [join(dir, f)], { stdio: 'inherit' });
	if (r.status !== 0) failed.push(f);
}
console.log(failed.length ? `\nFAILED: ${failed.join(', ')}` : `\nall ${files.length} test files passed`);
process.exit(failed.length ? 1 : 0);
