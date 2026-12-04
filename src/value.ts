import type { Expr } from "./scenario.ts";

/** 名前から値を引く表。引数・変数・要素名・ステップの出力が入る。 */
export type Scope = Record<string, unknown>;

/** 引数が配列の演算子は、その要素を引数に受け取る。 */
const operators: Record<string, (...args: unknown[]) => unknown> = {
  $eq: (a, b) => a === b,
  $ne: (a, b) => a !== b,
  $lt: (a, b) => comparable(a, b) < comparable(b, a),
  $lte: (a, b) => comparable(a, b) <= comparable(b, a),
  $gt: (a, b) => comparable(a, b) > comparable(b, a),
  $gte: (a, b) => comparable(a, b) >= comparable(b, a),
  $and: (...xs) => xs.every(boolean),
  $or: (...xs) => xs.some(boolean),
  $not: (x) => !boolean(x),
  $add: (...xs) => xs.reduce<number>((a, x) => a + number(x), 0),
  $concat: (first, ...rest) => {
    if (Array.isArray(first)) return first.concat(...rest);
    return [first, ...rest]
      .map((x) => typeof x === "string" ? x : JSON.stringify(x))
      .join("");
  },
  $len: (x) => {
    if (typeof x === "string" || Array.isArray(x)) return x.length;
    throw new Error(`文字列か配列ではありません: ${JSON.stringify(x)}`);
  },
};

/** 式を評価する。`$secret` は secrets から引く。書式が許す場所にしか現れない。 */
export function evaluate(
  expr: Expr,
  scope: Scope,
  secrets: Record<string, string> = {},
): unknown {
  const inner = (e: Expr) => evaluate(e, scope, secrets);
  if (Array.isArray(expr)) return expr.map(inner);
  if (expr === null || typeof expr !== "object") return expr;
  const [key] = Object.keys(expr);
  if (key === "$ref") return lookup(scope, expr.$ref as string);
  if (key === "$secret") return secrets[expr.$secret as string];
  if (key?.startsWith("$")) {
    const arg = inner(expr[key]);
    const unary = key === "$not" || key === "$len";
    return operators[key](...(unary ? [arg] : arg as unknown[]));
  }
  return Object.fromEntries(
    Object.entries(expr).map(([k, v]) => [k, inner(v)]),
  );
}

/** 値が読む名前の参照。実行せずに分かる。秘密情報は `$secret:名前` で挙げる。 */
export function refsIn(value: unknown): string[] {
  if (Array.isArray(value)) return value.flatMap(refsIn);
  if (value === null || typeof value !== "object") return [];
  if ("$ref" in value) return [value.$ref as string];
  if ("$secret" in value) return [`$secret:${value.$secret}`];
  return Object.values(value).flatMap(refsIn);
}

export function boolean(value: unknown): boolean {
  if (typeof value === "boolean") return value;
  throw new Error(`true か false ではありません: ${JSON.stringify(value)}`);
}

function number(value: unknown): number {
  if (typeof value === "number") return value;
  throw new Error(`数ではありません: ${JSON.stringify(value)}`);
}

function comparable(value: unknown, other: unknown): number | string {
  if (
    (typeof value === "number" || typeof value === "string") &&
    typeof value === typeof other
  ) return value;
  throw new Error(
    `比べられません: ${JSON.stringify(value)} と ${JSON.stringify(other)}`,
  );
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
