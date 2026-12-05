// コーディネーターとのチャット。依頼・承認・秘密情報の入力・失敗の報告が流れる。カードは表示するたびに最新の状態を出す。
import { marked } from "marked";
import { useEffect, useRef, useState } from "preact/hooks";
import { api, errorText, useLive, type Attachment, type ChatMessage } from "./api";
import { DataFlow } from "./DataFlow";
import { Flow } from "./Flow";
import { timeText, statusLabel } from "./labels";
import { navigate } from "./route";

// 発言の Markdown を HTML にする。HTML は書かれていても文字として出す。
const md = new marked.Renderer();
md.html = ({ text }) => text.replace(/[&<>]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;" })[c]!);
md.link = ({ href, text }) => `<span class="link-text" title="${href.replace(/"/g, "&quot;")}">${text}</span>`;
function markdown(text: string) {
  return { __html: marked.parse(text, { renderer: md, async: false }) as string };
}

export function Chat({ compact }: { compact?: boolean }) {
  const [msgs] = useLive(() => api.chat(0), ["chat"]);
  const [state] = useLive(() => api.state(), ["thinking", "settings"]);
  const end = useRef<HTMLDivElement>(null);
  useEffect(() => end.current?.scrollIntoView({ block: "end" }), [msgs?.length, state?.thinking]);
  return (
    <div class={`chat${compact ? " compact" : ""}`}>
      <div class="chat-log">
        {msgs?.length === 0 && (
          <div class="chat-empty">
            <i class="codicon codicon-hubot" />
            <p>やりたいことを書いてください。シナリオを作ってタスクとして登録します。</p>
          </div>
        )}
        {msgs?.map((m) => <Message key={m.id} m={m} />)}
        {state?.thinking && <div class="msg coordinator thinking"><i class="codicon codicon-loading codicon-modifier-spin" /> 考えています…</div>}
        <div ref={end} />
      </div>
      <Composer />
    </div>
  );
}

function Message({ m }: { m: ChatMessage }) {
  return (
    <div class={`msg ${m.role}`}>
      {m.cardKind ? <Card m={m} /> : <div class="msg-text" dangerouslySetInnerHTML={markdown(m.text)} />}
      {m.attachments?.map((a) => (
        <button class="attachment" title="保存" onClick={() => api.saveArtifact(a)}>
          <i class="codicon codicon-file" /> {a.split("/").pop()}
        </button>
      ))}
      <div class="msg-time">{timeText(m.at)}</div>
    </div>
  );
}

function Card({ m }: { m: ChatMessage }) {
  switch (m.cardKind) {
    case "approval": return <ApprovalCard id={m.cardRef!} text={m.text} />;
    case "secret": return <SecretCard id={m.cardRef!} text={m.text} />;
    case "failure": return <FailureCard runId={m.cardRef!} text={m.text} />;
  }
  return null;
}

function useAction(): [string | undefined, boolean, (fn: () => Promise<unknown>) => void] {
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  return [error, busy, (fn) => {
    setBusy(true);
    setError(undefined);
    fn().catch((e) => setError(errorText(e))).finally(() => setBusy(false));
  }];
}

const decided: Record<string, string> = { approved: "承認しました", rejected: "キャンセルしました" };

function ApprovalCard({ id, text }: { id: string; text: string }) {
  const [ap] = useLive(() => api.approval(id), ["chat", "tasks"], [id]);
  const [error, busy, act] = useAction();
  const [showFlow, setShowFlow] = useState(false);
  if (!ap) return <div class="card">{text}</div>;
  const pending = ap.status === "pending";
  const decide = (d: string) => act(() => api.decide(id, d));
  const report = ap.oneShot?.report ?? ap.version?.report;
  const scenario = ap.oneShot?.scenario ?? ap.version?.scenario;
  return (
    <div class={`card approval${pending ? "" : " done"}`}>
      <div class="card-title"><i class="codicon codicon-shield" /> {text}</div>
      {ap.task && (
        <div class="card-task">
          <a onClick={() => navigate(`/tasks/${ap.task!.id}`)}>{ap.task.title}</a>
          {ap.task.description && <div class="muted">{ap.task.description}</div>}
        </div>
      )}
      {ap.oneShot?.purpose && <div class="card-task">目的: {ap.oneShot.purpose}</div>}
      {ap.previous && ap.kind === "task" && <div class="muted">前のバージョンから変わったところを強調しています。</div>}
      {report && (ap.kind === "task" || ap.kind === "oneshot") && (
        <DataFlow report={report} previous={ap.kind === "task" ? ap.previous?.report : undefined} triggers={ap.version?.triggers} />
      )}
      {scenario && (
        <div>
          <button class="link" onClick={() => setShowFlow(!showFlow)}>
            <i class={`codicon codicon-chevron-${showFlow ? "down" : "right"}`} /> シナリオのフロー
          </button>
          {showFlow && <Flow scenario={scenario} />}
        </div>
      )}
      {pending ? (
        <div class="row">
          {ap.kind === "oneshot" ? (
            <>
              <button class="primary" disabled={busy} onClick={() => decide("once")}>一度だけ承認</button>
              <button disabled={busy} onClick={() => decide("always")}>常に承認</button>
              <button disabled={busy} onClick={() => decide("reject")}>拒否</button>
            </>
          ) : (
            <>
              <button class="primary" disabled={busy} onClick={() => decide("approve")}>承認</button>
              <button disabled={busy} onClick={() => decide("cancel")}>キャンセル</button>
            </>
          )}
          <span class="muted">直してほしいことは、下の欄に書いて送れます。</span>
        </div>
      ) : (
        <div class="card-status">{decided[ap.status]}</div>
      )}
      {error && <div class="error-text">{error}</div>}
    </div>
  );
}

function SecretCard({ id, text }: { id: string; text: string }) {
  const [req] = useLive(() => api.secretRequest(id), ["settings"], [id]);
  const [value, setValue] = useState("");
  const [error, busy, act] = useAction();
  return (
    <div class={`card secret${req?.done ? " done" : ""}`}>
      <div class="card-title"><i class="codicon codicon-key" /> {text}</div>
      {req && <div class="muted">{req.reason}</div>}
      {req && !req.done ? (
        <form class="row" onSubmit={(e) => { e.preventDefault(); act(() => api.submitSecret(id, value).then(() => setValue(""))); }}>
          <input type="password" autocomplete="off" value={value} placeholder={req.name}
            onInput={(e) => setValue((e.target as HTMLInputElement).value)} />
          <button class="primary" disabled={busy || !value}>保存</button>
        </form>
      ) : req && <div class="card-status">保存しました(値は表示しません)</div>}
      {error && <div class="error-text">{error}</div>}
    </div>
  );
}

function FailureCard({ runId, text }: { runId: string; text: string }) {
  const [run] = useLive(() => api.run(runId), ["runs"], [runId]);
  const [error, busy, act] = useAction();
  if (!run) return <div class="card">{text}</div>;
  const sent = run.events.filter((e) => e.kind === "sent" || e.kind === "uncertain");
  const open = run.status === "failed" && !run.decision;
  const inv = run.investigation;
  const decision: Record<string, string> = { fix: "修正を頼みました", skip: "スキップしました", disable: "タスクを無効にしました" };
  return (
    <div class={`card failure${open ? "" : " done"}`}>
      <div class="card-title"><i class="codicon codicon-error" /> {text}</div>
      <div><a onClick={() => navigate(`/runs/${run.id}`)}>手順 {run.errorStep}</a> で止まりました: {run.error}</div>
      {inv && (
        <div class="investigation">
          <div><b>推定した原因</b>(確度 {inv.confidence}): {inv.cause}</div>
          {inv.fix && <div><b>直し方の案</b>: {inv.fix}</div>}
        </div>
      )}
      {!inv && open && <div class="muted"><i class="codicon codicon-loading codicon-modifier-spin" /> 原因を調べています…</div>}
      <div>
        <b>すでに外へ送ったもの</b>
        {sent.length === 0 ? <span class="muted"> なし</span> : (
          <ul>{sent.map((e) => <li>{e.step}: {e.message}</li>)}</ul>
        )}
      </div>
      {open ? (
        <div class="row">
          <button class="primary" disabled={busy} onClick={() => act(() => api.decideFailure(runId, "fix"))}>修正</button>
          <button disabled={busy} onClick={() => act(() => api.decideFailure(runId, "skip"))}>スキップ</button>
          <button disabled={busy} onClick={() => act(() => api.decideFailure(runId, "disable"))}>タスクを無効化</button>
        </div>
      ) : (
        <div class="card-status">{decision[run.decision ?? ""] ?? statusLabel[run.status]}{run.status === "running" ? "(続きを実行しています)" : ""}</div>
      )}
      {error && <div class="error-text">{error}</div>}
    </div>
  );
}

function Composer() {
  const [text, setText] = useState("");
  const [files, setFiles] = useState<File[]>([]);
  const [error, busy, act] = useAction();
  const fileInput = useRef<HTMLInputElement>(null);
  const send = () => {
    if (!text.trim() && files.length === 0) return;
    act(async () => {
      const atts: Attachment[] = await Promise.all(files.map(async (f) => ({ name: f.name, data: await base64(f) })));
      await api.sendChat(text, atts);
      setText("");
      setFiles([]);
    });
  };
  return (
    <div class="composer">
      {files.length > 0 && (
        <div class="composer-files">
          {files.map((f, i) => (
            <span class="attachment">
              <i class="codicon codicon-file" /> {f.name}
              <i class="codicon codicon-close" onClick={() => setFiles(files.filter((_, j) => j !== i))} />
            </span>
          ))}
        </div>
      )}
      <div class="composer-row">
        <button title="ファイルを添付" onClick={() => fileInput.current?.click()}><i class="codicon codicon-attach" /></button>
        <input ref={fileInput} type="file" multiple hidden
          onChange={(e) => { const t = e.target as HTMLInputElement; setFiles([...files, ...Array.from(t.files ?? [])]); t.value = ""; }} />
        <textarea value={text} rows={Math.min(8, text.split("\n").length)} placeholder="依頼を書く(Enter で送信、Shift+Enter で改行)"
          onInput={(e) => setText((e.target as HTMLTextAreaElement).value)}
          onKeyDown={(e) => { if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); send(); } }} />
        <button class="primary" title="送信" disabled={busy} onClick={send}><i class="codicon codicon-send" /></button>
      </div>
      {error && <div class="error-text">{error}</div>}
    </div>
  );
}

function base64(f: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const r = new FileReader();
    r.onload = () => resolve(String(r.result).replace(/^data:[^,]*,/, ""));
    r.onerror = () => reject(r.error);
    r.readAsDataURL(f);
  });
}
