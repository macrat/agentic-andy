import { VscodeButton, VscodeTextarea } from "@vscode-elements/react-elements";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { memo, useEffect, useRef, useState } from "react";
import Markdown from "react-markdown";
import { Link } from "wouter";
import { api, type ChatMessage, pretty, type Ref, type Secret } from "./api.ts";
import { Artifacts } from "./Artifacts.tsx";
import { Approval } from "./Review.tsx";
import { SecretForm } from "./Settings.tsx";
import {
  runLabel,
  states,
  useRun,
  useSecrets,
  useSetEnabled,
  useTask,
  when,
} from "./queries.ts";
import { EnabledToggle, Failure, Icon, RunLink } from "./ui.tsx";

/** コーディネーターに話す。返ってきた会話で ["chat"] を置き換え、作ったり変えたりしたタスクを読み直す。 */
function useSend() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (message: { text: string; refs?: Ref[] }) =>
      api<ChatMessage[]>("/chat", "POST", message),
    onSuccess: (messages) => {
      client.setQueryData(["chat"], messages);
      // コーディネーターがタスクを作ったり変えたりしたかもしれない
      client.invalidateQueries({ queryKey: ["tasks"] });
    },
  });
}

/** タスク。承認を待つ下書きがあれば、その場で承認できる。 */
function TaskCard({ name }: { name: string }) {
  const { data: task, error } = useTask(name);
  if (error) return <Failure error={error} />;
  if (!task) return null;
  if (task.draft) return <Approval task={{ ...task, draft: task.draft }} />;
  return (
    <div className="card-row">
      <Icon name="checklist" />
      <Link href={`/tasks/${name}`}>{name}</Link>
      {task.next && <span className="detail">次回 {when(task.next)}</span>}
      {task.last && <RunLink run={task.last} />}
      <EnabledToggle task={task} />
    </div>
  );
}

/** 実行の結果。失敗なら、直してもらうかタスクを止めるかを選べる。 */
function RunCard({ id }: { id: string }) {
  const { data: run, error } = useRun(id);
  const send = useSend();
  const stop = useSetEnabled(run?.task ?? "");
  if (error) return <Failure error={error} />;
  if (!run) return null;
  return (
    <>
      <div className="card-row">
        <Icon name={states[run.state].icon} />
        <strong>{run.task}</strong>
        <span className="detail">
          {runLabel(run)} · {when(run.createdAt)}
        </span>
        <Link href={`/runs/${id}`}>詳しく見る</Link>
      </div>
      {run.state === "done" && <pre className="output">{pretty(run.output)}</pre>}
      {run.artifacts.length > 0 && <Artifacts artifacts={run.artifacts} />}
      {run.error && (
        <>
          <p className="error">{run.error.message}</p>
          <div className="buttons">
            <VscodeButton
              disabled={send.isPending}
              onClick={() =>
                send.mutate({
                  text: "この失敗を直してください。",
                  refs: [{ kind: "run", id }],
                })}
            >
              直してもらう
            </VscodeButton>
            <VscodeButton secondary disabled={stop.isPending} onClick={() => stop.mutate(false)}>
              タスクを止める
            </VscodeButton>
          </div>
          <Failure error={send.error ?? stop.error} />
        </>
      )}
    </>
  );
}

/** サーバーが秘密情報を置くときと同じ形のオリジン(ホストは小文字、パスなし)。 */
function originOf(raw: string) {
  try {
    return new URL(raw).origin;
  } catch {
    return raw;
  }
}

/** コーディネーターが頼んだ秘密情報の入力。値はキーチェーンへ直接置き、会話には残らない。 */
function SecretCard(secret: Secret) {
  const { data: secrets } = useSecrets();
  const registered = secrets?.some((s) =>
    s.origin === originOf(secret.origin) && s.name === secret.name
  );
  if (registered) {
    return (
      <div className="card-row">
        <Icon name="pass" />
        {secret.origin} の {secret.name} は登録済みです。
      </div>
    );
  }
  return <SecretForm fixed={secret} />;
}

/** 発言が指すもの。写しではなく、開くたびに今の状態を読む。 */
function Card({ target }: { target: Ref }) {
  return (
    <div className="card">
      {target.kind === "task" && <TaskCard name={target.id} />}
      {target.kind === "run" && <RunCard id={target.id} />}
      {target.kind === "secret" && (
        <SecretCard origin={target.origin} name={target.name} />
      )}
    </div>
  );
}

const speakers = {
  user: { icon: "account", label: "あなた" },
  assistant: { icon: "hubot", label: "コーディネーター" },
};

/** 打鍵のたびに会話全体の Markdown を描き直さないよう、発言ごとに覚えておく。 */
const Message = memo(({ role, text, refs }: ChatMessage) => (
  <div className={`message ${role}`}>
    <div className="who">
      <Icon name={speakers[role].icon} />
      {speakers[role].label}
    </div>
    <div className="text">
      <Markdown>{text}</Markdown>
    </div>
    {refs?.map((target, i) => <Card key={i} target={target} />)}
  </div>
));

/** 送る文を書く欄。 */
function Compose() {
  const [text, setText] = useState("");
  const send = useSend();
  const submit = () =>
    text.trim() && !send.isPending &&
    send.mutate({ text }, { onSuccess: () => setText("") });
  return (
    <div className="compose">
      <Failure error={send.error} />
      <VscodeTextarea
        rows={3}
        placeholder="やりたいことを書いてください(Enter で送信、Shift+Enter で改行)"
        value={text}
        onInput={(e) => setText((e.target as HTMLTextAreaElement).value)}
        onKeyDown={(e) => {
          if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
            e.preventDefault();
            submit();
          }
        }}
      />
      <VscodeButton disabled={send.isPending} onClick={submit}>
        <Icon name="send" slot="content-before" /> 送る
      </VscodeButton>
    </div>
  );
}

/** コーディネーターとの、ただ 1 本の会話。頼む・承認する・結果を受け取るはここで済む。 */
export function Chat({ side = false }: { side?: boolean }) {
  const { data: messages = [], error } = useQuery({
    queryKey: ["chat"],
    queryFn: () => api<ChatMessage[]>("/chat"),
  });
  const end = useRef<HTMLDivElement>(null);
  useEffect(() => {
    end.current?.scrollIntoView();
  }, [messages.length]);
  return (
    <section
      className={side ? "chat side" : "chat"}
      aria-label="コーディネーター"
    >
      <h2>コーディネーター</h2>
      <div className="messages">
        {messages.map((m, i) => <Message key={i} {...m} />)}
        <Failure error={error} />
        {messages.length === 0 && !error && (
          <p className="empty">
            やりたいことを書いてください。コーディネーターがタスクにして、承認を頼みます。
          </p>
        )}
        <div ref={end} />
      </div>
      <Compose />
    </section>
  );
}
