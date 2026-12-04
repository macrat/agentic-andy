import {
  VscodeButton,
  VscodeFormGroup,
  VscodeLabel,
  VscodeTextfield,
} from "@vscode-elements/react-elements";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api, type Secret, type Settings } from "./api.ts";
import { useSecrets, useSettings, useSettingsSchema } from "./queries.ts";
import { Failure, Header, Icon } from "./ui.tsx";

/** ラベル付きの入力欄。 */
function Field(
  { label, value, onChange, type = "text", placeholder }: {
    label: string;
    value: string;
    onChange: (value: string) => void;
    type?: "text" | "password" | "number";
    placeholder?: string;
  },
) {
  return (
    <VscodeFormGroup variant="vertical">
      <VscodeLabel>{label}</VscodeLabel>
      <VscodeTextfield
        type={type}
        aria-label={label}
        placeholder={placeholder}
        value={value}
        onInput={(e) => onChange((e.target as HTMLInputElement).value)}
      />
    </VscodeFormGroup>
  );
}

/**
 * 秘密情報の値を、入力先のオリジンと名前で OS のキーチェーンに置く。値は AI にもチャットにも渡らず、読み返せない。
 * fixed を渡すと、そのオリジンと名前の値だけを入れる(チャットの依頼や、登録済みのものの更新)。
 */
export function SecretForm({ fixed }: { fixed?: Secret }) {
  const client = useQueryClient();
  const [entry, setEntry] = useState({ origin: "", name: "", value: "" });
  const save = useMutation({
    mutationFn: (secret: Secret & { value: string }) =>
      api("/secrets", "PUT", secret),
    onSuccess: () => {
      setEntry({ origin: "", name: "", value: "" });
      client.invalidateQueries({ queryKey: ["secrets"] });
    },
  });
  const set = (key: keyof typeof entry) => (value: string) =>
    setEntry({ ...entry, [key]: value });
  return (
    <form
      className="form"
      onSubmit={(e) => {
        e.preventDefault();
        save.mutate({ ...entry, ...fixed });
      }}
    >
      {!fixed && (
        <>
          <Field
            label="入力先のオリジン"
            placeholder="https://example.com"
            value={entry.origin}
            onChange={set("origin")}
          />
          <Field label="名前" value={entry.name} onChange={set("name")} />
        </>
      )}
      <Field
        label={fixed ? `${fixed.origin} の ${fixed.name}` : "値"}
        type="password"
        value={entry.value}
        onChange={set("value")}
      />
      <VscodeButton type="submit" disabled={save.isPending}>
        登録する
      </VscodeButton>
      {save.isSuccess && <p>登録しました。</p>}
      <Failure error={save.error} />
    </form>
  );
}

