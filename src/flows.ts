import type { Expr, Procedure, Scenario, Step } from "./scenario.ts";
import { blocks } from "./scenario.ts";
import { refsIn } from "./value.ts";

/**
 * 承認画面に出す、どの操作がどこへ、どこから来たデータを渡すかの一覧。
 * 出どころは参照・関数・foreach・while・try を辿った推移的なもので、条件分岐や
 * 繰り返しの条件の出どころも含める。
 */
export type Flow = { step: string; to: string; from: string[] };

type Env = Map<string, Set<string>>;

export function flows(scenario: Scenario): Flow[] {
  const found = new Map<string, Set<string>>();
  const env: Env = new Map(
    Object.keys(scenario.params ?? {}).map((p) => [p, new Set([`param:${p}`])]),
  );
  walk(scenario.steps, env, new Set(), "", scenario, found);
  return [...found].map(([key, from]) => {
    const [step, to] = JSON.parse(key);
    return { step, to, from: [...from].sort() };
  });
}

function walk(
  steps: Step[],
  env: Env,
  context: Set<string>,
  prefix: string,
  scenario: Scenario,
  found: Map<string, Set<string>>,
): void {
  const from = (expr: Expr | undefined, e = env) =>
    union(
      context,
      ...refsIn(expr).map((ref) =>
        ref.startsWith("$secret:")
          ? new Set([`secret:${ref.slice(8)}`])
          : e.get(ref.split(".")[0]) ?? new Set<string>()
      ),
    );
  const inner = (block: Step[], e: Env, c: Set<string>) =>
    walk(block, e, c, prefix, scenario, found);

  for (const step of steps) {
    const id = prefix + step.id;
    if ("op" in step) {
      const sources = from(step.args);
      const key = JSON.stringify([id, destination(step)]);
      found.set(key, union(found.get(key) ?? new Set(), sources));
      env.set(step.id, union(sources, new Set([`${step.op}:${id}`])));
    } else if ("if" in step) {
      const c = from(step.if);
      const e = new Map(env);
      for (const block of blocks(step)) {
        const branch = new Map(env);
        inner(block, branch, c);
        branch.forEach((sources, name) => e.set(name, sources));
      }
      env.set(step.id, union(c, from(step.output, e)));
    } else if ("foreach" in step) {
      const items = from(step.foreach);
      const e = new Map(env).set(step.as, items);
      inner(step.steps, e, items);
      env.set(step.id, union(items, from(step.output, e)));
    } else if ("while" in step) {
      let state = from(step.state);
      for (let size = -1; size !== state.size;) {
        size = state.size;
        const e = new Map(env).set(step.as, state);
        const c = union(state, from(step.while, e));
        inner(step.steps, e, c);
        state = union(c, from(step.next, e));
      }
      env.set(step.id, state);
    } else if ("call" in step) {
      const fn: Procedure | undefined = scenario.functions?.[step.call];
      if (!fn) continue;
      const e: Env = new Map(
        Object.entries(step.args ?? {}).map(([k, v]) => [k, from(v)]),
      );
      walk(fn.steps, e, context, `${id}.`, scenario, found);
      env.set(step.id, union(context, from(fn.output, e)));
    } else if ("try" in step) {
      const e = new Map(env);
      inner(step.try, e, context);
      // エラーメッセージには try の中で読んだどの値も入りうる
      const error = from(step.try as unknown as Expr, e);
      env.set(step.id, union(error, from(step.output, e)));
    }
  }
}

/** 操作の送り先。静的に決まる部分を添える。 */
function destination(step: Step & { op: string }): string {
  const { args } = step as { args: Record<string, unknown> };
  if (step.op === "mcp") return `mcp:${args.server}/${args.tool}`;
  if (step.op === "browser.open" && typeof args.url === "string") {
    return `browser.open:${args.url}`;
  }
  return step.op;
}

function union(...sets: Set<string>[]): Set<string> {
  return new Set(sets.flatMap((s) => [...s]));
}
