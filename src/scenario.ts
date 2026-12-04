import { z } from "zod";

z.config(z.locales.ja());

/**
 * シナリオの書式。LLM が書き、実行器が解釈する JSON を定義する。
 * `z.toJSONSchema(Scenario)` が LLM に渡す JSON Schema になる。
 *
 * 値は書き換えない。ステップの出力と要素名を参照で受け渡すので、データの流れは
 * 参照を辿るだけで分かる。
 */

/** ステップ ID・引数・要素の名前。同じシナリオ(関数)の中で重ならない。 */
const name = "[A-Za-z_][A-Za-z0-9_]*";
const Name = z.string().regex(new RegExp(`^${name}$`));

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
    z.record(PlainKey, Expr, plainKeyError),
  ])
).meta({ id: "Expr" });

/** 保管庫の秘密情報の名前。browser.click の fill の値にだけ書ける。 */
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

/**
 * 操作ごとの引数と出力。データの送り先のうち、静的に決められるもの(MCP のサーバーと
 * ツール)は式にできない。ブラウザで開けるのは Scenario.origins の中だけ。
 * effect は、2 回動かすと外に影響が残りうる操作。
 */
export const ops = {
  "file.read": {
    args: {
      path: Expr,
      format: z.enum(["text", "json", "csv"]).optional().describe(
        "省くと text。csv は 1 行目を見出しにした行オブジェクトの配列",
      ),
    },
    output: "ファイルの内容",
  },
  "file.write": {
    args: {
      path: Expr,
      content: Expr.describe("文字列はそのまま、それ以外は JSON にして書く"),
      append: z.boolean().optional(),
    },
    output: "null",
    effect: true,
  },
  "file.list": {
    args: { pattern: Expr.describe("作業フォルダからの glob") },
    output: "一致したパスの配列",
  },
  "file.exists": { args: { path: Expr }, output: "true か false" },
  "pdf.text": { args: { path: Expr }, output: "ページごとの文字列の配列" },
  "browser.open": { args: { url: Expr }, output: "null" },
  "browser.click": {
    args: {
      selector: Expr,
      fill: z.record(z.string(), z.union([Secret, Expr])).optional().describe(
        "クリックの前に入力する、セレクタと値の組。入力と送信を 1 つの操作として記録する",
      ),
    },
    output: "null",
    effect: true,
  },
  "browser.read": {
    args: {
      selector: Expr,
      attribute: z.string().optional().describe("省くとテキストを読む"),
      all: z.boolean().optional(),
    },
    output:
      "all が true なら一致したすべての値の配列、そうでなければ最初の値(なければ null)",
  },
  "browser.download": {
    args: {
      selector: Expr.describe("クリックするとダウンロードが始まる要素"),
      path: Expr,
    },
    output: "保存したパス",
  },
  llm: {
    args: {
      prompt: Expr,
      input: Expr.optional(),
      schema: Json.optional().describe("出力の JSON Schema"),
      model: z.string().optional(),
    },
    output: "schema があればそれに合う値、なければ文字列",
  },
  jev: {
    args: {
      state: Expr.describe("判定する対象"),
      questions: z.record(Name, Question),
    },
    output:
      '{ answers: { キー: boolean なら { probability }、choice なら { choice, probabilities? }、score なら { score, probabilities? }。答えられないと { type: "refusal" } } }',
  },
  mcp: {
    args: {
      server: z.string(),
      tool: z.string(),
      args: z.record(PlainKey, Expr, plainKeyError).optional(),
    },
    output: "ツールの structuredContent。なければ content の配列",
    effect: true,
  },
};

export type OpName = keyof typeof ops;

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
