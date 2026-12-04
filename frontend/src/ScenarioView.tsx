import {
  VscodeBadge,
  VscodeButton,
  VscodeTabHeader,
  VscodeTabPanel,
  VscodeTabs,
} from "@vscode-elements/react-elements";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useLocation } from "wouter";
import { api, type Flow, pretty, type Review } from "./api.ts";
import { JsonEditor } from "./JsonEditor.tsx";
import { useDrafts } from "./queries.ts";
import { useJsonDocument } from "./document.ts";
import { Icon, Problems } from "./ui.tsx";

const sources: Record<string, string> = { param: "引数", secret: "秘密情報" };
const source = (s: string) => {
  const [kind, name] = s.split(/:(.*)/);
  return kind in sources ? `${sources[kind]} ${name}` : `${name} の結果(${kind})`;
};

/** どのステップが、どこから来たデータを、どこへ渡すか。 */
function Flows({ flows }: { flows: Flow[] }) {
  if (!flows.length) {
    return <p className="empty">外へデータを渡す操作はありません。</p>;
  }
  return (
    <table className="grid">
      <thead>
        <tr>
          <th>ステップ</th>
          <th>送り先</th>
          <th>渡すデータの出どころ</th>
        </tr>
      </thead>
      <tbody>
        {flows.map((f) => (
          <tr key={f.step + f.to}>
            <td>
              <code>{f.step}</code>
            </td>
            <td>
              <code>{f.to}</code>
            </td>
            <td>{f.from.map(source).join("、") || "なし"}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

/** 承認済みのシナリオを、エディターで書いた引数を渡して動かす。 */
function Start({ name }: { name: string }) {
  const [, navigate] = useLocation();
  const client = useQueryClient();
  const params = useJsonDocument("{}");
  const start = () =>
    params.submit(async (document) => {
      const { id } = await api<{ id: string }>(
        `/scenarios/${name}/runs`,
        "POST",
        document,
      );
      client.invalidateQueries({ queryKey: ["runs"], exact: true });
      navigate(`/runs/${id}`);
    }).catch(() => {});
  return (
    <div className="start">
      <div className="start-editor">
        <JsonEditor path={`params/${name}.json`} {...params.editor} />
      </div>
      <div>
        <VscodeButton disabled={params.pending} onClick={start}>
          <Icon name="play" slot="content-before" /> 動かす
        </VscodeButton>
        <Problems problems={params.problems} onSelect={params.reveal} />
      </div>
    </div>
  );
}

/**
 * シナリオの確認画面。下書きは承認でき、どちらも書き換えて下書きとして保存できる。
 * 保存や承認で返った誤りは、エディターの該当位置と問題の一覧に出す。
 */
export function ScenarioView({ name, draft }: { name: string; draft?: boolean }) {
  const [, navigate] = useLocation();
  const client = useQueryClient();
  const drafts = useDrafts();
  const approved = useQuery({
    queryKey: ["scenario", name],
    queryFn: () => api<Review>(`/scenarios/${name}`),
    enabled: !draft,
  });
  const query = draft ? drafts : approved;
  const review: Review | undefined = draft
    ? drafts.data?.find((d) => d.scenario.name === name)
    : approved.data;
  const document = useJsonDocument(pretty(review?.scenario));
  const [tab, setTab] = useState(0);

  if (!review) {
    return query.error && (
      <div className="banner error">{query.error.message}</div>
    );
  }

  /** 失敗したら問題のタブを開く。 */
  const act = (action: (document: unknown) => Promise<void>) =>
    document.submit(action).catch(() => setTab(0));
  const save = () =>
    act(async (scenario) => {
      await api("/drafts", "POST", scenario);
      client.invalidateQueries({ queryKey: ["drafts"] });
      navigate(`/drafts/${name}`);
    });
  const approve = () =>
    act(async () => {
      await api(`/drafts/${name}/approve`, "POST", { version: review.version });
      for (const key of [["drafts"], ["scenarios"], ["scenario", name]]) {
        client.invalidateQueries({ queryKey: key });
      }
      navigate(`/scenarios/${name}`);
    });

  return (
    <>
      <header className="header">
        <Icon name={draft ? "git-pull-request-draft" : "symbol-event"} />
        <h1>{name}</h1>
        <span className="detail">
          {draft ? "承認待ち" : "承認済み"}
          {review.scenario.schedule && ` · 定期起動 ${review.scenario.schedule}`}
        </span>
        <span className="actions">
          <VscodeButton
            secondary={draft}
            disabled={!document.dirty || document.pending}
            onClick={save}
          >
            下書きとして保存
          </VscodeButton>
          {draft && (
            <VscodeButton
              disabled={document.dirty || document.pending ||
                document.problems.length > 0}
              onClick={approve}
            >
              <Icon name="check" slot="content-before" />
              承認する
            </VscodeButton>
          )}
        </span>
      </header>
      <div className="editor">
        <JsonEditor path={`scenarios/${name}.json`} {...document.editor} />
      </div>
      <section className="panel">
        <VscodeTabs
          selectedIndex={tab}
          onVscTabsSelect={(e) => setTab(e.detail.selectedIndex)}
        >
          <VscodeTabHeader slot="header">
            問題
            {document.problems.length > 0 && (
              <VscodeBadge variant="counter" slot="content-after">
                {document.problems.length}
              </VscodeBadge>
            )}
          </VscodeTabHeader>
          <VscodeTabPanel>
            <div className="panel-body">
              {document.problems.length
                ? (
                  <Problems
                    problems={document.problems}
                    onSelect={document.reveal}
                  />
                )
                : <p className="empty">問題はありません。</p>}
            </div>
          </VscodeTabPanel>
          <VscodeTabHeader slot="header">データの流れ</VscodeTabHeader>
          <VscodeTabPanel>
            <div className="panel-body">
              <Flows flows={review.flows} />
            </div>
          </VscodeTabPanel>
          {!draft && (
            <>
              <VscodeTabHeader slot="header">実行</VscodeTabHeader>
              <VscodeTabPanel>
                <div className="panel-body">
                  <Start name={name} />
                </div>
              </VscodeTabPanel>
            </>
          )}
        </VscodeTabs>
      </section>
    </>
  );
}
