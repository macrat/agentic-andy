// 設定と初回セットアップ。API キーと秘密情報の値は入力できるが、表示はしない。
import { Fragment } from "preact";
import { useEffect, useState } from "preact/hooks";
import { api, errorText, useAction, useLive, type Connection, type Settings as S } from "./api";

const providerLabel: Record<string, string> = {
  openai: "OpenAI", anthropic: "Anthropic", google: "Google", "openai-compatible": "OpenAI 互換(Local LLM など)", typesafe: "TypeSafe AI(Jev)",
};

export function Settings() {
  const [settings, loadError, reload] = useLive(() => api.settings(), ["settings"]);
  const [draft, setDraft] = useState<S>();
  // keys は入力中の API キー。接続先の行ごとに持つ(名前は入力の途中で変わるため)。
  const [keys, setKeys] = useState<string[]>([]);
  // resync は、保存したので、次に読み直した設定を下書きにすること(読み直せなければ、保存した下書きのまま)。
  const [resync, setResync] = useState(false);
  const [msg, setMsg] = useState<string>();
  const [error, setError] = useState<string>();
  // 保存では接続先につながるかを確かめるので時間がかかる。その間は保存し直させない。
  const [saving, setSaving] = useState(false);
  useEffect(() => {
    if (settings && (!draft || resync)) {
      setDraft(settings);
      setResync(false);
    }
  }, [settings]);
  if (!draft) return <div class="page">{loadError && <div class="error-text">{loadError}</div>}</div>;
  const save = () => {
    setSaving(true);
    setMsg(undefined);
    setError(undefined);
    // 失敗しても、保存できたもの(API キーなど)があるかもしれないので読み直す。入力は、直して保存し直せるよう残す。
    const byName = Object.fromEntries(draft.connections.flatMap((c, i) => (keys[i] ? [[c.name, keys[i]]] : [])));
    api.saveSettings(draft, byName).then(() => { setKeys([]); setResync(true); setMsg("保存しました"); }, (e) => setError(errorText(e)))
      .finally(() => { setSaving(false); reload(); });
  };
  // API キーを保存してあるかは、入力中の下書きではなく、最後に読んだ設定で示す。
  const saved = settings ?? draft;
  return (
    <div class="page settings">
      <h2>設定</h2>
      {loadError && <div class="error-text">{loadError}</div>}
      {saved.problem && <div class="error-text">{saved.problem}</div>}
      {/* 保存では接続先を確かめるので時間がかかる。その間の入力は保存のあとで消えるので、入力させない。 */}
      <fieldset class="plain" disabled={saving}>
      <h3>LLM の接続先</h3>
      <Connections s={draft} saved={saved} keys={keys} onChange={(d, k) => { setDraft(d); setKeys(k); }} />
      <h3>使う LLM</h3>
      <div class="form">
        <label>コーディネーター<ModelInput s={draft} value={draft.coordinator} onChange={(coordinator) => setDraft({ ...draft, coordinator })} /></label>
        <label>エラー調査<ModelInput s={draft} value={draft.investigator} placeholder="空ならコーディネーターと同じ" onChange={(investigator) => setDraft({ ...draft, investigator })} /></label>
      </div>
      <h3>残す期間</h3>
      <div class="form">
        <label>アーティファクト<span><input type="number" min={1} value={draft.artifactDays} onInput={(e) => setDraft({ ...draft, artifactDays: +(e.target as HTMLInputElement).value })} /> 日</span></label>
        <label>実行記録<span><input type="number" min={1} value={draft.runDays} onInput={(e) => setDraft({ ...draft, runDays: +(e.target as HTMLInputElement).value })} /> 日</span></label>
      </div>
      </fieldset>
      <div class="row">
        <button class="primary" onClick={save} disabled={saving}>{saving ? "接続を確かめています…" : "保存"}</button>
        {msg && <span class="muted">{msg}</span>}
        {error && <span class="error-text">{error}</span>}
      </div>
      <h3>秘密情報</h3>
      <Secrets />
    </div>
  );
}

