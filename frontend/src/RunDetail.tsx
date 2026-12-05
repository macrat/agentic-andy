import { VscodeButton } from "@vscode-elements/react-elements";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import { Link } from "wouter";
import { api, pretty, type Run, type RunEvent } from "./api.ts";
import { Artifacts } from "./Artifacts.tsx";
import { JsonEditor } from "./JsonEditor.tsx";
import { runIcon, runLabel, states, useRun, useSkip, when } from "./queries.ts";
import { Failure, Header, Icon } from "./ui.tsx";

/** 実行の経過。始めにこれまでの経過が届き、そのあと新しい経過が届く。 */
function useRunEvents(id: string) {
  const [events, setEvents] = useState<RunEvent[]>([]);
  useEffect(() => {
    const source = new EventSource(`/api/runs/${id}/events`);
    source.onmessage = (e) => setEvents((all) => [...all, JSON.parse(e.data)]);
    return () => source.close();
  }, [id]);
  return events;
}

const eventLabels = {
  start: "開始",
  done: "完了",
  error: "失敗",
  skip: "動かさずに記録",
  state: "状態",
  investigation: "調査",
  wait: "待機",
};

/** 実行を止める、続ける、動いたか分からない操作に答える。どれもチャットを通さずに効く。 */
function Controls({ run }: { run: Run }) {
  const client = useQueryClient();
  const reload = () => client.invalidateQueries({ queryKey: ["runs", run.id] });
  const act = useMutation({
    mutationFn: (action: "cancel" | "resume") =>
      api(`/runs/${run.id}/${action}`, "POST"),
    onSettled: reload,
  });
  /** 動いたか分からない操作が、動いていたかを答えて、続きから動かす。 */
  const resolve = useMutation({
    mutationFn: async (done: boolean) => {
      await api(`/runs/${run.id}/effects`, "POST", { key: run.error!.key, done });
      await api(`/runs/${run.id}/resume`, "POST");
    },
    onSettled: reload,
  });
  const skip = useSkip(run.id);
  const busy = act.isPending || resolve.isPending || skip.isPending;
  const stopped = run.state === "failed" || run.state === "cancelled";
  return (
    <>
      {run.state === "running" && (
        <VscodeButton secondary disabled={busy} onClick={() => act.mutate("cancel")}>
          <Icon name="debug-stop" slot="content-before" /> 中止する
        </VscodeButton>
      )}
      {stopped && !run.error?.key && (
        <VscodeButton secondary disabled={busy} onClick={() => act.mutate("resume")}>
          <Icon name="debug-continue" slot="content-before" /> 続きから動かす
        </VscodeButton>
      )}
      {stopped && (
        <VscodeButton secondary disabled={busy} onClick={() => skip.mutate()}>
          <Icon name="debug-step-over" slot="content-before" /> 今回は見送る
        </VscodeButton>
      )}
      {run.error?.key && (
        <div className="question">
          <p>
            外に影響が残る操作が、動いたか分からないまま止まりました。相手先で確かめて答えると、続きから動かします。
          </p>
          <div className="buttons">
            <VscodeButton disabled={busy} onClick={() => resolve.mutate(true)}>
              動いていた
            </VscodeButton>
            <VscodeButton
              secondary
              disabled={busy}
              onClick={() => resolve.mutate(false)}
            >
              動いていなかった
            </VscodeButton>
          </div>
        </div>
      )}
      <Failure error={act.error ?? resolve.error ?? skip.error} />
    </>
  );
}

/** 実行の結果。出力を先に、止まったならその位置と理由を、続いて経過とシナリオの写しを出す。 */
export function RunDetail({ id }: { id: string }) {
  const { data: run, error } = useRun(id);
  const events = useRunEvents(id);
  const [focus, setFocus] = useState<{ path: string }>();
  const copy = run?.scenario;
  const failure = run?.error;
  const scenario = useMemo(() => pretty(copy), [copy]);
  const problems = useMemo(() => failure ? [failure] : [], [failure]);
  if (error) return <Failure error={error} />;
  if (!run) return null;
  return (
    <>
      <Header
        icon={runIcon(run)}
        title={run.task}
        detail={`${runLabel(run)} · ${when(run.createdAt)} に開始`}
      >
        <Link href={`/tasks/${run.task}`}>タスクを開く</Link>
      </Header>
      <div className="scroll">
        <Controls run={run} />
        {run.error && (
          <div className="banner">
            <Icon name="error" />
            <span>{run.error.message}</span>
            {run.error.path && (
              <button
                type="button"
                className="link"
                onClick={() => setFocus({ path: run.error!.path })}
              >
                止まった位置を見る
              </button>
            )}
          </div>
        )}
        {run.state === "done" && (
          <section className="section">
            <h2>出力</h2>
            <pre className="output">{pretty(run.output)}</pre>
          </section>
        )}
        {run.artifacts.length > 0 && (
          <section className="section">
            <h2>アーティファクト</h2>
            <Artifacts artifacts={run.artifacts} />
          </section>
        )}
        <section className="section">
          <h2>経過</h2>
          <table className="grid">
            <tbody>
              {events.map((e, i) => (
                <tr key={i}>
                  <td>{when(e.time)}</td>
                  <td>{eventLabels[e.type]}</td>
                  <td>
                    {e.path && (
                      <button
                        type="button"
                        className="link"
                        onClick={() => setFocus({ path: e.path! })}
                      >
                        <code>{e.key ?? e.path}</code>
                      </button>
                    )}
                    {e.state && states[e.state].label}
                    {e.until && `${when(e.until)} まで`}
                    {e.error && <span className="error"> {e.error}</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
        <section className="section">
          <h2>始めたときのシナリオ</h2>
          <div className="scenario-editor">
            <JsonEditor
              path={`runs/${id}.json`}
              value={scenario}
              problems={problems}
              focus={focus}
            />
          </div>
        </section>
      </div>
    </>
  );
}
