import { isRef, isSecret, type Step, type Value } from "./scenario.ts";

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

function refsIn(value: Value): string[] {
  if (Array.isArray(value)) return value.flatMap(refsIn);
  if (value === null || typeof value !== "object") return [];
  if (isRef(value)) return [value.$ref];
  if (isSecret(value)) return [`$secret:${value.$secret}`];
  return Object.values(value).flatMap(refsIn);
}
