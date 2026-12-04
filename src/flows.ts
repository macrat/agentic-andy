import { blocks, type OpStep, type Scenario, type Step } from "./scenario.ts";
import { refsIn, secretsIn } from "./value.ts";

/**
 * 承認画面に出す、どの操作がどこへ、どこから来たデータを渡すかの一覧。
 * 出どころは参照・関数・foreach・while・try を辿った推移的なもので、条件分岐や
 * 繰り返しの条件の出どころも含める。
 */
export type Flow = { step: string; to: string; from: string[] };

type Env = Map<string, Set<string>>;

export function flows(scenario: Scenario): Flow[] {
  const found = new Map<
    string,
    { step: string; to: string; from: Set<string> }
  >();

  const walk = (
    steps: Step[],
    env: Env,
    context: Set<string>,
    prefix: string,
  ) => {
    const from = (value: unknown, e = env) => {
      const sources = new Set(context);
      for (const name of refsIn(value)) {
        e.get(name)?.forEach((s) => sources.add(s));
      }
      for (const name of secretsIn(value)) sources.add(`secret:${name}`);
      return sources;
    };
    for (const step of steps) {
      const id = prefix + step.id;
      if ("op" in step) {
        const sources = from(step.args);
        const to = destination(step);
        const flow = found.get(id + to) ??
          found.set(id + to, { step: id, to, from: new Set() }).get(id + to)!;
        sources.forEach((s) => flow.from.add(s));
        env.set(step.id, sources.add(`${step.op}:${id}`));
      } else if ("if" in step) {
        const c = from(step.if);
        const e = new Map(env);
        for (const block of blocks(step)) {
          const branch = new Map(env);
          walk(block, branch, c, prefix);
          branch.forEach((sources, name) => e.set(name, sources));
        }
        env.set(step.id, from(step.output, e).union(c));
      } else if ("foreach" in step) {
        const items = from(step.foreach);
        const e = new Map(env).set(step.as, items);
        walk(step.steps, e, items, prefix);
        env.set(step.id, from(step.output, e).union(items));
      } else if ("while" in step) {
        // 状態の出どころが増えなくなるまで繰り返す
        let state = from(step.state);
        for (let size = -1; size !== state.size;) {
          size = state.size;
          const e = new Map(env).set(step.as, state);
          const c = from(step.while, e).union(state);
          walk(step.steps, e, c, prefix);
          state = from(step.next, e).union(c);
        }
        env.set(step.id, state);
      } else if ("call" in step) {
        const fn = scenario.functions?.[step.call];
        if (!fn) continue;
        const e: Env = new Map(
          Object.entries(step.args ?? {}).map(([k, v]) => [k, from(v)]),
        );
        walk(fn.steps, e, context, `${id}.`);
        env.set(step.id, from(fn.output, e));
      } else if ("try" in step) {
        const e = new Map(env);
        walk(step.try, e, context, prefix);
        // エラーメッセージには try の中で読んだどの値も入りうる
        env.set(step.id, from([step.try, step.output], e));
      }
    }
  };

  const env: Env = new Map(
    Object.keys(scenario.params ?? {}).map((p) => [p, new Set([`param:${p}`])]),
  );
  walk(scenario.steps, env, new Set(), "");
  return [...found.values()].map((f) => ({ ...f, from: [...f.from].sort() }));
}

/** 操作の送り先。静的に決まる部分を添える。 */
function destination({ op, args }: OpStep): string {
  if (op === "mcp") return `mcp:${args.server}/${args.tool}`;
  if (op === "browser.open" && typeof args.url === "string") {
    return `browser.open:${args.url}`;
  }
  return op;
}
