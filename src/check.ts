import type { z } from "zod";
import { blocks, type Procedure, Scenario, type Step } from "./scenario.ts";
import { refsIn } from "./value.ts";

/** JSON をシナリオとして読む。誤りは、LLM が直せるように場所付きの文で返す。 */
export function parse(
  json: unknown,
): { scenario: Scenario; errors: [] } | { errors: string[] } {
  const result = Scenario.safeParse(json);
  if (!result.success) {
    return { errors: explain(result.error.issues, [], json) };
  }
  const errors = check(result.data);
  return errors.length ? { errors } : { scenario: result.data, errors: [] };
}

/**
 * どの形にも合わないときは、書き手が意図したらしい形の誤りだけを挙げる。
 * 型が違う・知らないキーがある・種類を決めるキーがない形を除き、誤りの最も少ないものを選ぶ。
 */
function explain(
  issues: z.core.$ZodIssue[],
  base: PropertyKey[],
  input: unknown,
): string[] {
  return issues.flatMap((issue) => {
    const path = [...base, ...issue.path];
    if (issue.code !== "invalid_union" || issue.errors.length === 0) {
      const at = path
        .map((k) => typeof k === "number" ? `[${k}]` : `.${String(k)}`)
        .join("").replace(/^\./, "");
      return [`${at || "(全体)"}: ${issue.message}`];
    }
    const value = valueAt(input, path);
    const mismatch = (i: z.core.$ZodIssue) => {
      if (i.path.length === 0) {
        return i.code === "invalid_type" || i.code === "unrecognized_keys"
          ? 1
          : 0;
      }
      const missing = valueAt(value, i.path) === undefined;
      return i.code === "invalid_union" && i.errors.length === 0 && missing
        ? 2
        : 0;
    };
    const score = (branch: z.core.$ZodIssue[]) =>
      branch.reduce((sum, i) => sum + mismatch(i), 0);
    const best = issue.errors.reduce((a, b) =>
      (score(b) - score(a) || b.length - a.length) < 0 ? b : a
    );
    return explain(best, path, input);
  });
}

function valueAt(value: unknown, path: PropertyKey[]): unknown {
  return path.reduce<unknown>(
    (v, k) => (v as Record<PropertyKey, unknown> | undefined)?.[k],
    value,
  );
}

/**
 * スキーマでは表せない決まりを確かめ、違反を返す。名前の重複、見えない名前の参照、
 * 宣言していない変数への代入、関数の呼び方の誤り。
 */
export function check(scenario: Scenario): string[] {
  const functions = scenario.functions ?? {};
  return [
    ...checkProcedure(scenario, "", functions),
    ...Object.entries(functions).flatMap(([name, fn]) =>
      checkProcedure(fn, `${name}: `, functions)
    ),
  ];
}

function checkProcedure(
  procedure: Procedure,
  label: string,
  functions: Record<string, Procedure>,
): string[] {
  const errors: string[] = [];
  const declared = new Set<string>();
  const declare = (name: string) => {
    if (declared.has(name)) {
      errors.push(`${label}${name}: 名前が重複しています`);
    }
    declared.add(name);
  };
  const reads = (value: unknown, visible: Set<string>, at: string) => {
    for (const ref of refsIn(value)) {
      if (ref.startsWith("$secret:") || visible.has(ref.split(".")[0])) {
        continue;
      }
      errors.push(`${label}${at}: 見えない名前を参照しています: ${ref}`);
    }
  };
  const vars = Object.keys(procedure.vars ?? {});
  const top = [...Object.keys(procedure.params ?? {}), ...vars];
  top.forEach(declare);

  const walk = (steps: Step[], visible: Set<string>) => {
    for (const step of steps) {
      declare(step.id);
      const { then: _t, else: _e, steps: _s, try: _y, catch: _c, ...own } =
        step as Record<string, unknown>;
      reads(own, visible, step.id);
      if ("set" in step) {
        for (const name of Object.keys(step.set)) {
          if (!vars.includes(name)) {
            errors.push(`${label}${step.id}: 変数ではありません: ${name}`);
          }
        }
      }
      if ("call" in step) {
        const fn = functions[step.call];
        const want = Object.keys(fn?.params ?? {}).sort().join();
        const got = Object.keys(step.args ?? {}).sort().join();
        if (!fn) {
          errors.push(`${label}${step.id}: 未定義の関数です: ${step.call}`);
        } else if (want !== got) {
          errors.push(`${label}${step.id}: 引数は ${want || "なし"} です`);
        }
      }
      blocks(step).forEach((block, i) => {
        const inner = new Set(visible);
        if ("as" in step && step.as && !("try" in step && i === 0)) {
          declare(step.as);
          inner.add(step.as);
        }
        walk(block, inner);
      });
      if ("op" in step || "call" in step) visible.add(step.id);
    }
  };
  const visible = new Set(top);
  walk(procedure.steps, visible);
  if (procedure.output !== undefined) {
    reads(procedure.output, visible, "output");
  }
  return errors;
}
