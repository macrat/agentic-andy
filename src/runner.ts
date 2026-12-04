import { encodeHex } from "@std/encoding/hex";
import type { Journal } from "./journal.ts";
import type { Op } from "./ops/op.ts";
import type { Expr, Procedure, Scenario, Step } from "./scenario.ts";
import type { Secrets } from "./secrets.ts";
import { boolean, evaluate, type Scope } from "./value.ts";

export type RunOptions = {
  ops: Record<string, Op>;
  journal: Journal;
  secrets: Secrets;
  workdir: string;
};

type Context = {
  functions: Record<string, Procedure>;
  options: RunOptions;
};

/**
 * シナリオを動かし、output を返す。操作の出力・待ちの期限・try の結果を記録するので、
 * 同じ記録で動かし直すと止まったところから続く。記録のキーには foreach の要素と
 * 操作の引数が入るので、シナリオや入力が変わったところは記録を使わずに動かし直す。
 */
export async function run(
  scenario: Scenario,
  options: RunOptions,
  params: Scope = {},
): Promise<unknown> {
  const context = { functions: scenario.functions ?? {}, options };
  return await call(scenario, params, "", context);
}

async function call(
  procedure: Procedure,
  params: Scope,
  prefix: string,
  context: Context,
): Promise<unknown> {
  const scope = { ...params };
  await runSteps(procedure.steps, scope, prefix, context);
  const output = procedure.output;
  if (output === undefined) return null;
  return await at(`${prefix}output`, () => evaluate(output, scope));
}

async function runSteps(
  steps: Step[],
  scope: Scope,
  prefix: string,
  context: Context,
): Promise<void> {
  for (const step of steps) {
    const key = prefix + step.id;
    const output = await at(key, () => runStep(step, scope, key, context));
    if (output !== undefined) scope[step.id] = output;
  }
}

/** ステップを動かし、出力を返す。出力のないステップは undefined を返す。 */
async function runStep(
  step: Step,
  scope: Scope,
  key: string,
  context: Context,
): Promise<unknown> {
  const value = (expr: Expr, s = scope) => evaluate(expr, s);
  const { journal, secrets } = context.options;
  if ("op" in step) {
    const recordKey = `${key}:${await digest(
      JSON.stringify(value(step.args)),
    )}`;
    return await once(journal, recordKey, async () => {
      const op = context.options.ops[step.op];
      if (!op) throw new Error(`未実装の操作です: ${step.op}`);
      const args = value(await withSecrets(step.args, secrets)) as Scope;
      return await op(args, { workdir: context.options.workdir });
    });
  }
  if ("if" in step) {
    const branch = boolean(value(step.if)) ? step.then : step.else ?? [];
    const inner = { ...scope };
    await runSteps(branch, inner, `${key}.`, context);
    return step.output === undefined ? null : value(step.output, inner);
  } else if ("foreach" in step) {
    const items = value(step.foreach);
    if (!Array.isArray(items)) throw new Error("foreach が配列ではありません");
    const keys = await itemKeys(key, items);
    const outputs: unknown[] = [];
    let next = 0;
    let failed = false;
    const worker = async () => {
      while (next < items.length && !failed) {
        const i = next++;
        const inner = { ...scope, [step.as]: items[i] };
        try {
          await runSteps(step.steps, inner, keys[i], context);
          outputs[i] = step.output === undefined
            ? null
            : value(step.output, inner);
        } catch (error) {
          failed = true;
          throw error;
        }
      }
    };
    const workers = Array.from({ length: step.concurrency ?? 1 }, worker);
    const rejected = (await Promise.allSettled(workers))
      .find((r) => r.status === "rejected");
    if (rejected) throw rejected.reason;
    return outputs;
  } else if ("while" in step) {
    let state = value(step.state);
    for (let i = 0;; i++) {
      const inner = { ...scope, [step.as]: state };
      if (!boolean(value(step.while, inner))) return state;
      await runSteps(step.steps, inner, `${key}[${i}].`, context);
      state = value(step.next, inner);
    }
  } else if ("wait" in step) {
    const until = await once(
      journal,
      key,
      () => Promise.resolve(deadline(step.wait, Temporal.Now.instant())),
    );
    await sleepUntil(until as string);
  } else if ("call" in step) {
    const fn = context.functions[step.call];
    if (!fn) throw new Error(`未定義の関数です: ${step.call}`);
    return await call(fn, value(step.args ?? {}) as Scope, `${key}.`, context);
  } else if ("try" in step) {
    return await once(journal, key, async () => {
      const inner = { ...scope };
      try {
        await runSteps(step.try, inner, `${key}.`, context);
      } catch (error) {
        return { ok: false, error: (error as Error).message };
      }
      const output = step.output === undefined
        ? null
        : value(step.output, inner);
      return { ok: true, value: output };
    });
  } else {
    throw new Error(String(value(step.fail)));
  }
}

/** 引数の中の `{ "$secret": 名前 }` を保管庫の値に置き換える。 */
async function withSecrets(value: Expr, secrets: Secrets): Promise<Expr> {
  if (Array.isArray(value)) {
    return await Promise.all(value.map((v) => withSecrets(v, secrets)));
  }
  if (value === null || typeof value !== "object") return value;
  if ("$secret" in value) return await secrets(value.$secret as string);
  const entries = await Promise.all(
    Object.entries(value).map(async (
      [k, v],
    ) => [k, await withSecrets(v, secrets)]),
  );
  return Object.fromEntries(entries);
}

/** foreach の各回の記録のキー。添字ではなく要素の中身で決める。 */
async function itemKeys(key: string, items: unknown[]): Promise<string[]> {
  const seen = new Map<string, number>();
  const hashes = await Promise.all(
    items.map((item) => digest(JSON.stringify(item) ?? "null")),
  );
  return hashes.map((h) => {
    const n = (seen.get(h) ?? 0) + 1;
    seen.set(h, n);
    return `${key}[${h}${n > 1 ? `#${n}` : ""}].`;
  });
}

async function digest(text: string): Promise<string> {
  const bytes = new TextEncoder().encode(text);
  const sum = await crypto.subtle.digest("SHA-256", bytes);
  return encodeHex(new Uint8Array(sum)).slice(0, 16);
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

/**
 * 記録にあればその出力を返し、なければ動かして記録する。記録は JSON なので、
 * 初回も JSON を通した値を返し、再開時と同じ値にする。
 */
async function once(
  journal: Journal,
  key: string,
  act: () => Promise<unknown>,
): Promise<unknown> {
  const done = await journal.get(key);
  if (done) return done.output;
  const output = JSON.parse(JSON.stringify((await act()) ?? null));
  await journal.put(key, output);
  return output;
}

/** エラーに、どのステップで起きたかを付ける。 */
async function at<T>(key: string, act: () => T | Promise<T>): Promise<T> {
  try {
    return await act();
  } catch (error) {
    if (error instanceof StepError) throw error;
    throw new StepError(`${key}: ${(error as Error).message}`, error);
  }
}

class StepError extends Error {
  constructor(message: string, cause: unknown) {
    super(message, { cause });
  }
}
