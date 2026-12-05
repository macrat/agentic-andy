// 実行の詳細。出力、手順ごとの記録、止まった位置と理由、すでに外へ送ったもの。
import { useState } from "preact/hooks";
import { api, errorText, useLive } from "./api";
import { Flow } from "./Flow";
import { statusIcon, statusLabel, timeText, triggerKind } from "./labels";
import { navigate } from "./route";

const kindLabel: Record<string, string> = { op: "操作", sent: "送信", uncertain: "送信済みとみなした", error: "誤り", wait: "待機", log: "記録" };

export function RunDetail({ id }: { id: string }) {
  const [run, loadError] = useLive(() => api.run(id), ["runs"], [id]);
  const [error, setError] = useState<string>();
  if (loadError) return <div class="page"><div class="error-text">{loadError}</div></div>;
  if (!run) return <div class="page" />;
  const act = (fn: () => Promise<unknown>) => fn().then(() => setError(undefined), (e) => setError(errorText(e)));
  const sent = run.events.filter((e) => e.kind === "sent" || e.kind === "uncertain");
  const stopped = run.status === "failed" || run.status === "canceled" || run.status === "waiting";
  const resumable = run.status === "waiting" || (run.status === "failed" && (!run.decision || run.decision === "fix"));
  return (
    <div class="page run-detail">
      <div class="page-head">
        <h2>
          <i class={`codicon codicon-${statusIcon[run.status].replace("~spin", "")} st-${run.status}`} /> {statusLabel[run.status]}
          {run.taskId && <> ・ <a onClick={() => navigate(`/tasks/${run.taskId}`)}>{run.taskTitle ?? run.taskId}</a></>}
          {run.version ? <span class="muted"> バージョン {run.version}</span> : null}
        </h2>
        <div class="page-tools">
          {run.status === "running" && <button onClick={() => act(() => api.cancelRun(id))}><i class="codicon codicon-debug-stop" /> 中止</button>}
          {resumable && <button onClick={() => act(() => api.resumeRun(id))}><i class="codicon codicon-debug-continue" /> 再開</button>}
          {(run.status === "waiting" || (run.status === "failed" && !run.endedAt)) && <button onClick={() => act(() => api.cancelRun(id))}><i class="codicon codicon-close" /> 中止</button>}
        </div>
      </div>
      <div class="muted">開始 {timeText(run.startedAt)}{run.endedAt && ` ・ 終了 ${timeText(run.endedAt)}`} ・ きっかけ {triggerKind(run.trigger)}</div>
      {error && <div class="error-text">{error}</div>}
      {stopped && run.errorStep && (
        <div class="notice error"><i class="codicon codicon-debug-pause" /> 手順 {run.errorStep} で止まりました: {run.error}</div>
      )}
      {run.status === "waiting" && <div class="notice"><i class="codicon codicon-watch" /> {timeText(run.waitUntil)} に再開します。</div>}
      {run.investigation && (
        <div class="investigation">
          <div><b>推定した原因</b>(確度 {run.investigation.confidence}): {run.investigation.cause}</div>
          {run.investigation.fix && <div><b>直し方の案</b>: {run.investigation.fix}</div>}
        </div>
      )}
      {run.output !== undefined && run.output !== null && (
        <><h3>出力</h3><pre class="output">{JSON.stringify(run.output, null, 2)}</pre></>
      )}
      <h3>すでに外へ送ったもの</h3>
      {sent.length === 0 ? <div class="muted">なし</div> : (
        <ul>{sent.map((e) => <li><code>{e.step}</code> {e.message}{e.kind === "uncertain" ? "(途中で止まったため送信済みとみなしました)" : ""}</li>)}</ul>
      )}
      {run.scenario && (
        <details><summary>シナリオ</summary><Flow scenario={run.scenario} marks={{ errors: {}, stopped: stopped ? run.errorStep : undefined, stoppedReason: run.error }} /></details>
      )}
      <h3>手順ごとの記録</h3>
      <table class="events">
        <tbody>
          {run.events.map((e) => (
            <tr class={`ev-${e.kind}`}>
              <td class="muted">{new Date(e.at).toLocaleTimeString("ja-JP")}</td>
              <td><code>{e.step}</code></td>
              <td>{kindLabel[e.kind] ?? e.kind}</td>
              <td>{e.message}{e.data !== undefined && e.data !== null && <details class="ev-data"><summary>詳しく</summary><pre>{JSON.stringify(e.data, null, 2)}</pre></details>}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
