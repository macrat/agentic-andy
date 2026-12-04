import { z } from "zod";
import { Expr, Json, Name, type Secret } from "./expr.ts";
import { type OpName, ops } from "./ops/mod.ts";

/**
 * シナリオの書式。LLM が書き、実行器が解釈する JSON を定義する。
 * `z.toJSONSchema(Scenario)` が LLM に渡す JSON Schema になる。
 */

// playwright は読み込み時に zod の言語を英語に戻すので、操作を読み込んだ後に設定する
z.config(z.locales.ja());

const Id = Name.describe("ステップ ID。実行の記録とエラーの報告に使う");

export const OpStep: z.ZodType<OpStep> = z.discriminatedUnion(
  "op",
  Object.entries(ops).map(([op, { args, output }]) =>
    z.strictObject({ id: Id, op: z.literal(op), args: z.strictObject(args) })
      .describe(`出力: ${output}`)
  ) as unknown as [z.ZodObject, ...z.ZodObject[]],
  { error: `op は ${Object.keys(ops).join(", ")} のどれか` },
).describe("操作を呼ぶ") as never;

export type OpStep = {
  id: string;
  op: OpName;
  args: { [key: string]: Expr | { [key: string]: Expr | Secret } };
};

export type Step =
  | OpStep
  | { id: string; if: Expr; then: Step[]; else?: Step[]; output?: Expr }
  | {
    id: string;
    foreach: Expr;
    as: string;
    concurrency?: number;
    steps: Step[];
    output?: Expr;
  }
  | {
    id: string;
    while: Expr;
    state: Expr;
    as: string;
    steps: Step[];
    next: Expr;
  }
  | { id: string; wait: string }
  | { id: string; call: string; args?: Record<string, Expr> }
  | { id: string; try: Step[]; output?: Expr }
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
      output: Expr.optional().describe(
        "動いた枝の最後に評価する値。動かなかった枝の名前は $if・$and・$or で避ける",
      ),
    }).describe("出力: output の値"),
    z.strictObject({
      id: Id,
      foreach: Expr.describe("配列"),
      as: Name.describe("steps と output の中で要素を指す名前"),
      concurrency: z.int().min(1).optional().describe(
        "同時に動かす回数。省くと 1。2 以上ならブラウザ操作は使えない",
      ),
      steps: Steps,
      output: Expr.optional().describe("各回の最後に評価する値"),
    }).describe("出力: 各回の output の配列"),
    z.strictObject({
      id: Id,
      while: Expr.describe("各回の前に評価し、false なら終える"),
      state: Expr.describe("状態の初期値"),
      as: Name.describe("while・steps・next の中で状態を指す名前"),
      steps: Steps,
      next: Expr.describe("各回の最後に評価し、次の状態にする"),
    }).describe("出力: 最後の状態"),
    z.strictObject({
      id: Id,
      wait: z.iso.duration().describe("待つ長さ。ISO 8601 の期間(例: P3D)"),
    }).describe("出力なし"),
    z.strictObject({
      id: Id,
      call: Name.describe("functions の名前"),
      args: z.record(Name, Expr).optional(),
    }).describe("出力: 関数の output"),
    z.strictObject({
      id: Id,
      try: Steps,
      output: Expr.optional().describe("成功したときに最後に評価する値"),
    }).describe(
      "出力: 成功なら { ok: true, value: output の値 }、失敗なら { ok: false, error: メッセージ }",
    ),
    z.strictObject({
      id: Id,
      fail: Expr.describe("エラーメッセージ"),
    }).describe("実行をエラーで止める"),
  ])
).meta({ id: "Step" });

/**
 * シナリオと関数に共通する形。名前が見えるのは、引数と、同じか外側のブロックで前にある
 * ステップの出力と、囲んでいる foreach・while の as。
 */
const procedure = {
  params: z.record(Name, Json).optional().describe(
    "引数の名前と JSON Schema",
  ),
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
  origins: z.array(z.url()).optional().describe(
    "ブラウザで開けるオリジン(例: https://example.com)。ブラウザ操作を使うなら必須",
  ),
  ...procedure,
  functions: z.record(Name, Procedure).optional().describe(
    "関数。外の名前は見えず、引数で受け取る。再帰はできない",
  ),
});
export type Scenario = z.infer<typeof Scenario>;

/** ステップの中のブロック。 */
export function blocks(step: Step): Step[][] {
  if ("if" in step) return [step.then, step.else ?? []];
  if ("try" in step) return [step.try];
  if ("steps" in step) return [step.steps];
  return [];
}

/** ブロックの中も含めたすべてのステップ。 */
export function walkSteps(steps: Step[]): Step[] {
  return steps.flatMap((s) => [s, ...blocks(s).flatMap(walkSteps)]);
}
