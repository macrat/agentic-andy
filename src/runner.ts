import { encodeHex } from "@std/encoding/hex";
import type { Journal } from "./journal.ts";
import type { Op, OpContext, SecretInput } from "./ops/op.ts";
import {
  type Expr,
  type OpName,
  ops,
  type Procedure,
  type Scenario,
  type Step,
} from "./scenario.ts";
import type { Secrets } from "./secrets.ts";
import { boolean, evaluate, type Scope } from "./value.ts";

export type RunOptions = {
  ops: Partial<Record<OpName, Op>>;
  journal: Journal;
  secrets: Secrets;
  context: OpContext;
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
  return await at(`${prefix}output`, () => result(procedure.output, scope));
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
  const { journal, secrets } = context.options;
  if ("op" in step) {
    const args = evaluate(step.args, scope);
    const hash = await digest(JSON.stringify(args));
    return await once(journal, `${key}:${hash}`, async () => {
      const op = context.options.ops[step.op];
      if (!op) throw new Error(`未実装の操作です: ${step.op}`);
      const revealed: string[] = [];
      const resolved = withSecrets(step.args, args, async (origin, name) => {
        const value = await secrets(origin, name);
        revealed.push(value);
        return value;
      }) as Scope;
      return await op(resolved, context.options.context).catch((error) => {
        throw new Error(redact(String(error?.message ?? error), revealed));
      });
    }, "effect" in ops[step.op]);
  }
  if ("if" in step) {
    const branch = boolean(evaluate(step.if, scope)) ? step.then : step.else;
    const inner = { ...scope };
    await runSteps(branch ?? [], inner, `${key}.`, context);
    return result(step.output, inner);
  }
  if ("foreach" in step) return await forEach(step, scope, key, context);
  if ("while" in step) {
    let state = evaluate(step.state, scope);
    for (let i = 0;; i++) {
      const inner = { ...scope, [step.as]: state };
      if (!boolean(evaluate(step.while, inner))) return state;
      await runSteps(step.steps, inner, `${key}[${i}].`, context);
      state = evaluate(step.next, inner);
    }
  }
  if ("wait" in step) {
    const now = Temporal.Now.instant();
    await sleepUntil(
      String(await once(journal, key, () => deadline(step.wait, now))),
    );
    return undefined;
  }
  if ("call" in step) {
    const fn = context.functions[step.call];
    if (!fn) throw new Error(`未定義の関数です: ${step.call}`);
    const args = evaluate(step.args ?? {}, scope) as Scope;
    return await call(fn, args, `${key}.`, context);
  }
  if ("try" in step) {
    return await once(journal, key, async () => {
      const inner = { ...scope };
      try {
        await runSteps(step.try, inner, `${key}.`, context);
      } catch (error) {
        return { ok: false, error: (error as Error).message };
      }
      return { ok: true, value: result(step.output, inner) };
    });
  }
  throw new Error(String(evaluate(step.fail, scope)));
}

/** 各回を concurrency 個まで同時に動かす。失敗したら新しい回は始めない。 */
async function forEach(
  step: Extract<Step, { foreach: unknown }>,
  scope: Scope,
  key: string,
  context: Context,
): Promise<unknown[]> {
  const items = evaluate(step.foreach, scope);
  if (!Array.isArray(items)) throw new Error("foreach が配列ではありません");
  const keys = await itemKeys(key, items);
  const outputs: unknown[] = [];
  let next = 0;
  const worker = async () => {
    while (next < items.length) {
      const i = next++;
      const inner = { ...scope, [step.as]: items[i] };
      try {
        await runSteps(step.steps, inner, keys[i], context);
      } catch (error) {
        next = items.length;
        throw error;
      }
      outputs[i] = result(step.output, inner);
    }
  };
  const workers = Array.from({ length: step.concurrency ?? 1 }, worker);
  const rejected = (await Promise.allSettled(workers))
    .find((r) => r.status === "rejected");
  if (rejected) throw rejected.reason;
  return outputs;
}

function result(expr: Expr | undefined, scope: Scope): unknown {
  return expr === undefined ? null : evaluate(expr, scope);
}

/** 記録に残るエラーメッセージから、操作が引いた秘密情報の値を伏せる。 */
function redact(message: string, revealed: string[]): string {
  return revealed.reduce((m, value) => m.replaceAll(value, "***"), message);
}

/**
 * 評価済みの引数のうち、シナリオに `{ "$secret": 名前 }` と書いた場所だけを SecretInput に
 * 置き換える。データの中に紛れた `$secret` は置き換えない。
 */
function withSecrets(
  written: unknown,
  value: unknown,
  secrets: Secrets,
): unknown {
  if (written === null || typeof written !== "object") return value;
  if ("$secret" in written) {
    const name = String(written.$secret);
    return ((origin) => secrets(origin, name)) satisfies SecretInput;
  }
  const keys = Object.keys(written);
  if (keys[0]?.startsWith("$")) return value;
  const entries = keys.map((k) => [
    k,
    withSecrets(
      (written as Record<string, unknown>)[k],
      (value as Record<string, unknown>)[k],
      secrets,
    ),
  ]);
  return Array.isArray(written)
    ? entries.map(([, v]) => v)
    : Object.fromEntries(entries);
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
 * 初回も JSON を通した値を返し、再開時と同じ値にする。effect なら開始も記録し、
 * 動いたあと記録する前に止まったときは、二重に動かさずに止める。
 */
async function once(
  journal: Journal,
  key: string,
  act: () => unknown,
  effect = false,
): Promise<unknown> {
  const done = await journal.get(key);
  if (done) return done.output;
  const started = `${key}!`;
  if (effect) {
    if ((await journal.get(started))?.output === true) {
      throw new Error(
        `前回は動いたかどうか分からないまま止まりました: ${key}（動いていなければ記録に ${started} を false として足すと動かし直す）`,
      );
    }
    await journal.put(started, true);
  }
  let output;
  try {
    output = JSON.parse(JSON.stringify((await act()) ?? null));
  } catch (error) {
    // エラーで終わったなら止まったわけではないので、次は動かし直してよい
    if (effect) await journal.put(started, false);
    throw error;
  }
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
