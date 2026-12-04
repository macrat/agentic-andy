import { blocks, type Scenario, type Step } from "./scenario.ts";
import { refsIn } from "./value.ts";

/** 承認画面に出す、どの操作にどの参照のデータを渡すかの一覧。 */
export type Flow = { step: string; op: string; reads: string[] };

export function flows(scenario: Scenario): Flow[] {
  const procedures = [scenario, ...Object.values(scenario.functions ?? {})];
  return procedures.flatMap((p) => flowsIn(p.steps));
}

function flowsIn(steps: Step[]): Flow[] {
  return steps.flatMap((step) =>
    "op" in step
      ? [{ step: step.id, op: step.op, reads: refsIn(step.args) }]
      : blocks(step).flatMap(flowsIn)
  );
}
