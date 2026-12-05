import { VscodeButton } from "@vscode-elements/react-elements";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { api, type Flow, pretty, type Revision, type Task } from "./api.ts";
import { JsonEditor } from "./JsonEditor.tsx";
import { useRun, when } from "./queries.ts";
import { Failure, Icon, RunResult, TriggerLabel } from "./ui.tsx";

const families: Record<string, string> = {
  browser: "ブラウザ",
  file: "ファイル",
  llm: "LLM",
  jev: "Jev",
  mcp: "MCP",
  pdf: "PDF",
};
/** 操作の名前(browser.open など)を、人が読む種類の名前にする。 */
const family = (op: string) => families[op.split(".")[0]] ?? op;

/** 送り先(`操作:URL` か `操作`)。 */
function Destination({ to }: { to: string }) {
  const [op, target] = to.split(/:(.*)/);
  return (
    <>
      {family(op)} <code>{target || op}</code>
    </>
  );
}

/**
 * 渡すデータの出どころ(`param:引数`・`secret:名前`・`watch:フォルダ`・`file:パス`・`操作:ステップ`)。
 * 引数・秘密情報・見張るフォルダは名前で、操作で得たものは操作の種類ごとにまとめて出す。
 */
function sources(from: string[]) {
  const named: string[] = [];
  const families = new Set<string>();
  for (const s of from) {
    const [kind, name] = s.split(/:(.*)/);
    if (kind === "param") named.push(`引数 ${name}`);
    else if (kind === "secret") named.push(`秘密情報 ${name}`);
    else if (kind === "watch") named.push(`フォルダ ${name} に置かれたファイル`);
    else if (kind === "file") {
      named.push(name === "*" ? "作業フォルダのファイル" : `作業フォルダのファイル ${name}`);
    }
    else families.add(family(kind));
  }
  if (families.size) named.push(`${[...families].join("・")}で得た内容`);
  return named.join("、") || "決まった値だけ";
}

const key = (f: Flow) => JSON.stringify([f.to, f.from]);

/**
 * 版が何を読み、どこへ何を渡すか。承認の根拠として、人が読む言葉で出す。
 * base(今の版)を渡すと、そこから変わったところに印を付ける。
 */
export function Facts(
  { revision, base, next }: {
    revision: Revision;
    base?: Revision;
    next?: string;
  },
) {
  const { trigger, scenario, flows } = revision;
  const before = useMemo(() => new Set(base?.flows.map(key)), [base]);
  const changed = (a: unknown, b: unknown) =>
    base && pretty(a) !== pretty(b) && <span className="changed">変更</span>;
  const secrets = [
    ...new Set(
      flows.flatMap((f) => f.from.filter((s) => s.startsWith("secret:"))),
    ),
  ];
  const params = Object.keys(scenario.params ?? {});
  // ボタンは既定では試しでも押さない。読むための印を付けたものだけを見せる
  const clicks = flows.filter((f) => f.to.startsWith("browser.click"));
  const pressed = clicks.filter((f) => f.trial).map((f) => f.step);
  return (
    <>
      <dl className="facts">
        <dt>起動 {changed(trigger, base?.trigger)}</dt>
        <dd>
          <TriggerLabel trigger={trigger} />
          {next && ` · 次回 ${when(next)}`}
        </dd>
        <dt>アクセスするサイト {changed(scenario.origins, base?.scenario.origins)}</dt>
        <dd>
          {scenario.origins?.length
            ? scenario.origins.map((o) => <code key={o}>{o}</code>)
            : "ありません"}
        </dd>
        <dt>使う秘密情報</dt>
        <dd>
          {secrets.length
            ? secrets.map((s) => <code key={s}>{s.slice(7)}</code>)
            : "ありません"}
        </dd>
        {clicks.length > 0 && (
          <>
            <dt>試しに動かすときも押すボタン</dt>
            <dd>
              {pressed.length
                ? pressed.map((s) => <code key={s}>{s}</code>)
                : "ありません"}
              <span className="description">
                {" "}ほかのボタンは押さずに記録だけします
              </span>
            </dd>
          </>
        )}
        {params.length > 0 && (
          <>
            <dt>引数</dt>
            <dd>{params.map((p) => <code key={p}>{p}</code>)}</dd>
          </>
        )}
      </dl>
      <h3>外へ渡すデータ</h3>
      {flows.length
        ? (
          <table className="grid">
            <thead>
              <tr>
                <th>渡す先</th>
                <th>渡すデータ</th>
              </tr>
            </thead>
            <tbody>
              {flows.map((f) => (
                <tr key={f.path + f.to}>
                  <td>
                    {base && !before.has(key(f)) && (
                      <span className="changed">新しい</span>
                    )}
                    <Destination to={f.to} />
                  </td>
                  <td>{sources(f.from)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )
        : <p className="empty">外へデータを渡す操作はありません。</p>}
      <details className="scenario">
        <summary>シナリオの中身</summary>
        <div className="scenario-editor">
          <JsonEditor path={`${revision.version}.json`} value={pretty(scenario)} />
        </div>
      </details>
    </>
  );
}

/** 試しに動かした実行の今の状態と、止まった理由。画面を開き直しても、その版を試した結果として残る。 */
function TrialResult({ id }: { id: string }) {
  const run = useRun(id).data;
  return run ? <p><RunResult run={run} /></p> : null;
}

/** 承認を待つ下書きと、承認するかやめるかのボタン。承認では見せた版を送り、見せた後に変わっていれば断られる。 */
export function Approval({ task }: { task: Task & { draft: Revision } }) {
  const client = useQueryClient();
  const done = () => client.invalidateQueries({ queryKey: ["tasks"] });
  const approve = useMutation({
    mutationFn: () =>
      api(`/tasks/${task.name}/approve`, "POST", {
        version: task.draft.version,
      }),
    onSuccess: done,
  });
  const discard = useMutation({
    mutationFn: () => api(`/tasks/${task.name}/draft`, "DELETE"),
    onSuccess: done,
  });
  // 承認の前に、送信や保存を止めて動かし、結果を見てから決められるようにする
  const trial = useMutation({
    mutationFn: () =>
      api<{ id: string }>(`/tasks/${task.name}/runs`, "POST", { trial: true }),
    onSuccess: () =>
      client.invalidateQueries({ queryKey: ["tasks", task.name], exact: true }),
  });
  const trialRun = trial.data?.id ?? task.draft.trial?.id;
  const pending = approve.isPending || discard.isPending;
  return (
    <section className="approval" aria-label={`${task.name} の承認`}>
      <h2>
        <Icon name="shield" />
        {task.current ? "変更の承認を待っています" : "承認を待っています"}
      </h2>
      <Facts revision={task.draft} base={task.current} />
      <div className="buttons">
        <VscodeButton disabled={pending} onClick={() => approve.mutate()}>
          承認する
        </VscodeButton>
        <VscodeButton
          secondary
          disabled={pending}
          onClick={() => discard.mutate()}
        >
          やめる
        </VscodeButton>
        <VscodeButton
          secondary
          disabled={trial.isPending}
          title="読むための印を付けたボタン(ログイン・検索など)は押し、ほかのボタンと保存は動かさずに記録だけします"
          onClick={() => trial.mutate()}
        >
          試しに動かす
        </VscodeButton>
      </div>
      {trialRun && <TrialResult id={trialRun} />}
      <Failure error={approve.error ?? discard.error ?? trial.error} />
    </section>
  );
}
