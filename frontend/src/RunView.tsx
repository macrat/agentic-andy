import {
  VscodeTabHeader,
  VscodeTabPanel,
  VscodeTabs,
} from "@vscode-elements/react-elements";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import { api, pretty, type Run } from "./api.ts";
import { JsonEditor } from "./JsonEditor.tsx";
import { stateIcon, stateLabel } from "./queries.ts";
import { Icon } from "./ui.tsx";

/**
 * 実行の記録。サーバーが送る更新の知らせ(SSE)で読み直す。
 * 実行に使ったシナリオの写しを上に、記録を下に出し、失敗した実行は止まったステップに印を付ける。
 */
export function RunView({ id }: { id: string }) {
  const client = useQueryClient();
  const { data: run, error } = useQuery({
    queryKey: ["runs", id],
    queryFn: () => api<Run>(`/runs/${id}`),
  });
  const [focus, setFocus] = useState<{ path: string }>();
  const [copy, failure] = [run?.scenario, run?.error];
  const scenario = useMemo(() => pretty(copy), [copy]);
  const problems = useMemo(() => failure ? [failure] : [], [failure]);

  useEffect(() => {
    const events = new EventSource(`/api/runs/${id}/events`);
    events.onmessage = () =>
      client.invalidateQueries({ queryKey: ["runs", id], exact: true });
    return () => events.close();
  }, [id, client]);

  if (error) return <div className="banner error">{error.message}</div>;
  if (!run) return null;
  const journal = Object.entries(run.journal);
  return (
    <>
      <header className="header">
        <Icon name={stateIcon(run)} />
        <h1>{run.scenario.name}</h1>
        <span className="detail">
          {stateLabel[run.state]} · <code>{id}</code>
        </span>
      </header>
      {run.error && (
        <div className="banner">
          <Icon name="error" />
          <span>{run.error.message}</span>
          {run.error.path && (
            <a
              href=""
              onClick={(e) => {
                e.preventDefault();
                setFocus({ path: run.error!.path });
              }}
            >
              止まった位置を見る
            </a>
          )}
        </div>
      )}
      <div className="editor">
        <JsonEditor
          path={`runs/${id}.json`}
          value={scenario}
          problems={problems}
          focus={focus}
          readOnly
        />
      </div>
      <section className="panel">
        <VscodeTabs>
          <VscodeTabHeader slot="header">ステップの記録</VscodeTabHeader>
          <VscodeTabPanel>
            <div className="panel-body">
              {journal.length
                ? (
                  <table className="grid">
                    <thead>
                      <tr>
                        <th>ステップ</th>
                        <th>出力</th>
                      </tr>
                    </thead>
                    <tbody>
                      {journal.map(([key, output]) => (
                        <tr key={key}>
                          <td>
                            <code>{key}</code>
                          </td>
                          <td>
                            <pre>{pretty(output)}</pre>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )
                : <p className="empty">まだ終わったステップはありません。</p>}
            </div>
          </VscodeTabPanel>
          <VscodeTabHeader slot="header">引数と出力</VscodeTabHeader>
          <VscodeTabPanel>
            <div className="panel-body">
              <div className="section">
                <h2>引数</h2>
                <pre>{pretty(run.params)}</pre>
              </div>
              <div className="section">
                <h2>出力</h2>
                {run.state === "done"
                  ? <pre>{pretty(run.output)}</pre>
                  : <p className="empty">終わると出ます。</p>}
              </div>
            </div>
          </VscodeTabPanel>
        </VscodeTabs>
      </section>
    </>
  );
}
