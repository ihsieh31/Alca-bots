#!/usr/bin/env node
import { readFileSync, writeFileSync, readdirSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const scriptDir = dirname(fileURLToPath(import.meta.url));
const protocolDir = resolve(scriptDir, '../../server/pkg/protocol');
const outputPath = resolve(scriptDir, '../src/protocol/types.ts');

const mode = process.argv.includes('--write') ? 'write' : 'check';

function goSources() {
  return readdirSync(protocolDir)
    .filter((name) => name.endsWith('.go') && !name.endsWith('_test.go'))
    .sort((left, right) => (left === 'types.go' ? -1 : right === 'types.go' ? 1 : left.localeCompare(right)))
    .map((name) => ({ name, text: readFileSync(join(protocolDir, name), 'utf8') }));
}

function matchBrace(text, openIndex) {
  let depth = 0;
  let inBacktick = false;
  let inQuote = false;
  for (let index = openIndex; index < text.length; index += 1) {
    const char = text[index];
    if (inBacktick) {
      if (char === '`') inBacktick = false;
      continue;
    }
    if (inQuote) {
      if (char === '\\') index += 1;
      else if (char === '"') inQuote = false;
      continue;
    }
    if (char === '`') inBacktick = true;
    else if (char === '"') inQuote = true;
    else if (char === '{') depth += 1;
    else if (char === '}') {
      depth -= 1;
      if (depth === 0) return index;
    }
  }
  throw new Error(`找不到對應的右大括號（位置 ${openIndex}）`);
}

function leadingComment(text, startIndex) {
  const before = text.slice(0, startIndex).split('\n');
  before.pop();
  const lines = [];
  while (before.length > 0) {
    const line = before[before.length - 1].trim();
    if (!line.startsWith('//')) break;
    lines.unshift(line.replace(/^\/\/\s?/, ''));
    before.pop();
  }
  return lines;
}

function isExported(name) {
  return /^[A-Z]/.test(name);
}

function parseTag(tag) {
  if (!tag) return null;
  const match = /json:"([^"]*)"/.exec(tag);
  if (!match) return null;
  const [name, ...options] = match[1].split(',');
  return { name, omitempty: options.includes('omitempty') };
}

function parseSources(sources) {
  const structs = [];
  const stringTypes = new Map();
  const constants = [];
  const marshalers = new Map();

  for (const source of sources) {
    const { text } = source;
    const structPattern = /^type\s+([A-Za-z_]\w*)(\[(\w+)\s+any\])?\s+struct\s*\{/gm;
    for (let match = structPattern.exec(text); match; match = structPattern.exec(text)) {
      const [, name, , typeParam] = match;
      if (!isExported(name)) continue;
      const openIndex = match.index + match[0].length - 1;
      const closeIndex = matchBrace(text, openIndex);
      const body = text.slice(openIndex + 1, closeIndex);
      structs.push({
        name,
        typeParam: typeParam ?? null,
        comment: leadingComment(text, match.index),
        fields: parseFields(name, body),
      });
    }

    const stringPattern = /^type\s+([A-Z]\w*)\s+string\s*$/gm;
    for (let match = stringPattern.exec(text); match; match = stringPattern.exec(text)) {
      stringTypes.set(match[1], { comment: leadingComment(text, match.index), values: [] });
    }

    const groupPattern = /^const\s*\(([\s\S]*?)^\)/gm;
    for (let match = groupPattern.exec(text); match; match = groupPattern.exec(text)) {
      for (const line of match[1].split('\n')) {
        const typed = /^\s*([A-Z]\w*)\s+([A-Z]\w*)\s*=\s*"([^"]*)"/.exec(line);
        if (typed) {
          const [, , typeName, value] = typed;
          if (!stringTypes.has(typeName)) stringTypes.set(typeName, { comment: [], values: [] });
          stringTypes.get(typeName).values.push(value);
        }
      }
    }

    const singlePattern = /^const\s+([A-Z]\w*)\s*=\s*"([^"]*)"/gm;
    for (let match = singlePattern.exec(text); match; match = singlePattern.exec(text)) {
      constants.push({ name: match[1], value: match[2], comment: leadingComment(text, match.index) });
    }

    const marshalPattern = /^func\s+\((\w+)\s+([A-Z]\w*)(?:\[\w+\])?\)\s+MarshalJSON\(\)\s*\([^)]*\)\s*\{/gm;
    for (let match = marshalPattern.exec(text); match; match = marshalPattern.exec(text)) {
      const [, receiver, typeName] = match;
      const openIndex = match.index + match[0].length - 1;
      const body = text.slice(openIndex + 1, matchBrace(text, openIndex));
      const fullShape = new RegExp(`type\\s+alias\\s+${typeName}\\b`).test(body);
      const defaulted = new Set();
      const defaultPattern = new RegExp(`if\\s+${receiver}\\.(\\w+)\\s*==\\s*nil`, 'g');
      for (let item = defaultPattern.exec(body); item; item = defaultPattern.exec(body)) defaulted.add(item[1]);
      marshalers.set(typeName, { fullShape, defaulted });
    }
  }

  return { structs, stringTypes, constants, marshalers };
}

