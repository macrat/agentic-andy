import type { Journal } from "./journal.ts";
import type { Op } from "./ops/op.ts";
import {
  type Cond,
  isRef,
  isSecret,
  type OpStep,
  type Scenario,
  type Step,
  type Value,
} from "./scenario.ts";
import type { Secrets } from "./secrets.ts";

export type RunOptions = {
  ops: Record<string, Op>;
  journal: Journal;
  secrets: Secrets;
  workdir: string;
};

type Scope = Record<string, unknown>;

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
      const branch = await holds(step.if, scope, options)
        ? step.then
        : step.else ?? [];
      await runSteps(branch, scope, `${key}.`, options);
    } else {
      const items = await resolve(step.foreach, scope, options);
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
  const args = await resolve(step.args ?? {}, scope, options);
  const output = await op(args as Record<string, unknown>, {
    workdir: options.workdir,
  });
  await options.journal.put(key, output);
  return output;
}

async function holds(cond: Cond, scope: Scope, options: RunOptions) {
  const [a, b] = cond.eq;
  return await resolve(a, scope, options) === await resolve(b, scope, options);
}

async function resolve(
  value: Value,
  scope: Scope,
  options: RunOptions,
): Promise<unknown> {
  if (Array.isArray(value)) {
    return await Promise.all(value.map((v) => resolve(v, scope, options)));
  }
  if (value === null || typeof value !== "object") return value;
  if (isRef(value)) return lookup(scope, value.$ref);
  if (isSecret(value)) return await options.secrets(value.$secret);
  const entries = await Promise.all(
    Object.entries(value).map(async ([k, v]) => [
      k,
      await resolve(v, scope, options),
    ]),
  );
  return Object.fromEntries(entries);
}

function lookup(scope: Scope, path: string): unknown {
  const [head, ...rest] = path.split(".");
  if (!(head in scope)) throw new Error(`未定義の参照です: ${path}`);
  return rest.reduce<unknown>(
    (value, key) => (value as Record<string, unknown> | undefined)?.[key],
    scope[head],
  );
}
