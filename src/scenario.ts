import { z } from "zod";

z.config(z.locales.ja());

/**
 * シナリオの書式。LLM が書き、実行器が解釈する JSON を定義する。
 * `z.toJSONSchema(Scenario)` が LLM に渡す JSON Schema になる。
 */

/** ステップ ID・引数・変数・要素の名前。同じシナリオ(関数)の中で重ならない。 */
const Name = z.string().regex(/^[A-Za-z_][A-Za-z0-9_]*$/);

const PlainKey = z.string().regex(/^[^$]/);
const plainKeyError = {
  error:
    "`$` で始まるキーは演算子だけ。$secret は browser.fill の value にだけ書ける",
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

/**
 * 実行時に評価する値。リテラルの JSON か、`$` で始まるキー 1 つのオブジェクト(参照・演算)。
 * 評価は副作用がなく決定的なので、再開時に評価し直しても同じ値になる。
 */
export type Expr =
  | string
  | number
  | boolean
  | null
  | Expr[]
  | { [key: string]: Expr };

const operator = (key: string, arg: z.ZodType<Expr>, description: string) =>
  z.strictObject({ [key]: arg }).describe(description);

const pair = (description: string) =>
  z.tuple([Expr, Expr]).describe(description);

export const Expr: z.ZodType<Expr> = z.lazy(() =>
  z.union([
    z.string(),
    z.number(),
    z.boolean(),
    z.null(),
    z.array(Expr),
    operator(
      "$ref",
      z.string().regex(/^[A-Za-z_][A-Za-z0-9_]*(\.[^.]+)*$/),
      "名前の値。`名前.プロパティ.0` のように中を辿れる。名前は引数・変数・要素名と、前にある op・call ステップの ID",
    ),
    operator("$eq", pair("a === b"), "等しい"),
    operator("$ne", pair("a !== b"), "等しくない"),
    operator("$lt", pair("a < b"), "数どうし・文字列どうしの比較"),
    operator("$lte", pair("a <= b"), "数どうし・文字列どうしの比較"),
    operator("$gt", pair("a > b"), "数どうし・文字列どうしの比較"),
    operator("$gte", pair("a >= b"), "数どうし・文字列どうしの比較"),
    operator("$and", z.array(Expr), "すべて true"),
    operator("$or", z.array(Expr), "どれかが true"),
    operator("$not", Expr, "true と false を逆にする"),
    operator("$add", z.array(Expr), "数の和"),
    operator(
      "$concat",
      z.array(Expr),
      "最初が配列なら配列をつなぐ。そうでなければ文字列としてつなぐ(文字列以外は JSON にする)",
    ),
    operator("$len", Expr, "文字列か配列の長さ"),
    z.record(PlainKey, Expr, plainKeyError),
  ])
).meta({ id: "Expr" });

/** 保管庫の秘密情報の名前。browser.fill の value にだけ書ける。 */
export const Secret = z.strictObject({ $secret: z.string() });
export type Secret = z.infer<typeof Secret>;

const Question = z.discriminatedUnion("type", [
  z.strictObject({
    type: z.literal("boolean"),
    instructions: z.string(),
    criteria: z.strictObject({
      true: z.string().optional(),
      false: z.string().optional(),
    }).optional(),
  }),
  z.strictObject({
    type: z.literal("choice"),
    instructions: z.string(),
    criteria: z.record(z.string(), z.string()),
  }),
  z.strictObject({
    type: z.literal("score"),
    instructions: z.string(),
    criteria: z.array(z.string()).min(2).max(10),
  }),
]);

/** 操作ごとの引数。データの送り先(MCP のサーバーとツール)は式にできない。 */
export const opArgs = {
  "file.read": { path: Expr },
  "file.write": {
    path: Expr,
    content: Expr.describe("文字列はそのまま、それ以外は JSON にして書く"),
    append: z.boolean().optional(),
  },
  "file.list": { pattern: Expr.describe("作業フォルダからの glob") },
  "file.exists": { path: Expr },
  "pdf.text": { path: Expr },
  "browser.open": { url: Expr },
  "browser.click": { selector: Expr },
  "browser.fill": { selector: Expr, value: z.union([Secret, Expr]) },
  "browser.read": {
    selector: Expr,
    attribute: z.string().optional().describe("省くとテキストを読む"),
    all: z.boolean().optional().describe("true なら一致したすべてを配列で返す"),
  },
  "browser.download": {
    selector: Expr.describe("クリックするとダウンロードが始まる要素"),
    path: Expr,
  },
  llm: {
    prompt: Expr,
    input: Expr.optional(),
    schema: Json.optional().describe(
      "出力の JSON Schema。省くと文字列を返す",
    ),
    model: z.string().optional(),
  },
  jev: {
    state: Expr.describe("判定する対象"),
    questions: z.record(Name, Question).describe(
      "出力の answers に同じキーで答えが入る",
    ),
  },
  mcp: {
    server: z.string(),
    tool: z.string(),
    args: z.record(PlainKey, Expr, plainKeyError).optional(),
  },
};

export type OpName = keyof typeof opArgs;

const Id = Name.describe("ステップ ID。実行の記録とエラーの報告に使う");

export const OpStep: z.ZodType<OpStep> = z.discriminatedUnion(
  "op",
  Object.entries(opArgs).map(([op, args]) =>
    z.strictObject({ id: Id, op: z.literal(op), args: z.strictObject(args) })
  ) as unknown as [z.ZodObject, ...z.ZodObject[]],
  { error: `op は ${Object.keys(opArgs).join(", ")} のどれか` },
).describe("操作を呼ぶ。出力は以降のステップから ID で参照できる") as never;

export type OpStep = {
  id: string;
  op: OpName;
  args: Record<string, Expr | Secret>;
};

export type Step =
  | OpStep
  | { id: string; if: Expr; then: Step[]; else?: Step[] }
  | {
    id: string;
    foreach: Expr;
    as: string;
    while?: Expr;
    concurrency?: number;
    steps: Step[];
  }
  | { id: string; while: Expr; steps: Step[] }
  | { id: string; set: Record<string, Expr> }
  | { id: string; wait: string }
  | { id: string; call: string; args?: Record<string, Expr> }
  | { id: string; try: Step[]; as?: string; catch: Step[] }
  | { id: string; fail: Expr };

const Steps: z.ZodType<Step[]> = z.lazy(() =>
  z.array(Step).meta({ id: "Steps" })
);

export const Step: z.ZodType<Step> = z.lazy(() =>
  z.union([
    OpStep,
    z.strictObject({
      id: Id,
      if: Expr.describe("true か false"),
      then: Steps,
      else: Steps.optional(),
    }),
    z.strictObject({
      id: Id,
      foreach: Expr.describe("配列"),
      as: Name.describe("steps の中で要素を指す名前"),
      while: Expr.optional().describe(
        "各回の前に評価し、false なら残りの要素を飛ばして終える",
      ),
      concurrency: z.int().min(1).optional().describe(
        "同時に動かす回数。省くと 1",
      ),
      steps: Steps,
    }),
    z.strictObject({
      id: Id,
      while: Expr.describe("各回の前に評価し、false なら終える"),
      steps: Steps,
    }),
    z.strictObject({
      id: Id,
      set: z.record(Name, Expr).describe("変数に値を入れる"),
    }),
    z.strictObject({
      id: Id,
      wait: z.iso.duration().describe("待つ長さ。ISO 8601 の期間(例: P3D)"),
    }),
    z.strictObject({
      id: Id,
      call: Name.describe("functions の名前"),
      args: z.record(Name, Expr).optional(),
    }).describe("関数を呼ぶ。関数の output が出力になる"),
    z.strictObject({
      id: Id,
      try: Steps,
      as: Name.optional().describe("catch の中でエラーメッセージを指す名前"),
      catch: Steps.describe("try でエラーが起きたら動かす"),
    }),
    z.strictObject({
      id: Id,
      fail: Expr.describe("エラーメッセージ"),
    }).describe("実行をエラーで止める"),
  ])
).meta({ id: "Step" });

/**
 * シナリオと関数に共通する形。名前が見えるのは、引数・変数と、同じか外側のブロックで前にある
 * op・call ステップの出力。内側のブロックの結果を外で使うには変数に入れる。
 */
const procedure = {
  params: z.record(Name, Json).optional().describe(
    "引数の名前と JSON Schema",
  ),
  vars: z.record(Name, Json).optional().describe("変数の名前と初期値"),
  steps: Steps,
  output: Expr.optional().describe("最後に評価して返す値"),
};

export const Procedure = z.strictObject(procedure);
export type Procedure = z.infer<typeof Procedure>;

export const Scenario = z.strictObject({
  name: z.string().regex(/^[a-z0-9][a-z0-9-]*$/).describe(
    "小文字・数字・ハイフン",
  ),
  schedule: z.string().optional().describe(
    "起動する日時。cron 式(UTC)",
  ),
  ...procedure,
  functions: z.record(Name, Procedure).optional().describe(
    "関数。外の名前は見えず、引数で受け取る",
  ),
});
export type Scenario = z.infer<typeof Scenario>;

/** ステップの中のブロック。 */
export function blocks(step: Step): Step[][] {
  if ("if" in step) return [step.then, step.else ?? []];
  if ("try" in step) return [step.try, step.catch];
  if ("steps" in step) return [step.steps];
  return [];
}
