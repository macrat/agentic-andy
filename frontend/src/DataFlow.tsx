// 読むもの・送り先と送るもの・秘密情報・送信の上限を示す。前のバージョンを渡すと、変わったところを目立たせる。
import type { Read, Report, SecretUse, Trigger } from "./api";
import { endpoint, perLabel, triggerText } from "./labels";

const readKey = (r: Read) => `${r.source}\u0000${r.type}`;
const sendKey = (dest: string, type: string, sources?: string[]) => `${dest}\u0000${type}\u0000${(sources ?? []).join(",")}`;
const secretKey = (s: SecretUse) => `${s.origin} ${s.name}`;

// lists は、前のバージョンのアプリが保存した結果(空の一覧が null)を、空の一覧にそろえる。
const lists = (r: Report): Report => ({
  ...r, reads: r.reads ?? [], sends: (r.sends ?? []).map((s) => ({ ...s, data: s.data ?? [] })), secrets: r.secrets ?? [], limits: r.limits ?? [],
});

export function DataFlow(props: { report: Report; previous?: Report; triggers?: Trigger[] }) {
  const report = lists(props.report), previous = props.previous && lists(props.previous), triggers = props.triggers;
  const triggerList = triggers && triggers.length > 0 && (
    <section>
      <h4><i class="codicon codicon-clock" /> 起動のきっかけ</h4>
      {triggers.map((t, i) => <div class="df-row" key={i}>{triggerText(t)}</div>)}
    </section>
  );
  // エラーのあるシナリオは途中までしか確かめていないので、読むもの・送るものを「なし」と取り違えないよう示さない
  // (起動のきっかけはシナリオによらないので示す)。
  if (report.errors?.length) {
    return (
      <div class="dataflow">
        <section class="muted">シナリオのエラーを直すと、読むもの・送るものを示します。</section>
        {triggerList}
      </div>
    );
  }
  const prevReads = new Set(previous?.reads.map(readKey));
  const prevSends = new Set(previous?.sends.flatMap((s) => s.data.map((d) => sendKey(s.dest, d.type, d.sources))));
  const prevSecrets = new Set(previous?.secrets.map(secretKey));
  const changed = (old: Set<string>, key: string) => previous !== undefined && !old.has(key);
  const { reads, sends } = report;
  return (
    <div class="dataflow">
      <section>
        <h4><i class="codicon codicon-arrow-down" /> 読むもの</h4>
        {reads.length === 0 && <div class="muted">なし</div>}
        {reads.map((r) => (
          <div key={readKey(r)} class={`df-row${changed(prevReads, readKey(r)) ? " changed" : ""}`}>
            <span class="df-endpoint">{endpoint(r.source)}</span><code class="df-type">{r.type}</code>
          </div>
        ))}
      </section>
      <section>
        <h4><i class="codicon codicon-arrow-up" /> 送り先と送るもの</h4>
        {sends.length === 0 && <div class="muted">なし</div>}
        {sends.map((s) => (
          <div key={s.dest} class="df-send">
            <div class="df-endpoint">{endpoint(s.dest)}</div>
            {s.data.map((d) => (
              <div key={sendKey(s.dest, d.type, d.sources)} class={`df-row df-data${changed(prevSends, sendKey(s.dest, d.type, d.sources)) ? " changed" : ""}`}>
                <code class="df-type">{d.type}</code>
                <span class="muted">出どころ: {d.sources?.length ? d.sources.map(endpoint).join("、") : "シナリオに書いた値"}</span>
              </div>
            ))}
          </div>
        ))}
      </section>
      {report.secrets.length > 0 && (
        <section>
          <h4><i class="codicon codicon-key" /> 使う秘密情報</h4>
          {report.secrets.map((s) => (
            <div key={secretKey(s)} class={`df-row${changed(prevSecrets, secretKey(s)) ? " changed" : ""}`}>{s.origin} の「{s.name}」</div>
          ))}
        </section>
      )}
      {report.limits.length > 0 && (
        <section>
          <h4><i class="codicon codicon-dashboard" /> 送信の上限</h4>
          {report.limits.map((l, i) => <div class="df-row" key={i}>ステップ {l.step}({l.op}): {perLabel[l.per] ?? l.per}に {l.max} 件まで</div>)}
        </section>
      )}
      {triggerList}
    </div>
  );
}
