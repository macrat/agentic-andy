// コーディネーターとのチャット。依頼・承認・秘密情報の入力・失敗の報告が流れる。カードは表示するたびに最新の状態を出す。
import { marked } from "marked";
import { useEffect, useRef, useState } from "preact/hooks";
import { api, errorText, useAction, useCheck, useLive, useRun, type Approval, type Attachment, type ChatMessage, type Scenario } from "./api";
import { DataFlow } from "./DataFlow";
import { errorMarks, Flow } from "./Flow";
import { Investigation, SentList, timeText, statusLabel } from "./labels";
import { navigate } from "./route";

// 発言の Markdown を HTML にする。HTML は書かれていても文字として出す。リンクは開かせず、画像は読み込まない
// (読み込むと、承認していない送り先に URL のデータを送るため)。どちらも文字と、URL を示す title にする。
const md = new marked.Renderer();
const esc = (t: string) => t.replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]!);
md.html = ({ text }) => esc(text);
md.link = function ({ href, tokens }) {
  return `<span class="link-text" title="${esc(href)}">${this.parser.parseInline(tokens)}</span>`;
};
md.image = ({ href, text }) => `<span class="link-text" title="${esc(href)}">${esc(text || href)}</span>`;
function markdown(text: string) {
  return { __html: marked.parse(text, { renderer: md, async: false }) as string };
}

export function Chat({ msgs, thinking, compact }: { msgs?: ChatMessage[]; thinking: boolean; compact?: boolean }) {
  const end = useRef<HTMLDivElement>(null);
  useEffect(() => end.current?.scrollIntoView({ block: "end" }), [msgs?.length, thinking]);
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
        {thinking && <div class="msg coordinator thinking"><i class="codicon codicon-loading codicon-modifier-spin" /> 考えています…</div>}
        <div ref={end} />
      </div>
      <Composer />
    </div>
  );
}

