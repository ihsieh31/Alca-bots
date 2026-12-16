import { readFileSync, existsSync } from 'node:fs';
import { join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';
import { gzipSync } from 'node:zlib';

const limitBytes = 204800;
const webRoot = join(dirname(fileURLToPath(import.meta.url)), '..');
const distRoot = join(webRoot, 'dist');
const manifestPath = join(distRoot, '.vite', 'manifest.json');

if (!existsSync(manifestPath)) {
  console.error(`找不到 ${manifestPath}，請先執行 npm --prefix web run build`);
  process.exit(1);
}

const manifest = JSON.parse(readFileSync(manifestPath, 'utf8'));
const gzipSize = (relativePath) => gzipSync(readFileSync(join(distRoot, relativePath)), { level: 9 }).length;

const initialFiles = new Set();
const visitedKeys = new Set();
const visit = (key) => {
  if (visitedKeys.has(key)) return;
  visitedKeys.add(key);
  const chunk = manifest[key];
  if (!chunk) return;
  initialFiles.add(chunk.file);
  for (const cssFile of chunk.css ?? []) initialFiles.add(cssFile);
  for (const importedKey of chunk.imports ?? []) visit(importedKey);
};

const entryKeys = Object.keys(manifest).filter((key) => manifest[key].isEntry);
if (entryKeys.length === 0) {
  console.error('manifest 裡沒有 isEntry 的 chunk');
  process.exit(1);
}
entryKeys.forEach(visit);

const rows = [];
if (existsSync(join(distRoot, 'index.html'))) rows.push(['index.html', gzipSize('index.html')]);
for (const file of [...initialFiles].sort()) rows.push([file, gzipSize(file)]);
const initialTotal = rows.reduce((sum, [, size]) => sum + size, 0);

console.log('首次載入：');
for (const [file, size] of rows) console.log(`  ${file}  ${size} bytes`);

const lazyFiles = new Set();
for (const chunk of Object.values(manifest)) {
  if (!initialFiles.has(chunk.file)) lazyFiles.add(chunk.file);
  for (const cssFile of chunk.css ?? []) if (!initialFiles.has(cssFile)) lazyFiles.add(cssFile);
}
if (lazyFiles.size > 0) {
  console.log('按需載入（不計入首次載入）：');
  for (const file of [...lazyFiles].sort()) console.log(`  ${file}  ${gzipSize(file)} bytes`);
}

const verdict = initialTotal <= limitBytes ? 'PASS' : 'FAIL';
console.log(`initial gzip <= ${limitBytes} bytes: ${verdict} (${initialTotal} bytes)`);
process.exit(initialTotal <= limitBytes ? 0 : 1);
