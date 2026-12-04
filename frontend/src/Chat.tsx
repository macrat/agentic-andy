import { VscodeButton, VscodeTextarea } from "@vscode-elements/react-elements";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { memo, useEffect, useRef, useState } from "react";
import Markdown from "react-markdown";
import { api, type ChatMessage } from "./api.ts";
import { Icon } from "./ui.tsx";

const speakers = {
  user: { icon: "account", label: "あなた" },
  assistant: { icon: "hubot", label: "コーディネーター" },
};

/** 打鍵のたびに会話全体の Markdown を描き直さないよう、発言ごとに覚えておく。 */
const Message = memo(({ role, text }: ChatMessage) => (
  <div className={`message ${role}`}>
    <div className="who">
      <Icon name={speakers[role].icon} />
      {speakers[role].label}
    </div>
    <div className="text">
      <Markdown>{text}</Markdown>
    </div>
  </div>
));

/** 送る文を書く欄。返ってきた会話で ["chat"] を置き換える。 */
function Compose() {
  const client = useQueryClient();
  const [text, setText] = useState("");
  const send = useMutation({
    mutationFn: (text: string) => api<ChatMessage[]>("/chat", "POST", { text }),
    onSuccess: (messages) => {
      client.setQueryData(["chat"], messages);
      // コーディネーターが下書きを作ったかもしれない
      client.invalidateQueries({ queryKey: ["drafts"] });
      setText("");
    },
  });
  const submit = () => text.trim() && !send.isPending && send.mutate(text);
  return (
    <div className="compose">
      {send.error && <p className="error">{send.error.message}</p>}
      <VscodeTextarea
        rows={3}
        placeholder="メッセージ(Enter で送信、Shift+Enter で改行)"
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

/** コーディネーターとの、ただ 1 本の会話。 */
export function Chat() {
  const { data: messages = [], error } = useQuery({
    queryKey: ["chat"],
    queryFn: () => api<ChatMessage[]>("/chat"),
  });
  const end = useRef<HTMLDivElement>(null);
  useEffect(() => {
    end.current?.scrollIntoView();
  }, [messages.length]);
  return (
    <aside className="chat" aria-label="コーディネーター">
      <h2>コーディネーター</h2>
      <div className="messages">
        {messages.map((m, i) => <Message key={i} {...m} />)}
        {error && <p className="error">{error.message}</p>}
        {messages.length === 0 && !error && (
          <p className="empty">
            やりたいことを書くと、コーディネーターがシナリオを作ります。
          </p>
        )}
        <div ref={end} />
      </div>
      <Compose />
    </aside>
  );
}
