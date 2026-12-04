import { isRef, isSecret, type Value } from "./scenario.ts";
import type { Secrets } from "./secrets.ts";

/** ステップの出力を ID で引く表。foreach の中では要素の名前も加わる。 */
export type Scope = Record<string, unknown>;

/** 参照と秘密情報を実際の値に置き換える。 */
export async function resolve(
  value: Value,
  scope: Scope,
  secrets: Secrets,
): Promise<unknown> {
  if (Array.isArray(value)) {
    return await Promise.all(value.map((v) => resolve(v, scope, secrets)));
  }
  if (value === null || typeof value !== "object") return value;
  if (isRef(value)) return lookup(scope, value.$ref);
  if (isSecret(value)) return await secrets(value.$secret);
  const entries = await Promise.all(
    Object.entries(value).map(async ([k, v]) => [
      k,
      await resolve(v, scope, secrets),
    ]),
  );
  return Object.fromEntries(entries);
}

/** 値が読む参照と秘密情報。実行せずに分かる。 */
export function refsIn(value: Value): string[] {
  if (Array.isArray(value)) return value.flatMap(refsIn);
  if (value === null || typeof value !== "object") return [];
  if (isRef(value)) return [value.$ref];
  if (isSecret(value)) return [`$secret:${value.$secret}`];
  return Object.values(value).flatMap(refsIn);
}

function lookup(scope: Scope, path: string): unknown {
  const [head, ...rest] = path.split(".");
  if (!Object.hasOwn(scope, head)) {
    throw new Error(`未定義の参照です: ${path}`);
  }
  return rest.reduce<unknown>(
    (value, key) => (value as Record<string, unknown> | undefined)?.[key],
    scope[head],
  );
}
