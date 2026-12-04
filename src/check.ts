import { z } from "zod";
import { refsIn } from "./expr.ts";
import {
  blocks,
  type Procedure,
  Scenario,
  type Step,
  walkSteps,
} from "./scenario.ts";

/** JSON をシナリオとして読む。誤りは、LLM が直せるように場所付きの文で返す。 */
export function parse(
  json: unknown,
): { scenario: Scenario } | { errors: string[] } {
  const result = Scenario.safeParse(json);
  if (!result.success) {
    return { errors: explain(result.error.issues, [], json) };
  }
  const errors = check(result.data);
  return errors.length ? { errors } : { scenario: result.data };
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
      return [`${z.core.toDotPath(path) || "(全体)"}: ${issue.message}`];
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
  const errors = procedures.flatMap(([label, p]) =>
    checkProcedure(p, label, functions)
  );
  const recursive = Object.keys(functions).filter((f) =>
    reaches(functions, f, f)
  );
  if (recursive.length) {
    return [...errors, ...recursive.map((f) => `${f}: 関数は自分を呼べない`)];
  }
  for (const [name, schema] of Object.entries(scenario.params ?? {})) {
    try {
      z.fromJSONSchema(schema as z.core.JSONSchema.JSONSchema);
    } catch (error) {
      errors.push(`params.${name}: JSON Schema として読めない: ${error}`);
    }
  }
  if (scenario.schedule && Object.keys(scenario.params ?? {}).length) {
    errors.push("schedule: 定期起動するシナリオは params を持てない");
  }
  return [...errors, ...checkOrigins(scenario, procedures)];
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
    for (const name of refsIn(value)) {
      if (visible.has(name)) continue;
      error(
        at,
        all.has(name)
          ? `${name} はここから見えない。内側のブロックの値は foreach の output・while の next・関数の output で外へ渡す`
          : `未定義の名前です: ${name}`,
      );
    }
  };
  Object.keys(procedure.params ?? {}).forEach(declare);

  const walk = (steps: Step[], visible: Set<string>) => {
    for (const step of steps) {
      declare(step.id);
      // ブロックと、ブロックの中で評価する式を除けば、残りは外の名前で評価する
      const {
        then: _,
        else: _e,
        steps: _s,
        try: _t,
        while: cond,
        next,
        output,
        ...outer
      } = step as Record<string, unknown>;
      reads(outer, visible, step.id);
      const inner = "as" in step ? new Set(visible).add(step.as) : visible;
      if ("as" in step) declare(step.as);
      reads(cond, inner, step.id);
      if ("call" in step) {
        const fn = functions[step.call];
        if (!fn) error(step.id, `未定義の関数です: ${step.call}`);
        const wrong = fn && checkArgs(fn, step.args ?? {});
        if (wrong) error(step.id, wrong);
      }
      const after = new Set(inner);
      for (const block of blocks(step)) {
        const scope = new Set(inner);
        walk(block, scope);
        scope.forEach((name) => after.add(name));
      }
      reads([next, output], after, step.id);
      if (!("wait" in step || "fail" in step)) visible.add(step.id);
    }
  };
  const visible = new Set(declared);
  walk(procedure.steps, visible);
  reads(procedure.output, visible, "output");
  return errors;
}

/** 渡す引数の名前が、シナリオや関数の params と合わなければ、その誤りを返す。 */
export function checkArgs(
  procedure: Procedure,
  args: Record<string, unknown>,
): string | undefined {
  const want = Object.keys(procedure.params ?? {}).sort().join();
  const got = Object.keys(args).sort().join();
  if (want !== got) return `引数は ${want || "なし"} です`;
}

/** シナリオに渡す引数の値を params の JSON Schema で確かめ、誤りを返す。 */
export function checkParams(
  scenario: Scenario,
  values: Record<string, unknown>,
): string[] {
  const wrong = checkArgs(scenario, values);
  if (wrong) return [wrong];
  return Object.entries(scenario.params ?? {}).flatMap(([name, schema]) => {
    const result = z.fromJSONSchema(schema as z.core.JSONSchema.JSONSchema)
      .safeParse(values[name]);
    return result.success ? [] : explain(result.error.issues, [name], values);
  });
}

/** 関数 from から呼び出しを辿って to に着くか。 */
function reaches(
  functions: Record<string, Procedure>,
  from: string,
  to: string,
  seen = new Set<string>(),
): boolean {
  return walkSteps(functions[from]?.steps ?? []).some((s) =>
    "call" in s &&
    (s.call === to ||
      (!seen.has(s.call) &&
        (seen.add(s.call), reaches(functions, s.call, to, seen))))
  );
}

/** 呼んだ関数の中も含めて、ブラウザ操作があるか。関数は再帰しない前提。 */
function browses(steps: Step[], functions: Record<string, Procedure>): boolean {
  return walkSteps(steps).some((s) =>
    isBrowser(s) ||
    ("call" in s && browses(functions[s.call]?.steps ?? [], functions))
  );
}

const isBrowser = (s: Step) => "op" in s && s.op.startsWith("browser.");

function checkOrigins(
  scenario: Scenario,
  procedures: [string, Procedure][],
): string[] {
  const errors: string[] = [];
  const origins = (scenario.origins ?? []).map((o) => new URL(o).origin);
  const functions = scenario.functions ?? {};
  for (const [label, p] of procedures) {
    for (const step of walkSteps(p.steps)) {
      const error = (message: string) =>
        errors.push(`${label}${step.id}: ${message}`);
      if (isBrowser(step) && !origins.length) {
        error("ブラウザ操作には origins が要る");
      }
      const url = "op" in step && step.op === "browser.open" && step.args.url;
      if (
        typeof url === "string" && origins.length &&
        !origins.includes(new URL(url).origin)
      ) error(`${url} は origins の外です`);
      if (
        "foreach" in step && (step.concurrency ?? 1) > 1 &&
        browses(step.steps, functions)
      ) error("concurrency が 2 以上の foreach の中ではブラウザを使えない");
    }
  }
  return errors;
}
