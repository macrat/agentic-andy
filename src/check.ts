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
 * 関数の呼び方の誤りと再帰、ブラウザで開けるオリジン、並列の中のブラウザ操作。
 */
export function check(scenario: Scenario): string[] {
  const functions = scenario.functions ?? {};
  const procedures: [string, Procedure][] = [
    ["", scenario],
    ...Object.entries(functions).map((
      [n, f],
    ): [string, Procedure] => [`${n}: `, f]),
  ];
  return [
    ...procedures.flatMap(([label, p]) => checkProcedure(p, label, functions)),
    ...checkRecursion(functions),
    ...checkOrigins(scenario, procedures),
  ];
}

function checkProcedure(
  procedure: Procedure,
  label: string,
  functions: Record<string, Procedure>,
): string[] {
  const errors: string[] = [];
  const error = (at: string, message: string) =>
    errors.push(`${label}${at}: ${message}`);
  const all = new Set(walkSteps(procedure.steps).map((s) => s.id));
  const declared = new Set<string>();
  const declare = (name: string) => {
    if (declared.has(name)) error(name, "名前が重複しています");
    declared.add(name);
  };
  const reads = (value: unknown, visible: Set<string>, at: string) => {
    for (const ref of refsIn(value)) {
      const head = ref.split(".")[0];
      if (ref.startsWith("$secret:") || visible.has(head)) continue;
      error(
        at,
        all.has(head)
          ? `${head} はここから見えない。内側のブロックの値は foreach の output・while の next・関数の output で外へ渡す`
          : `未定義の名前です: ${head}`,
      );
    }
  };
  Object.keys(procedure.params ?? {}).forEach(declare);

  const walk = (steps: Step[], visible: Set<string>) => {
    for (const step of steps) {
      declare(step.id);
      const inner = new Set(visible);
      if ("foreach" in step || "while" in step) {
        declare(step.as);
        inner.add(step.as);
      }
      if ("op" in step) reads(step.args, visible, step.id);
      if ("if" in step) reads(step.if, visible, step.id);
      if ("foreach" in step) reads(step.foreach, visible, step.id);
      if ("while" in step) {
        reads(step.state, visible, step.id);
        reads(step.while, inner, step.id);
      }
      if ("fail" in step) reads(step.fail, visible, step.id);
      if ("call" in step) {
        reads(step.args ?? {}, visible, step.id);
        const fn = functions[step.call];
        const want = Object.keys(fn?.params ?? {}).sort().join();
        const got = Object.keys(step.args ?? {}).sort().join();
        if (!fn) error(step.id, `未定義の関数です: ${step.call}`);
        else if (want !== got) error(step.id, `引数は ${want || "なし"} です`);
      }
      const after = new Set(inner);
      for (const block of blocks(step)) {
        const scope = new Set(inner);
        walk(block, scope);
        scope.forEach((name) => after.add(name));
      }
      if ("next" in step) reads(step.next, after, step.id);
      if ("output" in step) reads(step.output, after, step.id);
      if (!("wait" in step || "fail" in step)) visible.add(step.id);
    }
  };
  const visible = new Set(declared);
  walk(procedure.steps, visible);
  reads(procedure.output, visible, "output");
  return errors;
}

function checkRecursion(functions: Record<string, Procedure>): string[] {
  const calls = (name: string) =>
    walkSteps(functions[name]?.steps ?? []).flatMap((s) =>
      "call" in s ? [s.call] : []
    );
  const reaches = (
    from: string,
    to: string,
    seen = new Set<string>(),
  ): boolean =>
    calls(from).some((c) =>
      c === to || (!seen.has(c) && (seen.add(c), reaches(c, to, seen)))
    );
  return Object.keys(functions).filter((name) => reaches(name, name))
    .map((name) => `${name}: 関数は自分を呼べない`);
}

function checkOrigins(
  scenario: Scenario,
  procedures: [string, Procedure][],
): string[] {
  const errors: string[] = [];
  const origins = (scenario.origins ?? []).map((o) => new URL(o).origin);
  const functions = scenario.functions ?? {};
  const browses = (steps: Step[]): boolean =>
    walkSteps(steps).some((s) =>
      ("op" in s && s.op.startsWith("browser.")) ||
      ("call" in s && browses(functions[s.call]?.steps ?? []))
    );
  for (const [label, p] of procedures) {
    for (const step of walkSteps(p.steps)) {
      if ("op" in step && step.op.startsWith("browser.") && !origins.length) {
        errors.push(`${label}${step.id}: ブラウザ操作には origins が要る`);
      }
      const url = "op" in step && step.op === "browser.open" && step.args.url;
      if (
        typeof url === "string" && origins.length &&
        !origins.includes(new URL(url).origin)
      ) {
        errors.push(`${label}${step.id}: ${url} は origins の外です`);
      }
      if (
        "foreach" in step && (step.concurrency ?? 1) > 1 && browses(step.steps)
      ) {
        errors.push(
          `${label}${step.id}: concurrency が 2 以上の foreach の中ではブラウザを使えない`,
        );
      }
    }
  }
  return errors;
}

/** ブロックの中も含めたすべてのステップ。 */
export function walkSteps(steps: Step[]): Step[] {
  return steps.flatMap((s) => [s, ...blocks(s).flatMap(walkSteps)]);
}