/** 登録した秘密情報の一覧。値は出さず、入れ直すか消すだけ。 */
function Secrets() {
  const client = useQueryClient();
  const { data: secrets } = useSecrets();
  const [editing, setEditing] = useState<string>();
  const remove = useMutation({
    mutationFn: (secret: Secret) => api("/secrets", "DELETE", secret),
    onSettled: () => client.invalidateQueries({ queryKey: ["secrets"] }),
  });
  return (
    <section className="section">
      <h2>秘密情報</h2>
      <p className="description">
        パスワードや API キーは OS のキーチェーンに置き、登録したオリジンのサイトにだけ渡します。
      </p>
      {secrets?.length === 0 && <p className="empty">まだありません。</p>}
      {!!secrets?.length && (
        <table className="grid">
          <thead>
            <tr>
              <th>オリジン</th>
              <th>名前</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {secrets.map((s) => {
              const id = `${s.name}@${s.origin}`;
              return (
                <tr key={id}>
                  <td>
                    <code>{s.origin}</code>
                  </td>
                  <td>
                    <code>{s.name}</code>
                    {editing === id && <SecretForm fixed={s} />}
                  </td>
                  <td className="buttons">
                    <VscodeButton secondary onClick={() => setEditing(id)}>
                      入れ直す
                    </VscodeButton>
                    <VscodeButton
                      secondary
                      aria-label={`${s.origin} の ${s.name} を消す`}
                      onClick={() => remove.mutate(s)}
                    >
                      消す
                    </VscodeButton>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
      <Failure error={remove.error} />
      <h3>新しく登録する</h3>
      <SecretForm />
    </section>
  );
}

/**
 * プロバイダの種類と、公式の接続先。API キーは接続先のオリジンで引くので、接続先は設定に書く。
 */
const providers: Record<string, { label: string; endpoint: string }> = {
  anthropic: { label: "Anthropic", endpoint: "https://api.anthropic.com/" },
  openai: {
    label: "OpenAI(互換のサーバーを含む)",
    endpoint: "https://api.openai.com/v1/",
  },
  google: {
    label: "Google",
    endpoint: "https://generativelanguage.googleapis.com/",
  },
};
const apiKey = "api-key";

/**
 * コーディネーターとシナリオの LLM の接続先。API キーは接続先のオリジンで秘密情報に置き、設定にはその名前だけを書く。
 * ほかの設定は変えない。
 */
export function LlmForm({ settings }: { settings: Settings }) {
  const client = useQueryClient();
  const [provider = "anthropic", model = ""] =
    settings.llm?.model?.split(/\/(.*)/) ?? [];
  const existing = settings.llm?.providers?.[provider];
  const [form, setForm] = useState({
    type: existing?.type ?? provider,
    model,
    baseURL: existing?.baseURL ?? providers[provider]?.endpoint ?? "",
    key: "",
  });
  const set = (key: keyof typeof form) => (value: string) =>
    setForm({ ...form, [key]: value });
  const save = useMutation({
    mutationFn: async () => {
      const { type, baseURL, key } = form;
      if (key) {
        await api("/secrets", "PUT", { origin: baseURL, name: apiKey, value: key });
      }
      const keep = key || settings.llm?.providers?.[type]?.apiKey;
      const next: Settings = {
        ...settings,
        llm: {
          ...settings.llm,
          model: `${type}/${form.model}`,
          providers: {
            ...settings.llm?.providers,
            [type]: { type, baseURL, ...(keep && { apiKey: { $secret: apiKey } }) },
          },
        },
      };
      await api("/settings", "PUT", next);
      return next;
    },
    onSuccess: (next) => {
      client.setQueryData(["settings"], next);
      client.invalidateQueries({ queryKey: ["secrets"] });
    },
  });
  return (
    <form
      className="form"
      onSubmit={(e) => {
        e.preventDefault();
        save.mutate();
      }}
    >
      <VscodeFormGroup variant="vertical">
        <VscodeLabel>種類</VscodeLabel>
        <select
          aria-label="種類"
          value={form.type}
          onChange={(e) =>
            setForm({
              ...form,
              type: e.target.value,
              baseURL: providers[e.target.value].endpoint,
            })}
        >
          {Object.entries(providers).map(([type, { label }]) => (
            <option key={type} value={type}>{label}</option>
          ))}
        </select>
      </VscodeFormGroup>
      <Field
        label="モデル"
        placeholder="claude-sonnet-5-5"
        value={form.model}
        onChange={set("model")}
      />
      <Field
        label="接続先の URL"
        value={form.baseURL}
        onChange={set("baseURL")}
      />
      <Field
        label="API キー"
        type="password"
        placeholder={existing?.apiKey ? "登録済み(変えるときだけ入れる)" : ""}
        value={form.key}
        onChange={set("key")}
      />
      <VscodeButton type="submit" disabled={save.isPending || !form.model}>
        保存する
      </VscodeButton>
      {save.isSuccess && <p>保存しました。</p>}
      <Failure error={save.error} />
    </form>
  );
}

/** 残す日数の設定の節。既定値はサーバーの設定の JSON Schema にある。 */
const retention = [
  ["artifacts", "アーティファクトを残す日数"],
  ["runs", "実行の記録を残す日数"],
] as const;

/** アーティファクトと実行の記録を、何日で消すか。ほかの設定は変えない。 */
function Retention({ settings }: { settings: Settings }) {
  const client = useQueryClient();
  const schema = useSettingsSchema().data;
  const current = (section: string) => {
    const set = (settings[section] as { retentionDays?: number } | undefined)
      ?.retentionDays;
    const fallback = schema?.properties?.[section]?.properties?.retentionDays
      ?.default;
    return String(set ?? fallback ?? "");
  };
  const [days, setDays] = useState<Record<string, string>>({});
  const save = useMutation({
    mutationFn: async () => {
      const next: Settings = { ...settings };
      for (const [section] of retention) {
        const value = days[section];
        if (value === undefined) continue;
        next[section] = {
          ...(settings[section] as object),
          retentionDays: Number(value),
        };
      }
      await api("/settings", "PUT", next);
      return next;
    },
    onSuccess: (next) => {
      client.setQueryData(["settings"], next);
      setDays({});
    },
  });
  return (
    <form
      className="form"
      onSubmit={(e) => {
        e.preventDefault();
        save.mutate();
      }}
    >
      {retention.map(([section, label]) => (
        <Field
          key={section}
          label={label}
          type="number"
          value={days[section] ?? current(section)}
          onChange={(value) => setDays({ ...days, [section]: value })}
        />
      ))}
      <VscodeButton type="submit" disabled={save.isPending}>
        保存する
      </VscodeButton>
      {save.isSuccess && <p>保存しました。</p>}
      <Failure error={save.error} />
    </form>
  );
}

export function SettingsView() {
  const { data: settings, error } = useSettings();
  return (
    <>
      <Header icon="settings-gear" title="設定" />
      <div className="scroll">
        <Failure error={error} />
        {settings && (
          <section className="section">
            <h2>LLM の接続先</h2>
            <LlmForm settings={settings} />
          </section>
        )}
        <Secrets />
        {settings && (
          <section className="section">
            <h2>残す期間</h2>
            <p className="description">
              シナリオが残したファイル(アーティファクト)と実行の記録は、この日数を過ぎると消します。
            </p>
            <Retention settings={settings} />
          </section>
        )}
      </div>
    </>
  );
}

/** 初めて使うとき。コーディネーターは LLM がないと話せないので、チャットより先に接続先を入れてもらう。 */
export function Welcome({ settings }: { settings: Settings }) {
  return (
    <>
      <Header icon="rocket" title="はじめに" />
      <div className="scroll narrow">
        <p>
          Agentic Andy は、頼んだ作業をコーディネーター(AI)がタスクにして、決まった時刻に動かします。
          はじめに、コーディネーターが使う LLM の接続先を入れてください。
        </p>
        <p className="description">
          <Icon name="lock" /> API キーは OS のキーチェーンに置き、AI には渡しません。
        </p>
        <LlmForm settings={settings} />
      </div>
    </>
  );
}
