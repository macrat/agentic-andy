import { equal } from "@std/assert";
import type { Expr } from "./scenario.ts";

/** 名前から値を引く表。引数・変数・要素名・ステップの出力が入る。 */
export type Scope = Record<string, unknown>;

/** 演算子の実装。引数は評価済みの値を 1 つ受け取る(配列の演算子は配列)。 */
// deno-lint-ignore no-explicit-any
const operators: Record<string, (arg: any) => unknown> = {
  $eq: ([a, b]) => equal(a, b),
  $ne: ([a, b]) => !equal(a, b),
  $lt: ([a, b]) => comparable(a, b) < comparable(b, a),
  $lte: ([a, b]) => comparable(a, b) <= comparable(b, a),
  $gt: ([a, b]) => comparable(a, b) > comparable(b, a),
  $gte: ([a, b]) => comparable(a, b) >= comparable(b, a),
  $not: (x) => !boolean(x),
  $add: (xs: unknown[]) => xs.reduce<number>((a, x) => a + number(x), 0),
  $concat: (xs: unknown[]) => xs.map(text).join(""),
  $join: ([xs, separator]) => array(xs).join(String(separator)),
  $flatten: (xs: unknown[]) => xs.flatMap(array),
  $at: ([xs, i]) => array(xs)[number(i)] ?? null,
  $urlencode: (x) => encodeURIComponent(String(x)),
  $len: (x) => {
    if (typeof x === "string" || Array.isArray(x)) return x.length;
    throw new Error(`文字列か配列ではありません: ${JSON.stringify(x)}`);
  },
};

/** 必要な分だけ引数を評価する演算子。 */
const lazy: Record<string, (args: Expr[], scope: Scope) => unknown> = {
  $and: (xs, scope) => xs.every((x) => boolean(evaluate(x, scope))),
  $or: (xs, scope) => xs.some((x) => boolean(evaluate(x, scope))),
  $if: ([cond, then, otherwise], scope) =>
    evaluate(boolean(evaluate(cond, scope)) ? then : otherwise, scope),
};

/** 式を評価する。秘密情報 `{ "$secret": 名前 }` は置き換えずにそのまま返す。 */
export function evaluate(expr: Expr, scope: Scope): unknown {
  if (Array.isArray(expr)) return expr.map((e) => evaluate(e, scope));
  if (expr === null || typeof expr !== "object") return expr;
  const [key] = Object.keys(expr);
  if (key === "$ref") return lookup(scope, expr.$ref as string);
  if (key === "$secret") return expr;
  if (key in lazy) return lazy[key](expr[key] as Expr[], scope);
  if (key?.startsWith("$")) return operators[key](evaluate(expr[key], scope));
  return Object.fromEntries(
    Object.entries(expr).map(([k, v]) => [k, evaluate(v, scope)]),
  );
}

/** 値が読む名前。実行せずに分かる。 */
export function refsIn(value: unknown): string[] {
  return collect(value, "$ref").map((path) => path.split(".")[0]);
}

/** 値が使う秘密情報の名前。 */
export function secretsIn(value: unknown): string[] {
  return collect(value, "$secret");
}

function collect(value: unknown, key: string): string[] {
  if (Array.isArray(value)) return value.flatMap((v) => collect(v, key));
  if (value === null || typeof value !== "object") return [];
  if (key in value) return [(value as Record<string, string>)[key]];
  return Object.values(value).flatMap((v) => collect(v, key));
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

/** 文字列はそのまま、それ以外は JSON にする。 */
export function text(value: unknown): string {
  return typeof value === "string" ? value : JSON.stringify(value);
}