function ModelInput({ s, value, placeholder, onChange }: { s: S; value: string; placeholder?: string; onChange: (v: string) => void }) {
  const [conn, model] = value.includes("/") ? [value.slice(0, value.indexOf("/")), value.slice(value.indexOf("/") + 1)] : ["", ""];
  const llms = s.connections.filter((c) => s.llmProviders.includes(c.provider));
  return (
    <span class="row">
      <select value={conn} onChange={(e) => { const c = (e.target as HTMLSelectElement).value; onChange(c ? `${c}/${model}` : ""); }}>
        <option value="">{placeholder ?? "選んでください"}</option>
        {llms.map((c) => <option key={c.name} value={c.name}>{c.name}</option>)}
      </select>
      <input value={model} placeholder="モデル名" disabled={!conn} onInput={(e) => onChange(`${conn}/${(e.target as HTMLInputElement).value}`)} />
    </span>
  );
}

function Connections({ s, saved, keys, onChange }: { s: S; saved: S; keys: string[]; onChange: (s: S, keys: string[]) => void }) {
  const set = (i: number, c: Connection) => onChange({ ...s, connections: s.connections.map((x, j) => (j === i ? c : x)) }, keys);
  const setKey = (i: number, k: string) => { const next = [...keys]; next[i] = k; onChange(s, next); };
  return (
    <div class="connections">
      {s.connections.map((c, i) => (<Fragment key={i}>
        <div class="connection">
          <input value={c.name} placeholder="名前" onInput={(e) => set(i, { ...c, name: (e.target as HTMLInputElement).value })} />
          <select value={c.provider} onChange={(e) => set(i, { ...c, provider: (e.target as HTMLSelectElement).value })}>
            {s.providers.map((p) => <option key={p} value={p}>{providerLabel[p] ?? p}</option>)}
          </select>
          <input value={c.baseUrl ?? ""} placeholder={c.provider === "openai-compatible" ? "URL(例: http://localhost:11434/v1)" : "URL(空なら公式)"}
            onInput={(e) => set(i, { ...c, baseUrl: (e.target as HTMLInputElement).value || undefined })} />
          <input type="password" autocomplete="off" value={keys[i] ?? ""} placeholder={saved.keys[c.name] ? "API キー(保存済み。変えるときだけ入力)" : "API キー"}
            onInput={(e) => setKey(i, (e.target as HTMLInputElement).value)} />
          <button title="削除" onClick={() => onChange({ ...s, connections: s.connections.filter((_, j) => j !== i) }, keys.filter((_, j) => j !== i))}><i class="codicon codicon-trash" /></button>
        </div>
        {saved.keyErrors?.[c.name] && <div class="error-text">API キーを確かめられません: {saved.keyErrors[c.name]}</div>}
      </Fragment>))}
      <button class="link" onClick={() => onChange({ ...s, connections: [...s.connections, { name: "", provider: "openai" }] }, keys)}><i class="codicon codicon-add" /> 接続先を足す</button>
    </div>
  );
}

