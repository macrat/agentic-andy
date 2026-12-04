import type { Journal } from "./journal.ts";
import type { Op, OpContext } from "./ops/op.ts";
import type { Expr, Procedure, Scenario, Step } from "./scenario.ts";
import type { Secrets } from "./secrets.ts";
import { boolean, evaluate, refsIn, type Scope } from "./value.ts";

export type RunOptions = {
  ops: Record<string, Op>;
  journal: Journal;
  secrets: Secrets;
  context: OpContext;
};

/** シナリオか関数の 1 回の実行。変数はブロックをまたいで共有する。 */
type Frame = {
  vars: Scope;
  functions: Record<string, Procedure>;
  options: RunOptions;
};

/**
 * シナリオを動かし、output を返す。操作の出力と待ちの期限を記録するので、
 * 同じ記録で動かし直すと止まったところから続く。
 */
export async function run(
  scenario: Scenario,
  options: RunOptions,
  params: Scope = {},
): Promise<unknown> {
  return await call(scenario, params, "", scenario.functions ?? {}, options);
}

async function call(
  procedure: Procedure,
  params: Scope,
  prefix: string,
  functions: Record<string, Procedure>,
  options: RunOptions,
): Promise<unknown> {
  const frame = {
    vars: structuredClone(procedure.vars ?? {}),
    functions,
    options,
  };
  const scope = { ...params };
  await runSteps(procedure.steps, scope, prefix, frame);
  return procedure.output === undefined
    ? undefined
    : value(procedure.output, scope, frame);
}

async function runSteps(
  steps: Step[],
  scope: Scope,
  prefix: string,
  frame: Frame,
): Promise<void> {
  for (const step of steps) {
    await runStep(step, scope, prefix + step.id, frame).catch((error) => {
      if (error instanceof StepError) throw error;
      throw new StepError(`${prefix + step.id}: ${error.message}`, error);
    });
  }
}

async function runStep(step: Step, scope: Scope, key: string, frame: Frame) {
  const is = (expr: Expr) => boolean(value(expr, scope, frame));
  const inner = `${key}.`;
  if ("op" in step) {
    scope[step.id] = await once(key, frame, async () => {
      const op = frame.options.ops[step.op];
      if (!op) throw new Error(`未実装の操作です: ${step.op}`);
      const names = new Set(
        refsIn(step.args).filter((r) => r.startsWith("$secret:"))
          .map((r) => r.slice("$secret:".length)),
      );
      const secrets = Object.fromEntries(
        await Promise.all(
          [...names].map(async (n) => [n, await frame.options.secrets(n)]),
        ),
      );
      const args = evaluate(
        step.args as Expr,
        { ...frame.vars, ...scope },
        secrets,
      );
      return await op(args as Scope, frame.options.context).catch((error) => {
        throw new Error(redact(String(error?.message ?? error), secrets));
      });
    });
  } else if ("if" in step) {
    const branch = is(step.if) ? step.then : step.else ?? [];
    await runSteps(branch, { ...scope }, inner, frame);
  } else if ("foreach" in step) {
    const items = value(step.foreach, scope, frame);
    if (!Array.isArray(items)) throw new Error("foreach が配列ではありません");
    let next = 0;
    const worker = async () => {
      while (next < items.length && (!step.while || is(step.while))) {
        const i = next++;
        const child = { ...scope, [step.as]: items[i] };
        await runSteps(step.steps, child, `${key}[${i}].`, frame);
      }
    };
    const workers = Array.from({ length: step.concurrency ?? 1 }, worker);
    await Promise.all(workers);
  } else if ("while" in step) {
    for (let i = 0; is(step.while); i++) {
      await runSteps(step.steps, { ...scope }, `${key}[${i}].`, frame);
    }
  } else if ("set" in step) {
    const values = Object.entries(step.set)
      .map(([name, expr]) => [name, value(expr, scope, frame)] as const);
    for (const [name, v] of values) frame.vars[name] = v;
  } else if ("wait" in step) {
    const until = await once(
      key,
      frame,
      () => Promise.resolve(deadline(step.wait, Temporal.Now.instant())),
    );
    await sleepUntil(until as string);
  } else if ("call" in step) {
    const fn = frame.functions[step.call];
    if (!fn) throw new Error(`未定義の関数です: ${step.call}`);
    const args = value(step.args ?? {}, scope, frame) as Scope;
    scope[step.id] = await call(
      fn,
      args,
      inner,
      frame.functions,
      frame.options,
    );
  } else if ("try" in step) {
    try {
      await runSteps(step.try, { ...scope }, inner, frame);
    } catch (error) {
      const message = error instanceof StepError
        ? error.message
        : String(error);
      const child = step.as ? { ...scope, [step.as]: message } : { ...scope };
      await runSteps(step.catch, child, inner, frame);
    }
  } else {
    throw new Error(String(value(step.fail, scope, frame)));
  }
}

/** 期間を足した時刻。日・月の長さは UTC の暦で数える。 */
export function deadline(duration: string, now: Temporal.Instant): string {
  return now.toZonedDateTimeISO("UTC").add(duration).toInstant().toString();
}

/** setTimeout の上限(約 24.8 日)を超える待ちは区切って待つ。 */
async function sleepUntil(time: string) {
  for (let ms; (ms = Date.parse(time) - Date.now()) > 0;) {
    await new Promise((r) => setTimeout(r, Math.min(ms, 2 ** 31 - 1)));
  }
}

/** 記録にあればその出力を返し、なければ動かして記録する。 */
async function once(
  key: string,
  frame: Frame,
  act: () => Promise<unknown>,
): Promise<unknown> {
  const done = await frame.options.journal.get(key);
  if (done) return done.output;
  const output = await act();
  await frame.options.journal.put(key, output);
  return output;
}

/** 記録に残るエラーメッセージから秘密情報の値を伏せる。 */
function redact(message: string, secrets: Record<string, string>): string {
  return Object.values(secrets).reduce(
    (m, s) => m.replaceAll(s, "***"),
    message,
  );
}

function value(expr: Expr, scope: Scope, frame: Frame): unknown {
  return evaluate(expr, { ...frame.vars, ...scope });
}

/** どのステップで起きたかを先頭に付けたエラー。 */
class StepError extends Error {
  constructor(message: string, cause: unknown) {
    super(message, { cause });
  }
}
