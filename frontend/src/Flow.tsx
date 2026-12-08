// シナリオをフロー図で示し、その場で編集する。入れ子のステップ(分岐・繰り返し)は折りたためる。
import { useState } from "preact/hooks";
import { errorText, type Scenario, type Step } from "./api";
import { perLabel } from "./labels";

type Marks = { errors: Record<string, string[]>; stopped?: string; stoppedReason?: string };

type Props = {
  scenario: Scenario;
  marks?: Marks;
  // onChange がなければ表示だけ。
  onChange?: (s: Scenario) => void;
};

const blockKeys = ["then", "else", "do"] as const;
const blockLabel: Record<string, string> = { then: "当てはまるとき", else: "当てはまらないとき", do: "繰り返すステップ" };

export function kindOf(s: Step): string {
  if (s.set) return "set";
  if (s.if !== undefined) return "if";
  if (s.for !== undefined) return "for";
  if (s.while !== undefined) return "while";
  if (s.break) return "break";
  if (s.call) return "call";
  if (s.op) return "op";
  if (s.return !== undefined) return "return";
  if (s.fail !== undefined) return "fail";
  return "?";
}

const kindIcon: Record<string, string> = {
  set: "symbol-variable", if: "git-compare", for: "sync", while: "sync", break: "debug-step-out", call: "symbol-method",
  op: "zap", return: "reply", fail: "error", "?": "question",
};

function summary(s: Step): string {
  switch (kindOf(s)) {
    case "set": return Object.entries(s.set!).map(([k, v]) => `$${k} = ${v}`).join("、");
    case "if": return `もし ${s.if}`;
    case "for": return `$${s.for} を ${s.in} の各要素にして繰り返す`;
    case "while": return `${s.while} の間繰り返す`;
    case "break": return "繰り返しを抜ける";
    case "call": return `関数 ${s.call}` + (s.as ? ` → $${s.as}` : "");
    case "op": {
      const args = [...Object.entries(s.args ?? {}).map(([k, v]) => `${k}: ${JSON.stringify(v)}`),
        ...Object.entries(s.with ?? {}).map(([k, v]) => `${k}: ${v}`)];
      return `${s.op}(${args.join(", ")})` + (s.as ? ` → $${s.as}` : "");
    }
    case "return": return `返す ${s.return}`;
    case "fail": return `失敗として止める ${s.fail}`;
  }
  return JSON.stringify(s);
}

type Path = (string | number)[];

function setAt<T>(root: T, path: Path, value: unknown): T {
  if (path.length === 0) return value as T;
  const [k, ...rest] = path;
  const copy: Record<string | number, unknown> = Array.isArray(root) ? [...root] as unknown as Record<number, unknown> : { ...(root as object) };
  copy[k] = setAt(copy[k], rest, value);
  return copy as T;
}

function allIds(s: Scenario): Set<string> {
  const ids = new Set<string>();
  const walk = (steps: Step[] | undefined) => steps?.forEach((st) => { ids.add(st.id); blockKeys.forEach((k) => walk(st[k])); });
  walk(s.steps);
  Object.values(s.functions ?? {}).forEach((f) => walk(f.steps));
  return ids;
}

function newId(s: Scenario): string {
  const ids = allIds(s);
  for (let i = 1; ; i++) if (!ids.has(`step${i}`)) return `step${i}`;
}

export function Flow({ scenario, marks, onChange }: Props) {
  const edit = onChange ? (path: Path, value: unknown) => onChange(setAt(scenario, path, value)) : undefined;
  const fns = Object.entries(scenario.functions ?? {});
  return (
    <div class="flow">
      <div class="flow-terminal"><i class="codicon codicon-play" /> 開始</div>
      <Block steps={scenario.steps} path={["steps"]} scenario={scenario} marks={marks} edit={edit} />
      <div class="flow-terminal">
        <i class="codicon codicon-debug-stop" /> 終了
        {edit ? (
          <label class="flow-output">出力 <input value={scenario.output ?? ""} placeholder="式(例: $results)"
            onChange={(e) => edit(["output"], (e.target as HTMLInputElement).value || undefined)} /></label>
        ) : scenario.output && <code class="flow-output">出力 {scenario.output}</code>}
      </div>
      {fns.map(([name, f]) => (
        <details class="flow-function" open key={name}>
          <summary><i class="codicon codicon-symbol-method" /> 関数 {name}({(f.params ?? []).map((p) => "$" + p).join(", ")})</summary>
          <Block steps={f.steps} path={["functions", name, "steps"]} scenario={scenario} marks={marks} edit={edit} />
        </details>
      ))}
      {scenario.mcp && Object.keys(scenario.mcp).length > 0 && (
        <details class="flow-function">
          <summary><i class="codicon codicon-plug" /> MCP サーバー</summary>
          <pre>{JSON.stringify(scenario.mcp, null, 2)}</pre>
        </details>
      )}
    </div>
  );
}

type BlockProps = { steps?: Step[]; path: Path; scenario: Scenario; marks?: Marks; edit?: (p: Path, v: unknown) => void };

