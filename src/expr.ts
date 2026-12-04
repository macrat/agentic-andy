import { equal } from "@std/assert";
import { z } from "zod";

/**
 * シナリオの中で値を表す式。リテラルの JSON か、`$` で始まるキー 1 つのオブジェクト(参照・演算)。
 * 評価は副作用がなく決定的なので、再開時に評価し直しても同じ値になる。
 * 値は書き換えず、ステップの出力と要素名を参照で受け渡すので、データの流れは参照を辿るだけで分かる。
 */

/** ステップ ID・引数・要素の名前。同じシナリオ(関数)の中で重ならない。 */
const name = "[A-Za-z_][A-Za-z0-9_]*";
export const Name = z.string().regex(new RegExp(`^${name}$`));

const PlainKey = z.string().regex(/^[^$]/);
const plainKeyError = {
  error:
    "`$` で始まるキーは演算子だけ。JSON Schema の $ref・$defs も使えないので展開して書く。$secret は browser.click の fill の値にだけ書ける",
};

/** そのまま使う値。`$` で始まるキーを持たない JSON。 */
export type Json =
  | string
  | number
  | boolean
  | null
  | Json[]
  | { [key: string]: Json };

export const Json: z.ZodType<Json> = z.lazy(() =>
  z.union([
    z.string(),
    z.number(),
    z.boolean(),
    z.null(),
    z.array(Json),
    z.record(PlainKey, Json, plainKeyError),
  ])
).meta({ id: "Json" });

export type Expr =
  | string
  | number
  | boolean
  | null
  | Expr[]
  | { [key: string]: Expr };

const operator = (key: string, arg: z.ZodType<Expr>, description: string) =>
  z.strictObject({ [key]: arg }).describe(description);

const tuple = (n: number) => z.array(Expr).length(n);

export const Expr: z.ZodType<Expr> = z.lazy(() =>
  z.union([
    z.string(),
    z.number(),
    z.boolean(),
    z.null(),
    z.array(Expr),
    operator(
      "$ref",
      z.string().regex(new RegExp(`^${name}(\\.[^.$]+)*$`)),
      "名前の値。`名前.プロパティ.0` のように中を辿る。ないプロパティはエラー",
    ),
    operator(
      "$eq",
      tuple(2),
      "[a, b] が等しい(配列やオブジェクトは中身で比べる)",
    ),
    operator("$ne", tuple(2), "[a, b] が等しくない"),
    operator("$lt", tuple(2), "[a, b] で a < b。数どうしか文字列どうし"),
    operator("$lte", tuple(2), "[a, b] で a <= b"),
    operator("$gt", tuple(2), "[a, b] で a > b"),
    operator("$gte", tuple(2), "[a, b] で a >= b"),
    operator(
      "$and",
      z.array(Expr),
      "すべて true。false が出たら残りは評価しない",
    ),
    operator(
      "$or",
      z.array(Expr),
      "どれかが true。true が出たら残りは評価しない",
    ),
    operator("$not", Expr, "true と false を逆にする"),
    operator(
      "$if",
      tuple(3),
      "[条件, true のときの値, false のときの値]。選ばなかった方は評価しない",
    ),
    operator("$add", z.array(Expr), "数の和"),
    operator(
      "$concat",
      z.array(Expr),
      "文字列をつなぐ。文字列以外は JSON にする",
    ),
    operator("$join", tuple(2), "[文字列の配列, 区切り] をつないだ文字列"),
    operator("$flatten", z.array(Expr), "配列をつないで 1 つの配列にする"),
    operator("$len", Expr, "文字列か配列の長さ"),
    operator("$at", tuple(2), "[配列, 添字] の要素。範囲外は null"),
    operator("$urlencode", Expr, "URL の部品として文字列をエスケープする"),
    ExprObject,
  ])
).meta({ id: "Expr" });

/** キーが演算子でない、値が式のオブジェクト。 */
export const ExprObject: z.ZodType<Record<string, Expr>> = z.record(
  PlainKey,
  Expr,
  plainKeyError,
);

/** 保管庫の秘密情報の名前。 */
export const Secret = z.strictObject({ $secret: z.string() });
export type Secret = z.infer<typeof Secret>;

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
