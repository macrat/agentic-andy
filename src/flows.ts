import type { Step } from "./scenario.ts";
import { refsIn } from "./value.ts";

/** 承認画面に出す、どの操作にどの参照のデータを渡すかの一覧。 */
export type Flow = { step: string; op: string; reads: string[] };

export function flows(steps: Step[]): Flow[] {
  return steps.flatMap((step) => {
    if ("op" in step) {
      return [{ step: step.id, op: step.op, reads: refsIn(step.args ?? {}) }];
    }
    if ("if" in step) return [...flows(step.then), ...flows(step.else ?? [])];
    return flows(step.steps);
  });
}