function Block({ steps = [], path, scenario, marks, edit }: BlockProps) {
  const append = () => edit!(path, [...steps, { id: newId(scenario), set: {} }]);
  // ステップは id で見分ける(消したり並べ替えたりしても、ほかのステップの開いた編集や畳んだ状態を保つ)。
  // id が重なったもの(エラー)だけは位置で見分ける。
  const seen = new Set<string>();
  const keyOf = (st: Step, i: number) => {
    const k = seen.has(st.id) ? `${st.id}\u0000${i}` : st.id;
    seen.add(st.id);
    return k;
  };
  return (
    <div class="flow-block">
      {steps.map((st, i) => (
        <Node key={keyOf(st, i)} step={st} index={i} steps={steps} path={path} scenario={scenario} marks={marks} edit={edit} />
      ))}
      {edit && (
        <button class="flow-add" title="ステップを足す" onClick={append}>
          <i class="codicon codicon-add" />{steps.length === 0 ? " ステップを足す" : ""}
        </button>
      )}
    </div>
  );
}

type NodeProps = { step: Step; index: number; steps: Step[]; path: Path; scenario: Scenario; marks?: Marks; edit?: (p: Path, v: unknown) => void };

function Node({ step, index, steps, path, scenario, marks, edit }: NodeProps) {
  const [open, setOpen] = useState(true);
  const [editing, setEditing] = useState(false);
  const kind = kindOf(step);
  const errors = marks?.errors[step.id] ?? [];
  const stopped = marks?.stopped === step.id;
  const children = blockKeys.filter((k) => step[k] !== undefined || (k === "do" && (kind === "for" || kind === "while")) || (kind === "if" && k !== "do"));
  const move = (d: number) => {
    const next = [...steps];
    const [s] = next.splice(index, 1);
    next.splice(index + d, 0, s);
    edit!(path, next);
  };
  const remove = () => edit!(path, steps.filter((_, i) => i !== index));
  return (
    <div class={`flow-node kind-${kind}${errors.length ? " has-error" : ""}${stopped ? " stopped" : ""}`} data-step={step.id}>
      <div class="flow-card">
        <div class="flow-head" onClick={() => edit && setEditing(!editing)}>
          {children.length > 0 && (
            <i class={`codicon codicon-chevron-${open ? "down" : "right"} flow-toggle`}
              onClick={(e) => { e.stopPropagation(); setOpen(!open); }} />
          )}
          <i class={`codicon codicon-${kindIcon[kind]}`} />
          <span class="flow-id">{step.id}</span>
          <span class="flow-summary">{summary(step)}</span>
          {step.limit && <span class="badge">{perLabel[step.limit.per] ?? step.limit.per}に {step.limit.max} 回まで</span>}
          {edit && (
            <span class="flow-tools" onClick={(e) => e.stopPropagation()}>
              <button title="上へ" disabled={index === 0} onClick={() => move(-1)}><i class="codicon codicon-arrow-up" /></button>
              <button title="下へ" disabled={index === steps.length - 1} onClick={() => move(1)}><i class="codicon codicon-arrow-down" /></button>
              <button title="削除" onClick={remove}><i class="codicon codicon-trash" /></button>
            </span>
          )}
        </div>
        {step.note && <div class="flow-note">{step.note}</div>}
        {stopped && <div class="flow-stop"><i class="codicon codicon-debug-pause" /> ここで止まりました{marks?.stoppedReason ? `: ${marks.stoppedReason}` : ""}</div>}
        {errors.map((e, i) => <div class="flow-error" key={i}><i class="codicon codicon-error" /> {e}</div>)}
        {editing && edit && <StepEditor step={step} onSave={(s) => { edit([...path, index], s); setEditing(false); }} onCancel={() => setEditing(false)} />}
      </div>
      {open && children.map((k) => (
        <div class="flow-branch" key={k}>
          <div class="flow-branch-label">{blockLabel[k]}</div>
          <Block steps={step[k]} path={[...path, index, k]} scenario={scenario} marks={marks} edit={edit} />
        </div>
      ))}
    </div>
  );
}

// StepEditor は 1 つのステップの中身(入れ子のステップを除く)を JSON で直す。
function StepEditor({ step, onSave, onCancel }: { step: Step; onSave: (s: Step) => void; onCancel: () => void }) {
  const own = { ...step };
  blockKeys.forEach((k) => delete own[k]);
  const [text, setText] = useState(JSON.stringify(own, null, 2));
  const [error, setError] = useState<string>();
  const save = () => {
    try {
      const v = JSON.parse(text) as Step;
      if (typeof v !== "object" || !v || Array.isArray(v)) throw new Error("ステップはオブジェクトで書いてください");
      const next: Step = { ...v };
      blockKeys.forEach((k) => { if (step[k] !== undefined && next[k] === undefined) next[k] = step[k]; });
      onSave(next);
    } catch (e) {
      setError(errorText(e));
    }
  };
  return (
    <div class="step-editor">
      <textarea value={text} spellcheck={false} rows={Math.min(16, text.split("\n").length + 1)}
        onInput={(e) => setText((e.target as HTMLTextAreaElement).value)}
        onKeyDown={(e) => { if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) save(); if (e.key === "Escape") onCancel(); }} />
      {error && <div class="flow-error">{error}</div>}
      <div class="row">
        <button class="primary" onClick={save}>適用</button>
        <button onClick={onCancel}>キャンセル</button>
      </div>
    </div>
  );
}

// errorMarks は静的チェックのエラーをステップごとにまとめる。
export function errorMarks(problems?: { step?: string; message: string }[]): { byStep: Record<string, string[]>; general: string[] } {
  const byStep: Record<string, string[]> = {};
  const general: string[] = [];
  for (const p of problems ?? []) {
    if (p.step) (byStep[p.step] ??= []).push(p.message);
    else general.push(p.message);
  }
  return { byStep, general };
}
