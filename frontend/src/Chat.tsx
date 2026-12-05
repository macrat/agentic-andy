import { VscodeButton, VscodeTextarea } from "@vscode-elements/react-elements";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { memo, useEffect, useRef, useState } from "react";
import Markdown from "react-markdown";
import { Link } from "wouter";
import {
  api,
  base64,
  type ChatMessage,
  pretty,
  type Ref,
  type Secret,
} from "./api.ts";
import { Artifacts } from "./Artifacts.tsx";
import { Approval } from "./Review.tsx";
import { SecretForm } from "./Settings.tsx";
import {
  runIcon,
  runLabel,
  useRun,
  useSecrets,
  useSetEnabled,
  useSkip,
  useTask,
  when,
} from "./queries.ts";
import { EnabledToggle, Failure, Icon, RunLink } from "./ui.tsx";

/** コーディネーターに話す。返ってきた会話で ["chat"] を置き換え、作ったり変えたりしたタスクを読み直す。 */
function useSend() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (
      { files = [], ...message }: { text: string; refs?: Ref[]; files?: File[] },
    ) =>
      api<ChatMessage[]>("/chat", "POST", {
        ...message,
        files: await Promise.all(
          files.map(async (f) => ({ name: f.name, content: await base64(f) })),
        ),
      }),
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

/** 実行の結果。失敗なら、直してもらうか、今回は見送るか、タスクを止めるかを選べる。 */
function RunCard({ id }: { id: string }) {
  const { data: run, error } = useRun(id);
  const send = useSend();
  const skip = useSkip(id);
  const stop = useSetEnabled(run?.task ?? "");
  if (error) return <Failure error={error} />;
  if (!run) return null;
  return (
    <>
      <div className="card-row">
        <Icon name={runIcon(run)} />
        <strong>{run.task}</strong>
        <span className="detail">
          {runLabel(run)} · {when(run.createdAt)}
        </span>
        <Link href={`/runs/${id}`}>詳しく見る</Link>
      </div>
      {run.state === "done" && <pre className="output">{pretty(run.output)}</pre>}
      {run.artifacts.length > 0 && <Artifacts artifacts={run.artifacts} />}
      {run.error && <p className="error">{run.error.message}</p>}
      {run.state === "failed" && (
        <>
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
            <VscodeButton secondary disabled={skip.isPending} onClick={() => skip.mutate()}>
              今回は見送る
            </VscodeButton>
            <VscodeButton secondary disabled={stop.isPending} onClick={() => stop.mutate(false)}>
              タスクを止める
            </VscodeButton>
          </div>
          <Failure error={send.error ?? skip.error ?? stop.error} />
        </>
      )}
    </>
  );
}

