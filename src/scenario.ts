/** LLM が書き、実行器が解釈するシナリオ。JSON で保存する。 */
export type Scenario = {
  name: string;
  steps: Step[];
};

export type Step = OpStep | IfStep | ForeachStep;

/** 操作を 1 つ呼ぶ。出力は以降のステップから `{ "$ref": id }` で参照できる。 */
export type OpStep = {
  id: string;
  op: string;
  args?: Record<string, Value>;
};

export type IfStep = {
  id: string;
  if: Cond;
  then: Step[];
  else?: Step[];
};

/** items の要素ごとに、要素を `as` の名前で参照できるようにして steps を動かす。 */
export type ForeachStep = {
  id: string;
  foreach: Value;
  as: string;
  steps: Step[];
};

export type Cond = { eq: [Value, Value] };

/** 前のステップの出力を `ステップID.プロパティ` の形で参照する。 */
export type Ref = { $ref: string };

/** 保管庫の秘密情報を名前で参照する。値はシナリオにも記録にも書かない。 */
export type Secret = { $secret: string };

export type Value =
  | Ref
  | Secret
  | string
  | number
  | boolean
  | null
  | Value[]
  | { [key: string]: Value };

export const isRef = (value: object): value is Ref =>
  typeof (value as Ref).$ref === "string";

export const isSecret = (value: object): value is Secret =>
  typeof (value as Secret).$secret === "string";