function Message({ m }: { m: ChatMessage }) {
  const [error, busy, act] = useAction();
  return (
    <div class={`msg ${m.role}`}>
      {m.cardKind ? <Card m={m} /> : <div class="msg-text" dangerouslySetInnerHTML={markdown(m.text)} />}
      {m.attachments?.map((a) => (
        <button key={a} class="attachment" title="保存" disabled={busy} onClick={() => act(() => api.saveArtifact(a))}>
          <i class="codicon codicon-file" /> {a.split("/").pop()}
        </button>
      ))}
      {m.problem && <div class="error-text">{m.problem}</div>}
      {error && <div class="error-text">{error}</div>}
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

const decided: Record<Approval["status"], string> = {
  pending: "", approved: "承認しました", rejected: "キャンセルしました", superseded: "取り下げました",
};

// cardDrafts は承認カードで直しかけのシナリオ。チャットを離れても失わないよう、カードの外に持つ。
const cardDrafts = new Map<string, Scenario>();

// ApprovalCard は承認カード。シナリオのフローはカードの上で直せる。タスクは直したものを人の編集として保存し、
// 単発実行は直したもので承認する。
function ApprovalCard({ id, text }: { id: string; text: string }) {
  const [live, setLive] = useState(true);
  // 決まった承認はもう変わらないので、読み直さない。
  const [ap, loadError, reload] = useLive(() => api.approval(id), live ? ["chat", "tasks"] : [], [id]);
  const [error, busy, act] = useAction();
  // open は、承認待ちか、決めたことをしている途中(できなければ承認待ちに戻る)。
  const open = !!ap && (ap.status === "pending" || !!ap.deciding);
  useEffect(() => { if (ap) setLive(open); }, [ap?.status, ap?.deciding]);
  const [showFlow, setShowFlow] = useState(false);
  // 直しかけのシナリオは、承認待ちの間だけ使う(決まったら、新しいバージョンを古いものから直した内容で上書きしない)。
  // 承認できずに承認待ちに戻ったら、直しかけのものをまた使う。
  const [edited, setEdited] = useState<Scenario | undefined>(() => cardDrafts.get(id));
  const setDraft = (d?: Scenario) => {
    if (d) cardDrafts.set(id, d);
    else cardDrafts.delete(id);
    setEdited(d);
  };
  // decidedHere は、このカードで決め終えたこと。決めたあとに読み直した結果が届くまでも、押し直させない。
  const [decidedHere, setDecidedHere] = useState(false);
  const settling = decidedHere && ap?.status === "pending";
  const draft = open ? edited : undefined;
  const [draftReport, setDraftReport] = useCheck(draft, ap?.version?.triggers);
  // 決まったら、直しかけのものを捨てる。
  useEffect(() => { if (ap && !open) setDraft(undefined); }, [ap, open]);
  if (!ap) return <div class="card">{text}{loadError && <div class="error-text">{loadError}</div>}</div>;
  const pending = ap.status === "pending" && !ap.deciding && !decidedHere;
  // 決めたあとは読み直す(決める途中で読んだものには、直して実行したシナリオがまだ入っていないことがある)。
  // できなかったときは承認待ちに戻っていることがあるので、読み直して押し直せるようにする(直しかけのものは残す)。
  const decide = (d: string) => act(() => api.decide(id, d, ap.kind === "oneshot" ? draft : undefined))
    .then((ok) => {
      if (ok) setDecidedHere(true);
      reload();
    });
  const original = ap.oneShot?.scenario ?? ap.version?.scenario;
  const scenario = draft ?? original;
  // 直しているときは、直したシナリオを確かめ終えるまで、データの流れを出さない(元のシナリオのものと取り違えない)。
  const report = draft ? draftReport : ap.oneShot?.report ?? ap.version?.report;
  const draftUnchecked = !!draft && (!draftReport || !!draftReport.errors?.length);
  const marks = errorMarks(draft ? draftReport?.errors : undefined);
  // 読めないところのあるバージョン(トリガーを読めないなど)は、直して保存すると読めなかったものを失うので直させない。
  const editable = pending && (ap.kind === "oneshot" || (ap.kind === "task" && !!ap.task && !!ap.version && !ap.version.problem));
  const saveTask = () => act(async () => {
    const res = await api.saveTask(ap.task!.id, {
      title: ap.task!.title, description: ap.task!.description, scenario: draft!, triggers: ap.version!.triggers, browserVisible: ap.task!.browserVisible,
    });
    if (res.problems) { setDraftReport(res.problems); throw new Error("シナリオにエラーがあるので保存できません。"); }
    setDraft(undefined);
  });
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
      {draft && pending && !draftReport && <div class="muted"><i class="codicon codicon-loading codicon-modifier-spin" /> 直したシナリオを確かめています…</div>}
      {report && (ap.kind === "task" || ap.kind === "oneshot") && (
        <DataFlow report={report} previous={ap.kind === "task" ? ap.previous?.report : undefined} triggers={ap.version?.triggers} />
      )}
      {scenario && (
        <div>
          <button class="link" onClick={() => setShowFlow(!showFlow)}>
            <i class={`codicon codicon-chevron-${showFlow ? "down" : "right"}`} /> シナリオのフロー
          </button>
          {showFlow && <Flow scenario={scenario} marks={{ errors: marks.byStep }} onChange={editable ? setDraft : undefined} />}
        </div>
      )}
      {ap.problem && <div class="error-text">{ap.problem}</div>}
      {loadError && <div class="error-text">{loadError}</div>}
      {marks.general.map((m, i) => <div class="error-text" key={i}>{m}</div>)}
      {!showFlow && Object.keys(marks.byStep).length > 0 && <div class="error-text">直したシナリオのステップにエラーがあります(シナリオのフローで示します)。</div>}
      {draft && pending && (
        <div class="notice">
          <i class="codicon codicon-edit" />
          {ap.kind === "task" ? " 直したシナリオを保存すると、人の編集としてすぐ有効になり、この承認は取り下げられます。" : " 直したシナリオで承認します。"}
          {ap.kind === "task" && <button class="primary" disabled={busy} onClick={saveTask}>直したものを保存</button>}
          <button onClick={() => setDraft(undefined)}>直すのをやめる</button>
        </div>
      )}
      {pending ? (
        <div class="row">
          {ap.kind === "oneshot" ? (
            <>
              <button class="primary" disabled={busy || draftUnchecked} onClick={() => decide("once")}>一度だけ承認</button>
              <button disabled={busy || draftUnchecked} onClick={() => decide("always")}>常に承認</button>
              <button disabled={busy} onClick={() => decide("reject")}>拒否</button>
            </>
          ) : (
            <>
              <button class="primary" disabled={busy || !!draft || (ap.kind === "task" && !ap.version)} onClick={() => decide("approve")}>承認</button>
              <button disabled={busy} onClick={() => decide("cancel")}>キャンセル</button>
            </>
          )}
          <span class="muted">直してほしいことは、下の欄に書いて送れます。</span>
        </div>
      ) : (
        <div class="card-status">{ap.deciding ? "決めたことをしています…" : settling ? "決めました" : decided[ap.status]}</div>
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
  const [run] = useRun(runId);
  const [error, busy, act] = useAction();
  if (!run) return <div class="card">{text}</div>;
  const open = run.awaitingDecision;
  const inv = run.investigation;
  const decision: Record<string, string> = { fix: "修正を頼みました", skip: "スキップしました", disable: "タスクを無効にしました" };
  return (
    <div class={`card failure${open ? "" : " done"}`}>
      <div class="card-title"><i class="codicon codicon-error" /> {text}</div>
      <div><a onClick={() => navigate(`/runs/${run.id}`)}>ステップ {run.errorStep}</a> で止まりました: {run.error}</div>
      {inv && <Investigation inv={inv} />}
      {!inv && open && <div class="muted"><i class="codicon codicon-loading codicon-modifier-spin" /> 原因を調べています…</div>}
      <div>
        <b>すでに外へ送ったもの</b>
        <SentList run={run} />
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
    const sent = text, sentFiles = files;
    act(async () => {
      const atts: Attachment[] = await Promise.all(sentFiles.map(async (f) => ({ name: f.name, data: await base64(f) })));
      await api.sendChat(sent, atts);
      // 送っている間に書き足したものは残す。
      setText((cur) => (cur.startsWith(sent) ? cur.slice(sent.length).replace(/^\n+/, "") : cur));
      setFiles((cur) => cur.filter((f) => !sentFiles.includes(f)));
    });
  };
  return (
    <div class="composer">
      {files.length > 0 && (
        <div class="composer-files">
          {files.map((f, i) => (
            <span key={i} class="attachment">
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
