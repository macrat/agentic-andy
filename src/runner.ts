import type { Journal } from "./journal.ts";
import type { Op } from "./ops/op.ts";
import type { Cond, OpStep, Scenario, Step } from "./scenario.ts";
import type { Secrets } from "./secrets.ts";
import { resolve, type Scope } from "./value.ts";

export type RunOptions = {
  ops: Record<string, Op>;
  journal: Journal;
  secrets: Secrets;
  workdir: string;
};

export async function run(scenario: Scenario, options: RunOptions) {
  await runSteps(scenario.steps, {}, "", options);
}

async function runSteps(
  steps: Step[],
  scope: Scope,
  prefix: string,
  options: RunOptions,
): Promise<void> {
  for (const step of steps) {
    const key = prefix + step.id;
    if ("op" in step) {
      scope[step.id] = await runOp(step, scope, key, options);
    } else if ("if" in step) {
      const branch = await holds(step.if, scope, options.secrets)
        ? step.then
        : step.else ?? [];
      await runSteps(branch, scope, `${key}.`, options);
    } else {
      const items = await resolve(step.foreach, scope, options.secrets);
      if (!Array.isArray(items)) throw new Error(`${key}: 配列ではありません`);
      for (const [i, item] of items.entries()) {
        const child = { ...scope, [step.as]: item };
        await runSteps(step.steps, child, `${key}[${i}].`, options);
      }
    }
  }
}

async function runOp(
  step: OpStep,
  scope: Scope,
  key: string,
  options: RunOptions,
): Promise<unknown> {
  const done = await options.journal.get(key);
  if (done) return done.output;
  const op = options.ops[step.op];
  if (!op) throw new Error(`${key}: 未知の操作です: ${step.op}`);
  const args = await resolve(step.args ?? {}, scope, options.secrets);
  const output = await op(args as Record<string, unknown>, {
    workdir: options.workdir,
  });
  await options.journal.put(key, output);
  return output;
}

async function holds(cond: Cond, scope: Scope, secrets: Secrets) {
  const [a, b] = cond.eq;
  return await resolve(a, scope, secrets) === await resolve(b, scope, secrets);
}
