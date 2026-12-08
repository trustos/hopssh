// Gives a release build of the app the release's version:
//
//   node scripts/set-version.mjs v0.11.40
//
// in tauri.conf.json, which the updater compares with what /desktop/update
// offers (an app that stayed 0.1.0 would be offered every release again),
// and in package.json, which names the archived DMG. Anything but a release
// tag (vX.Y.Z), such as a branch for workflow_dispatch, leaves the version
// as it is: a development build.
import { readFileSync, writeFileSync } from 'node:fs';

const tag = process.argv[2] ?? '';
const m = /^v(\d+\.\d+\.\d+)$/.exec(tag);
if (!m) {
  console.log(`set-version: "${tag}" is not a release tag; the version stays`);
  process.exit(0);
}
for (const file of ['src-tauri/tauri.conf.json', 'package.json']) {
  const conf = JSON.parse(readFileSync(file, 'utf8'));
  conf.version = m[1];
  writeFileSync(file, JSON.stringify(conf, null, 2) + '\n');
  console.log(`set-version: ${file}: ${m[1]}`);
}