function Secrets() {
  const [list] = useLive(() => api.secrets(), ["settings"]);
  const [form, setForm] = useState({ origin: "", name: "", value: "" });
  const [editing, setEditing] = useState<string>();
  const [error, , act] = useAction();
  return (
    <div class="secrets">
      <table>
        <tbody>
          {list?.length === 0 && <tr><td class="muted">なし</td></tr>}
          {list?.map((s) => {
            const key = s.origin + " " + s.name;
            return (
              <tr key={key}>
                <td>{s.origin}</td><td>{s.name}</td>
                <td>
                  {editing === key ? (
                    <form class="row" onSubmit={(e) => { e.preventDefault(); act(() => api.setSecret(s.origin, s.name, form.value).then(() => { setEditing(undefined); setForm({ origin: "", name: "", value: "" }); })); }}>
                      <input type="password" autocomplete="off" placeholder="新しい値" value={form.value} onInput={(e) => setForm({ ...form, value: (e.target as HTMLInputElement).value })} />
                      <button class="primary" disabled={!form.value}>更新</button>
                      <button type="button" onClick={() => setEditing(undefined)}>キャンセル</button>
                    </form>
                  ) : (
                    <span class="row">
                      <button onClick={() => { setEditing(key); setForm({ origin: "", name: "", value: "" }); }}>値を変える</button>
                      <button title="削除" onClick={() => act(() => api.deleteSecret(s.origin, s.name))}><i class="codicon codicon-trash" /></button>
                    </span>
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      <form class="row" onSubmit={(e) => { e.preventDefault(); act(() => api.setSecret(form.origin, form.name, form.value).then(() => setForm({ origin: "", name: "", value: "" }))); }}>
        <input placeholder="オリジン(https://example.com)" value={editing ? "" : form.origin} onInput={(e) => setForm({ ...form, origin: (e.target as HTMLInputElement).value })} />
        <input placeholder="名前(例: password)" value={editing ? "" : form.name} onInput={(e) => setForm({ ...form, name: (e.target as HTMLInputElement).value })} />
        <input type="password" autocomplete="off" placeholder="値" value={editing ? "" : form.value} onInput={(e) => setForm({ ...form, value: (e.target as HTMLInputElement).value })} />
        <button disabled={!!editing || !form.origin || !form.name || !form.value}>追加</button>
      </form>
      {error && <div class="error-text">{error}</div>}
    </div>
  );
}

// Setup は初回セットアップ。LLM の接続先と API キーを入れると、チャットへ進む。
// saved は設定が保存済みか(保存できたがつながらなかったときは、直すかこのまま進むかを選べる)。
export function Setup({ saved, onDone }: { saved: boolean; onDone: () => void }) {
  const [settings] = useLive(() => api.settings(), ["settings"]);
  const [provider, setProvider] = useState("openai");
  const [baseUrl, setBaseUrl] = useState("");
  const [key, setKey] = useState("");
  const [model, setModel] = useState("");
  const [error, busy, act] = useAction();
  const submit = async (e: Event) => {
    e.preventDefault();
    const ok = await act(async () => {
      const s = settings ?? await api.settings();
      const name = provider;
      const connections = [...s.connections.filter((c) => c.name !== name), { name, provider, baseUrl: baseUrl || undefined }];
      await api.saveSettings({ ...s, connections, coordinator: `${name}/${model}` }, key ? { [name]: key } : {});
    });
    if (ok) onDone();
  };
  return (
    <div class="setup">
      <form class="setup-box" onSubmit={submit}>
        <h1><i class="codicon codicon-hubot" /> Agentic Andy</h1>
        <p>はじめに、コーディネーターが使う LLM の接続先を入れてください。あとから設定で変えられます。</p>
        <label>接続先
          <select value={provider} onChange={(e) => setProvider((e.target as HTMLSelectElement).value)}>
            {(settings?.llmProviders ?? [provider]).map((p) => <option key={p} value={p}>{providerLabel[p] ?? p}</option>)}
          </select>
        </label>
        {provider === "openai-compatible" && (
          <label>URL<input value={baseUrl} required placeholder="http://localhost:11434/v1" onInput={(e) => setBaseUrl((e.target as HTMLInputElement).value)} /></label>
        )}
        <label>API キー<input type="password" autocomplete="off" value={key} required={provider !== "openai-compatible"} onInput={(e) => setKey((e.target as HTMLInputElement).value)} /></label>
        <label>モデル<input value={model} required placeholder="接続先のモデル ID" onInput={(e) => setModel((e.target as HTMLInputElement).value)} /></label>
        {error && <div class="error-text">{error}</div>}
        <button class="primary" disabled={busy}>{busy ? "接続を確かめています…" : "始める"}</button>
        {error && saved && <button type="button" onClick={onDone}>このまま進む</button>}
      </form>
    </div>
  );
}