function parseFields(structName, body) {
  const fields = [];
  for (const rawLine of body.split('\n')) {
    const line = rawLine.replace(/\/\/.*$/, '').trim();
    if (!line) continue;
    const match = /^([A-Za-z_]\w*(?:\s*,\s*[A-Za-z_]\w*)*)\s+([^\s`]+)\s*(`[^`]*`)?$/.exec(line);
    if (!match) throw new Error(`${structName} 有無法解析的欄位：${line}`);
    const [, names, goType, tagText] = match;
    for (const goName of names.split(',').map((item) => item.trim())) {
      if (!isExported(goName)) continue;
      const tag = parseTag(tagText);
      if (tag && tag.name === '-') continue;
      fields.push({
        goName,
        goType,
        jsonName: tag && tag.name ? tag.name : goName,
        omitempty: tag ? tag.omitempty : false,
      });
    }
  }
  return fields;
}

const numberTypes = new Set([
  'int', 'int8', 'int16', 'int32', 'int64',
  'uint', 'uint8', 'uint16', 'uint32', 'uint64',
  'float32', 'float64', 'byte', 'rune', 'time.Duration',
]);

function splitMapType(goType) {
  let depth = 0;
  for (let index = 4; index < goType.length; index += 1) {
    if (goType[index] === '[') depth += 1;
    if (goType[index] === ']') {
      if (depth === 0) return [goType.slice(4, index), goType.slice(index + 1)];
      depth -= 1;
    }
  }
  throw new Error(`無法解析 map 型別：${goType}`);
}

function tsType(goType, known) {
  if (goType === 'string') return 'string';
  if (goType === 'bool') return 'boolean';
  if (numberTypes.has(goType)) return 'number';
  if (goType === 'time.Time') return 'string';
  if (goType === 'json.RawMessage' || goType === 'any' || goType === 'interface{}') return 'unknown';
  if (goType === '[]byte') return 'string';
  if (goType.startsWith('*')) return `${tsType(goType.slice(1), known)} | null`;
  if (goType.startsWith('[]')) {
    const inner = tsType(goType.slice(2), known);
    return inner.includes(' ') ? `Array<${inner}>` : `${inner}[]`;
  }
  if (goType.startsWith('map[')) {
    const [keyType, valueType] = splitMapType(goType);
    const key = tsType(keyType, known) === 'number' ? 'number' : 'string';
    return `Record<${key}, ${tsType(valueType, known)}>`;
  }
  const generic = /^(\w+)\[(.+)\]$/.exec(goType);
  if (generic) return `${tsType(generic[1], known)}<${tsType(generic[2], known)}>`;
  if (known.has(goType)) return goType;
  throw new Error(`沒有對應的 TS 型別：${goType}`);
}

function nullable(goType) {
  return goType.startsWith('[]') && goType !== '[]byte' ? true : goType.startsWith('map[');
}

function render({ structs, stringTypes, constants, marshalers }) {
  const known = new Set([...structs.map((item) => item.name), ...stringTypes.keys()]);
  for (const item of structs) if (item.typeParam) known.add(item.typeParam);
  const out = [];
  out.push('// 此檔由 web/scripts/verify-protocol.mjs 從 server/pkg/protocol 的 Go 結構與 JSON tag 產生，請勿手改。');
  out.push('// 更新：npm --prefix web run protocol:gen；CI 以 protocol:check 比對。');
  out.push('');
  for (const constant of constants) {
    for (const line of docLines(constant.comment)) out.push(line);
    out.push(`export const ${constant.name} = ${JSON.stringify(constant.value)};`);
    out.push('');
  }
  for (const [name, info] of stringTypes) {
    for (const line of docLines(info.comment)) out.push(line);
    const union = info.values.length > 0 ? info.values.map((value) => JSON.stringify(value)).join(' | ') : 'string';
    out.push(`export type ${name} = ${union};`);
    out.push('');
  }
  for (const struct of structs) {
    const marshal = marshalers.get(struct.name);
    const partial = marshal ? !marshal.fullShape : false;
    for (const line of docLines(struct.comment)) out.push(line);
    const generic = struct.typeParam ? `<${struct.typeParam}>` : '';
    out.push(`export interface ${struct.name}${generic} {`);
    for (const field of struct.fields) {
      const optional = field.omitempty || (partial && field.jsonName !== 'type');
      let type = tsType(field.goType, known);
      if (field.goType.startsWith('*') && field.omitempty) type = tsType(field.goType.slice(1), known);
      const defaulted = marshal && marshal.fullShape && marshal.defaulted.has(field.goName);
      if (nullable(field.goType) && !field.omitempty && !partial && !defaulted) type = `${type} | null`;
      const key = /^[A-Za-z_$][\w$]*$/.test(field.jsonName) ? field.jsonName : JSON.stringify(field.jsonName);
      out.push(`  ${key}${optional ? '?' : ''}: ${type};`);
    }
    out.push('}');
    out.push('');
  }
  return out.join('\n');
}

function docLines(comment) {
  if (!comment || comment.length === 0) return [];
  if (comment.length === 1) return [`/** ${comment[0]} */`];
  return ['/**', ...comment.map((line) => ` * ${line}`), ' */'];
}

const generated = render(parseSources(goSources()));

if (mode === 'write') {
  writeFileSync(outputPath, generated);
  console.log(`已寫入 ${outputPath}`);
  process.exit(0);
}

let current = '';
try {
  current = readFileSync(outputPath, 'utf8');
} catch {
  console.error('web/src/protocol/types.ts 不存在；請執行 npm --prefix web run protocol:gen');
  process.exit(1);
}
if (current !== generated) {
  const currentLines = current.split('\n');
  const generatedLines = generated.split('\n');
  const limit = Math.max(currentLines.length, generatedLines.length);
  let shown = 0;
  for (let index = 0; index < limit && shown < 20; index += 1) {
    if (currentLines[index] !== generatedLines[index]) {
      console.error(`第 ${index + 1} 行：`);
      console.error(`  目前：${currentLines[index] ?? '（無）'}`);
      console.error(`  應為：${generatedLines[index] ?? '（無）'}`);
      shown += 1;
    }
  }
  console.error('protocol 型別與 Go DTO 不一致；請執行 npm --prefix web run protocol:gen 後提交。');
  process.exit(1);
}
console.log('protocol 型別與 Go DTO 一致');
