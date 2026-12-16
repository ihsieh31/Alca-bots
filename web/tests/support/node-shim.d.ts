// 測試只用到少數 Node API；離線快取沒有 @types/node，這裡放最小的 ambient 宣告供 typecheck 使用。
declare const process: { env: Record<string, string | undefined> };

interface Buffer extends Uint8Array {
  toString(encoding?: string): string;
}

declare module 'node:fs/promises' {
  export function readFile(path: string): Promise<Buffer>;
  export function readFile(path: string, encoding: 'utf8'): Promise<string>;
  export function stat(path: string): Promise<{ isFile(): boolean; size: number }>;
}

declare module 'node:path' {
  export function extname(path: string): string;
  export function join(...paths: string[]): string;
  export function normalize(path: string): string;
}

declare module 'node:url' {
  export function fileURLToPath(url: string | URL): string;
}