/** コーディネーターが頼んだ、タスクを消すかの確認。消すのは人だけで、消すと自動の起動も止まる。 */
function DeletionCard({ name }: { name: string }) {
  const client = useQueryClient();
  const { data: task, error } = useTask(name);
  const [declined, setDeclined] = useState(false);
  const remove = useMutation({
    mutationFn: () => api(`/tasks/${name}`, "DELETE"),
    onSuccess: () => client.invalidateQueries({ queryKey: ["tasks"] }),
  });
  if (remove.isSuccess || (error && !task)) {
    return (
      <div className="card-row">
        <Icon name="trash" />
        タスク {name} はありません(消しました)。
      </div>
    );
  }
  if (!task) return null;
  if (declined) {
    return (
      <div className="card-row">
        <Icon name="circle-slash" />
        タスク {name} は消さずに残しました。
      </div>
    );
  }
  return (
    <section className="approval" aria-label={`${name} を消すかの確認`}>
      <h2>
        <Icon name="trash" />
        タスク {name} を消しますか
      </h2>
      <p className="description">
        自動の起動も止まります。動いている実行と、これまでの実行の記録は残ります。
      </p>
      <div className="buttons">
        <VscodeButton disabled={remove.isPending} onClick={() => remove.mutate()}>
          消す
        </VscodeButton>
        <VscodeButton secondary disabled={remove.isPending} onClick={() => setDeclined(true)}>
          やめる
        </VscodeButton>
      </div>
      <Failure error={remove.error} />
    </section>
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
      {target.kind === "deletion" && <DeletionCard name={target.id} />}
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
const Message = memo((
  { role, text, refs, files, focused }: ChatMessage & { focused?: boolean },
) => (
  <div className={`message ${role}${focused ? " focused" : ""}`}>
    <div className="who">
      <Icon name={speakers[role].icon} />
      {speakers[role].label}
    </div>
    <div className="text">
      <Markdown>{text}</Markdown>
      {files && files.length > 0 && (
        <ul className="attachments" aria-label="添えたファイル">
          {files.map((f) => (
            <li key={f.run + f.name}>
              <Icon name="file" />
              <a href={`/api/runs/${f.run}/artifacts/${encodeURIComponent(f.name)}`} target="_blank">
                {f.name}
              </a>
            </li>
          ))}
        </ul>
      )}
    </div>
    {refs?.map((target, i) => <Card key={i} target={target} />)}
  </div>
));

/** 送る文を書く欄。ファイルを添えられる。 */
function Compose() {
  const [text, setText] = useState("");
  const [files, setFiles] = useState<File[]>([]);
  const input = useRef<HTMLInputElement>(null);
  const send = useSend();
  const submit = () =>
    (text.trim() || files.length) && !send.isPending &&
    send.mutate({ text, files }, {
      onSuccess: () => {
        setText("");
        setFiles([]);
      },
    });
  return (
    <div className="compose">
      <Failure error={send.error} />
      {files.length > 0 && (
        <ul className="attachments" aria-label="添えるファイル">
          {files.map((f, i) => (
            <li key={i}>
              <Icon name="file" />
              {f.name}
              <button
                type="button"
                className="link"
                aria-label={`${f.name} を外す`}
                onClick={() => setFiles(files.filter((_, j) => j !== i))}
              >
                <Icon name="close" />
              </button>
            </li>
          ))}
        </ul>
      )}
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
      <input
        ref={input}
        type="file"
        multiple
        hidden
        aria-label="添えるファイルを選ぶ"
        onChange={(e) => {
          setFiles([...files, ...(e.target.files ?? [])]);
          e.target.value = "";
        }}
      />
      <div className="buttons">
        <VscodeButton
          secondary
          title="ファイルを添える(PDF・画像・テキストなど)"
          disabled={send.isPending}
          onClick={() => input.current?.click()}
        >
          <Icon name="attach" slot="content-before" /> 添える
        </VscodeButton>
        <VscodeButton disabled={send.isPending} onClick={submit}>
          <Icon name="send" slot="content-before" /> 送る
        </VscodeButton>
      </div>
    </div>
  );
}

/**
 * コーディネーターとの、ただ 1 本の会話。頼む・承認する・結果を受け取るはここで済む。
 * focus を渡すと、それを指すいちばん新しい発言(OS の通知で知らせた失敗のカードなど)まで送って印を付ける。
 */
export function Chat(
  { side = false, focus }: { side?: boolean; focus?: Ref },
) {
  const { data: messages = [], error } = useQuery({
    queryKey: ["chat"],
    queryFn: () => api<ChatMessage[]>("/chat"),
  });
  const end = useRef<HTMLDivElement>(null);
  const focused = useRef<HTMLDivElement>(null);
  const target = focus
    ? messages.findLastIndex((m) =>
      m.refs?.some((r) => JSON.stringify(r) === JSON.stringify(focus))
    )
    : -1;
  useEffect(() => {
    (focused.current ?? end.current)?.scrollIntoView();
  }, [messages.length, target]);
  return (
    <section
      className={side ? "chat side" : "chat"}
      aria-label="コーディネーター"
    >
      <h2>コーディネーター</h2>
      <div className="messages">
        {messages.map((m, i) =>
          i === target
            ? (
              <div key={i} ref={focused}>
                <Message {...m} focused />
              </div>
            )
            : <Message key={i} {...m} />
        )}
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
