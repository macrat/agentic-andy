// 画面に出す言葉と印。
import type { Investigation as Inv, RunStatus, RunView, Trigger } from "./api";

// endpoint は読み先・送り先の名前を、利用者に分かる言葉にする。
export function endpoint(name: string): string {
  const [kind, ...rest] = name.split(":");
  const r = rest.join(":");
  switch (kind) {
    case "llm": return `LLM(接続 ${r})`;
    case "mcp": return `MCP サーバー ${r}`;
    case "folder": return `監視フォルダ ${r}`;
    case "secret": return `秘密情報 ${r}`;
  }
  return ({
    store: "データストア", artifact: "アーティファクト", chat: "チャット", trigger: "起動のきっかけ", jev: "Jev(TypeSafe AI)",
  } as Record<string, string>)[name] ?? name;
}

export const statusLabel: Record<RunStatus, string> = {
  running: "実行中", waiting: "待機中", succeeded: "成功", failed: "失敗", canceled: "中止",
};

const statusIcon: Record<RunStatus, string> = {
  running: "sync codicon-modifier-spin", waiting: "watch", succeeded: "pass", failed: "error", canceled: "circle-slash",
};

export const perLabel: Record<string, string> = { hour: "1 時間", day: "1 日", week: "1 週間" };

const dow = ["日", "月", "火", "水", "木", "金", "土"];

// cron は 5 項目の cron を、よくある形なら言葉にする。
export function cronText(cron: string): string {
  const f = cron.trim().split(/\s+/);
  if (f.length !== 5) return cron;
  const [m, h, dom, mon, wd] = f;
  const num = (s: string) => /^\d+$/.test(s);
  if (!num(m) || !num(h) || mon !== "*") return `cron ${cron}`;
  const time = `${h}:${m.padStart(2, "0")}`;
  if (dom === "*" && wd === "*") return `毎日 ${time}`;
  if (dom === "*" && /^[0-6](,[0-6])*$/.test(wd)) return `毎週 ${wd.split(",").map((d) => dow[+d]).join("・")}曜 ${time}`;
  if (dom === "*" && wd === "1-5") return `平日 ${time}`;
  if (num(dom) && wd === "*") return `毎月 ${dom} 日 ${time}`;
  return `cron ${cron}`;
}

export function triggerText(t: Trigger): string {
  return t.type === "schedule" ? cronText(t.cron ?? "") : `監視フォルダ ${t.folder}${t.pattern ? `(${t.pattern})` : ""}`;
}

export function timeText(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  const now = new Date();
  const same = d.toDateString() === now.toDateString();
  return same
    ? d.toLocaleTimeString("ja-JP", { hour: "2-digit", minute: "2-digit" })
    : d.toLocaleString("ja-JP", { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" });
}

export const authorLabel = { human: "人", ai: "AI", import: "インポート" } as const;

const triggerTypeLabel: Record<string, string> = { schedule: "スケジュール", folder: "監視フォルダ", manual: "手動", oneshot: "単発実行", probe: "調査" };

export function triggerKind(trigger?: Record<string, unknown>): string {
  const t = String(trigger?.type ?? "");
  return triggerTypeLabel[t] ?? t;
}

// StatusIcon は実行の結果の印。
export function StatusIcon({ status, title }: { status: RunStatus; title?: string }) {
  return <i class={`codicon codicon-${statusIcon[status]} st-${status}`} title={title} />;
}

export function Investigation({ inv }: { inv: Inv }) {
  // 調べられなかったときは、原因を推定していないので、実行のエラーをそのまま示す。
  if (inv.unavailable) {
    return (
      <div class="investigation">
        <div><b>エラー</b>: {inv.cause}</div>
        <div><b>原因を調べられませんでした</b>: {inv.unavailable}</div>
      </div>
    );
  }
  return (
    <div class="investigation">
      <div><b>推定した原因</b>(確度 {inv.confidence}): {inv.cause}</div>
      {inv.fix && <div><b>直し方の案</b>: {inv.fix}</div>}
    </div>
  );
}

// SentList は、実行がすでに外へ送ったもの(送ったか分からないものも含む)。
// inline なら、ないときの「なし」を見出しの横に並べる。
export function SentList({ run, inline }: { run: RunView; inline?: boolean }) {
  const sent = run.events.filter((e) => e.kind === "sent" || e.kind === "uncertain");
  if (sent.length === 0) return inline ? <span class="muted"> なし</span> : <div class="muted">なし</div>;
  return (
    <ul>
      {sent.map((e) => (
        <li key={e.seq}><code>{e.step}</code> {e.message}{e.kind === "uncertain" ? "(途中で止まったため送信済みとみなしました)" : ""}</li>
      ))}
    </ul>
  );
}
