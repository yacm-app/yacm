// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.

// Sets the version and the SHA-256 of the release files in the Scoop
// manifest, the Chocolatey package and the AUR package after a release:
//   node build/package-managers.mjs 1.2.0 SHA256SUMS.txt
// SHA256SUMS.txt is the release file of that version; the AUR package also
// takes the menu entry and icons at the tag v<version>, which must be here.
import { readFileSync, writeFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';

const version = (process.argv[2] || '').replace(/^v/, '');
const sumsFile = process.argv[3];
if (!/^\d+\.\d+\.\d+$/.test(version) || !sumsFile) {
  console.error('usage: node build/package-managers.mjs <version> <SHA256SUMS.txt> (final versions only)');
  process.exit(2);
}
const sums = {};
for (const line of readFileSync(sumsFile, 'utf8').split('\n')) {
  const m = line.match(/^([0-9a-f]{64})\s+\*?(\S+)$/);
  if (m) sums[m[2]] = m[1];
}
const sum = arch => {
  const f = `yacm-${version}-windows-${arch}.zip`;
  if (!sums[f]) { console.error(`${f} is not in ${sumsFile}`); process.exit(1); }
  return sums[f];
};
const x64 = sum('x64'), arm64 = sum('arm64');
const at = p => new URL(p, import.meta.url);

const scoop = JSON.parse(readFileSync(at('scoop/yacm.json'), 'utf8'));
scoop.version = version;
for (const [key, arch, hash] of [['64bit', 'x64', x64], ['arm64', 'arm64', arm64]]) {
  const a = scoop.architecture[key];
  a.url = `https://github.com/yacm-app/yacm/releases/download/v${version}/yacm-${version}-windows-${arch}.zip`;
  a.hash = hash;
  a.extract_dir = `yacm-${version}-windows-${arch}`;
}
writeFileSync(at('scoop/yacm.json'), JSON.stringify(scoop, null, 4) + '\n');

const edit = (p, pairs) => {
  let s = readFileSync(at(p), 'utf8');
  for (const [re, to] of pairs) {
    if (!re.test(s)) { console.error(`${p}: ${re} not found`); process.exit(1); }
    s = s.replace(re, to);
  }
  writeFileSync(at(p), s);
};
edit('chocolatey/yacm.nuspec', [
  [/<version>[^<]*<\/version>/, `<version>${version}</version>`],
  [/releases\/tag\/v[^<]*</, `releases/tag/v${version}<`],
]);
edit('chocolatey/tools/chocolateyinstall.ps1', [
  [/\$version = '[^']*'/, `$version = '${version}'`],
  [/x64   = '[0-9a-f]{64}'/, `x64   = '${x64}'`],
  [/arm64 = '[0-9a-f]{64}'/, `arm64 = '${arm64}'`],
]);

// AUR: the Linux tar.gz, and the files at the tag.
const linux = `yacm-${version}-linux-amd64.tar.gz`;
if (!sums[linux]) { console.error(`${linux} is not in ${sumsFile}`); process.exit(1); }
const atTag = f => createHash('sha256')
  .update(execFileSync('git', ['show', `v${version}:${f}`], { maxBuffer: 1 << 26 })).digest('hex');
const aur = [sums[linux], ...['build/linux/yacm.desktop', 'build/icon.svg', 'build/appicon-256.png'].map(atTag)];
let pkgbuild = readFileSync(at('aur/PKGBUILD'), 'utf8')
  .replace(/^pkgver=.*$/m, `pkgver=${version}`)
  .replace(/^pkgrel=.*$/m, 'pkgrel=1')
  .replace(/^sha256sums=\([^)]*\)/m, 'sha256sums=(' + aur.map(h => `'${h}'`).join('\n            ') + ')');
writeFileSync(at('aur/PKGBUILD'), pkgbuild);
let srcinfo = readFileSync(at('aur/.SRCINFO'), 'utf8')
  .replace(/^\tpkgver = .*$/m, `\tpkgver = ${version}`)
  .replace(/^\tpkgrel = .*$/m, '\tpkgrel = 1')
  .replace(/(v|yacm-)\d+\.\d+\.\d+(?=[/.-])/g, `$1${version}`);
let i = 0;
srcinfo = srcinfo.replace(/^\tsha256sums = .*$/gm, () => `\tsha256sums = ${aur[i++]}`);
writeFileSync(at('aur/.SRCINFO'), srcinfo);
console.log(`Scoop, Chocolatey and AUR files set to ${version}.`);
