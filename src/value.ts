import { equal } from "@std/assert";
import type { Expr } from "./scenario.ts";

/** 名前から値を引く表。引数・変数・要素名・ステップの出力が入る。 */
export type Scope = Record<string, unknown>;

/** 引数が配列の演算子は、その要素を引数に受け取る。 */
const operators: Record<string, (...args: unknown[]) => unknown> = {
  $eq: (a, b) => equal(a, b),
  $ne: (a, b) => !equal(a, b),
  $lt: (a, b) => comparable(a, b) < comparable(b, a),
  $lte: (a, b) => comparable(a, b) <= comparable(b, a),
  $gt: (a, b) => comparable(a, b) > comparable(b, a),
  $gte: (a, b) => comparable(a, b) >= comparable(b, a),
  $not: (x) => !boolean(x),
  $add: (...xs) => xs.reduce<number>((a, x) => a + number(x), 0),
  $concat: (...xs) =>
    xs.map((x) => typeof x === "string" ? x : JSON.stringify(x)).join(""),
  $join: (xs, separator) => array(xs).join(String(separator)),
  $flatten: (...xs) => xs.flatMap(array),
  $at: (xs, i) => array(xs)[number(i)] ?? null,
  $urlencode: (x) => encodeURIComponent(String(x)),
  $len: (x) => {
    if (typeof x === "string" || Array.isArray(x)) return x.length;
    throw new Error(`文字列か配列ではありません: ${JSON.stringify(x)}`);
  },
};

export function evaluate(expr: Expr, scope: Scope): unknown {
  if (Array.isArray(expr)) return expr.map((e) => evaluate(e, scope));
  if (expr === null || typeof expr !== "object") return expr;
  const [key] = Object.keys(expr);
  if (key === "$ref") return lookup(scope, expr.$ref as string);
  if (key === "$secret") return expr;
  if (key === "$and") {
    return (expr.$and as Expr[]).every((e) => boolean(evaluate(e, scope)));
  }
  if (key === "$or") {
    return (expr.$or as Expr[]).some((e) => boolean(evaluate(e, scope)));
  }
  if (key === "$if") {
    const [cond, then, otherwise] = expr.$if as Expr[];
    return evaluate(boolean(evaluate(cond, scope)) ? then : otherwise, scope);
  }
  if (key?.startsWith("$")) {
    const arg = evaluate(expr[key], scope);
    const unary = ["$not", "$len", "$urlencode"].includes(key);
    return operators[key](...(unary ? [arg] : arg as unknown[]));
  }
  return Object.fromEntries(
    Object.entries(expr).map(([k, v]) => [k, evaluate(v, scope)]),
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

function array(value: unknown): unknown[] {
  if (Array.isArray(value)) return value;
  throw new Error(`配列ではありません: ${JSON.stringify(value)}`);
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
  return rest.reduce<unknown>((value, key, i) => {
    if (
      value === null || typeof value !== "object" || !Object.hasOwn(value, key)
    ) {
      const at = [head, ...rest.slice(0, i)].join(".");
      throw new Error(`${at} に ${key} がありません: ${path}`);
    }
    return (value as Record<string, unknown>)[key];
  }, scope[head]);
}
