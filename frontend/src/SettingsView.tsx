import {
  VscodeButton,
  VscodeFormGroup,
  VscodeLabel,
  VscodeTextfield,
} from "@vscode-elements/react-elements";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api, pretty, problemsOf } from "./api.ts";
import { JsonEditor } from "./JsonEditor.tsx";
import { useJsonDocument } from "./document.ts";
import { Icon, Problems } from "./ui.tsx";

const fields = [
  ["origin", "入力先のオリジン(例: https://example.com)", "text"],
  ["name", "名前", "text"],
  ["value", "値", "password"],
] as const;
const empty = { origin: "", name: "", value: "" };

/** 秘密情報を、入力先のオリジンと名前で保管庫に置く。値は読み返せない。 */
function Secrets() {
  const [entry, setEntry] = useState(empty);
  const save = useMutation({
    mutationFn: (entry: typeof empty) => api("/secrets", "PUT", entry),
    onSuccess: () => setEntry(empty),
  });
  return (
    <div className="section">
      <h2>秘密情報</h2>
      {fields.map(([key, label, type]) => (
        <VscodeFormGroup key={key} variant="vertical">
          <VscodeLabel>{label}</VscodeLabel>
          <VscodeTextfield
            type={type}
            aria-label={label}
            value={entry[key]}
            onInput={(e) =>
              setEntry({
                ...entry,
                [key]: (e.target as HTMLInputElement).value,
              })}
          />
        </VscodeFormGroup>
      ))}
      <VscodeButton disabled={save.isPending} onClick={() => save.mutate(entry)}>
        登録する
      </VscodeButton>
      {save.isSuccess && (
        <p>
          {save.variables.origin} の {save.variables.name} を登録しました。
        </p>
      )}
      {save.error && <Problems problems={problemsOf(save.error)} />}
    </div>
  );
}

/** モデルや MCP サーバーなどの設定。保存で返った誤りはエディターの該当位置に出す。 */
function Settings() {
  const client = useQueryClient();
  const { data, error } = useQuery({
    queryKey: ["settings"],
    queryFn: () => api<unknown>("/settings"),
  });
  const document = useJsonDocument(pretty(data));
  if (error) return <div className="banner error">{error.message}</div>;
  if (data === undefined) return null;
  const save = () =>
    document.submit(async (settings) => {
      await api("/settings", "PUT", settings);
      client.setQueryData(["settings"], settings);
    }).catch(() => {});
  return (
    <div className="section">
      <h2>設定</h2>
      <div className="settings-editor">
        <JsonEditor path="settings.json" {...document.editor} />
      </div>
      <Problems problems={document.problems} onSelect={document.reveal} />
      <p>
        <VscodeButton
          disabled={!document.dirty || document.pending}
          onClick={save}
        >
          保存する
        </VscodeButton>
      </p>
    </div>
  );
}

export function SettingsView() {
  return (
    <>
      <header className="header">
        <Icon name="settings-gear" />
        <h1>設定</h1>
      </header>
      <div className="scroll">
        <Settings />
        <Secrets />
      </div>
    </>
  );
}
