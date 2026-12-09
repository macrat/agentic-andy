// 画面から Go(internal/gui.Service)を呼ぶ。秘密情報と API キーの値は渡すだけで、受け取ることはない。
import { Call, Events } from "@wailsio/runtime";
import { useCallback, useEffect, useRef, useState } from "preact/hooks";

export type Problem = { step?: string; message: string };
export type Value = { type: string; sources?: string[] };
export type Read = { source: string; type: string };
export type SecretUse = { origin: string; name: string };
export type Report = {
  errors?: Problem[];
  reads: Read[];
  sends: { dest: string; data: Value[] }[];
  secrets: SecretUse[];
  limits: { step: string; op: string; max: number; per: string }[];
  output: string;
};
export type TaskSpec = { title: string; description: string; scenario: Scenario; triggers: Trigger[]; browserVisible: boolean };
export type Trigger = { type: "schedule" | "folder"; cron?: string; folder?: string; pattern?: string };
export type Task = {
  id: string; title: string; description: string; enabled: boolean; browserVisible: boolean;
  activeVersion: number; createdAt: string; updatedAt: string;
};
export type Version = {
  taskId: string; version: number; scenario: Scenario; triggers: Trigger[]; report: Report;
  author: "human" | "ai" | "import"; status: string; createdAt: string; problem?: string;
};
export type Run = {
  id: string; taskId?: string; version?: number; trigger: Record<string, unknown>; status: RunStatus;
  output?: unknown; errorStep?: string; error?: string; waitUntil?: string; investigation?: Investigation;
  decision?: string; startedAt: string; endedAt?: string; scenario?: Scenario;
};
export type RunStatus = "running" | "waiting" | "succeeded" | "failed" | "canceled";
export type Investigation = { cause: string; confidence: string; fix: string; unavailable?: string };
export type RunEvent = { seq: number; at: string; step: string; kind: string; message: string; data?: unknown };
export type RunView = Run & { taskTitle?: string; events: RunEvent[]; canResume: boolean; canCancel: boolean; awaitingDecision: boolean };
export type TaskProgress = { nextRun?: string; running: number; waiting: string[] };
export type TaskView = Task & TaskProgress & { active?: Version; pending?: Version; approval?: string; lastRun?: Run };
export type TaskRow = Task & TaskProgress & { triggers: Trigger[]; pending: boolean; lastStatus?: RunStatus; problem?: string };
export type ChatMessage = {
  id: number; at: string; role: "user" | "coordinator"; text: string;
  cardKind?: "approval" | "secret" | "failure"; cardRef?: string; attachments?: string[]; problem?: string;
};
export type Approval = {
  id: string; kind: "task" | "delete" | "disable" | "oneshot"; taskId?: string;
  status: "pending" | "approved" | "rejected" | "superseded"; createdAt: string; task?: Task;
  // version は承認するバージョン、previous はいま動いているバージョン。
  version?: Version; previous?: Version; oneShot?: { scenario: Scenario; report: Report; purpose: string }; problem?: string;
  deciding?: boolean;
};
export type SecretRef = { origin: string; name: string };
export type SecretRequest = SecretRef & { id: string; reason: string; done: boolean };
export type Connection = { name: string; provider: string; baseUrl?: string };
export type Settings = {
  connections: Connection[]; coordinator: string; investigator: string; artifactDays: number;
  runDays: number; keys: Record<string, boolean>; keyErrors?: Record<string, string>;
  // providers は接続先に選べるもの、llmProviders はそのうち LLM のもの(コーディネーターなどに選べる)。
  providers: string[]; llmProviders: string[];
  // problem は、保存した設定を読めないときのエラー(そのときは、保存し直せるよう、まだ保存していないときの設定が入る)。
  problem?: string;
};
// settingsProblem は、設定を読めないときのエラー(設定画面で保存し直せば直る)。
export type State = { setupNeeded: boolean; paused: boolean; thinking: boolean; settingsProblem?: string };
export type SaveTaskResult = { task?: Task; approval?: string; problems?: Report };
export type Attachment = { name: string; data: string }; // data は base64

// シナリオの JSON。
export type Step = {
  id: string; note?: string; set?: Record<string, string>; if?: string; then?: Step[]; else?: Step[];
  for?: string; in?: string; while?: string; do?: Step[]; break?: boolean; call?: string;
  op?: string; args?: Record<string, unknown>; with?: Record<string, string>; as?: string;
  limit?: { max: number; per: string }; return?: string; fail?: string;
};
export type Scenario = {
  mcp?: Record<string, unknown>; functions?: Record<string, { params?: string[]; steps: Step[] }>;
  steps: Step[]; output?: string;
};

const service = "github.com/macrat/agentic-andy/internal/gui.Service.";

// call は Go のメソッドを呼ぶ。テストでは window.__andy に差し替えた実装を呼ぶ。
function call<T>(method: string, ...args: unknown[]): Promise<T> {
  const mock = (window as unknown as { __andy?: Record<string, (...a: unknown[]) => unknown> }).__andy;
  if (mock) return new Promise<T>((resolve) => resolve(mock[method](...args) as T));
  return Call.ByName(service + method, ...args) as Promise<T>;
}

export const api = {
  state: () => call<State>("State"),
  settings: () => call<Settings>("Settings"),
  saveSettings: (s: Omit<Settings, "keys" | "providers" | "llmProviders" | "problem">, keys: Record<string, string>) => call<void>("SaveSettings", s, keys),
  setPaused: (p: boolean) => call<void>("SetPaused", p),
  alerts: () => call<string[]>("Alerts"),
  dismissAlerts: (texts: string[]) => call<void>("DismissAlerts", texts),
  secrets: () => call<SecretRef[]>("Secrets"),
  setSecret: (origin: string, name: string, value: string) => call<void>("SetSecret", origin, name, value),
  deleteSecret: (origin: string, name: string) => call<void>("DeleteSecret", origin, name),
  tasks: () => call<TaskRow[]>("Tasks"),
  task: (id: string) => call<TaskView>("Task", id),
  check: (scenario: Scenario, triggers: Trigger[]) => call<Report>("Check", scenario, triggers),
  saveTask: (id: string, spec: TaskSpec) => call<SaveTaskResult>("SaveTask", id, spec),
  setEnabled: (id: string, enabled: boolean) => call<void>("SetEnabled", id, enabled),
  deleteTask: (id: string) => call<void>("DeleteTask", id),
  runTask: (id: string) => call<Run>("RunTask", id),
  exportTask: (id: string) => call<boolean>("ExportTask", id),
  importTask: () => call<SaveTaskResult | null>("ImportTask"),
  runs: (taskId: string, limit: number) => call<Run[]>("Runs", taskId, limit),
  run: (id: string) => call<RunView>("Run", id),
  cancelRun: (id: string) => call<void>("CancelRun", id),
  resumeRun: (id: string) => call<void>("ResumeRun", id),
  runEvents: (id: string, after: number) => call<RunEvent[]>("RunEvents", id, after),
  chat: (before: number) => call<ChatMessage[]>("Chat", before),
  // chatSeen は、画面で見たチャットの最後の発言(データフォルダごと)。
  chatSeen: () => call<number>("ChatSeen"),
  setChatSeen: (id: number) => call<void>("SetChatSeen", id),
  sendChat: (text: string, files: Attachment[]) => call<void>("SendChat", text, files),
  approval: (id: string) => call<Approval>("Approval", id),
  // edited は、単発実行の承認でカードの上で直したシナリオ。
  decide: (id: string, decision: string, edited?: Scenario) => call<void>("Decide", id, decision, edited ?? null),
  decideFailure: (runId: string, decision: string) => call<void>("DecideFailure", runId, decision),
  secretRequest: (id: string) => call<SecretRequest>("SecretRequest", id),
  submitSecret: (id: string, value: string) => call<void>("SubmitSecret", id, value),
  saveArtifact: (name: string) => call<boolean>("SaveArtifact", name),
};

type Topic = "tasks" | "runs" | "runlog" | "chat" | "settings" | "thinking" | "alerts";
type Listener = (topic: Topic, data: unknown) => void;
const listeners = new Set<Listener>();

// Go の変化の知らせを受け取る。テストでは window.__andyEmit で送る。
(window as unknown as { __andyEmit: Listener }).__andyEmit = (topic, data) => listeners.forEach((l) => l(topic, data));
if (!(window as unknown as { __andy?: unknown }).__andy) {
  Events.On("andy", (e: { data: { topic: Topic; data: unknown } }) => {
    listeners.forEach((l) => l(e.data.topic, e.data.data));
  });
}

function onChange(fn: Listener): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

// useLive は fetch の結果を持ち、topics のどれかが変わるたびに読み直す。id があれば、その ID の知らせだけで読み直す。
// topics が空なら読み直さない(もう変わらないもの)。
export function useLive<T>(fetch: () => Promise<T>, topics: Topic[], deps: unknown[] = [], id?: string): [T | undefined, string | undefined, () => void] {
  const [value, setValue] = useState<T>();
  const [error, setError] = useState<string>();
  // 遅れて届いた古い答えで、新しい答えを上書きしない。
  const latest = useRef(0);
  const reload = useCallback(() => {
    const n = ++latest.current;
    fetch().then((v) => { if (n === latest.current) { setValue(v); setError(undefined); } },
      (e) => { if (n === latest.current) setError(errorText(e)); });
  }, deps);
  useEffect(reload, [reload]);
  useEffect(() => {
    if (!topics.length) return;
    let timer: number | undefined;
    const off = onChange((t, data) => {
      if (!topics.includes(t) || (id !== undefined && data !== id)) return;
      // 実行中は知らせが続くので、まとめて読み直す。
      clearTimeout(timer);
      timer = window.setTimeout(reload, 80);
    });
    return () => { off(); clearTimeout(timer); };
  }, [reload, topics.join(), id]);
  return [value, error, reload];
}

export function errorText(e: unknown): string {
  if (e instanceof Error) return e.message;
  if (typeof e === "object" && e && "message" in e) return String((e as { message: unknown }).message);
  return String(e);
}

// useAction はボタンの操作を 1 つずつ走らせ、失敗を error に出す。act は成功したかを返す。
// 動いている間に呼んだもの(ボタンを無効にする前の Enter など)は、実行せずに false を返す。
export function useAction(): [string | undefined, boolean, (fn: () => Promise<unknown>) => Promise<boolean>] {
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const running = useRef(false);
  return [error, busy, (fn) => {
    if (running.current) return Promise.resolve(false);
    running.current = true;
    setBusy(true);
    setError(undefined);
    return fn().then(() => true, (e) => { setError(errorText(e)); return false; }).finally(() => { running.current = false; setBusy(false); });
  }];
}

// useCheck は、編集中のシナリオを少し待ってから静的チェックする。scenario がなければ何もしない。
export function useCheck(scenario: Scenario | undefined, triggers: Trigger[] | undefined): [Report | undefined, (r?: Report) => void] {
  const [report, setReport] = useState<Report>();
  // triggers は読み直すたびに別の配列になるので、中身で比べる(同じなら確かめ直さない)。
  const triggersKey = JSON.stringify(triggers ?? []);
  useEffect(() => {
    setReport(undefined);
    if (!scenario) return;
    // 確かめている間にシナリオが変わったら、古いシナリオの結果は使わない。
    let stale = false;
    const show = (r: Report) => { if (!stale) setReport(r); };
    const t = setTimeout(() => api.check(scenario, JSON.parse(triggersKey)).then(show, (e) => show({
      errors: [{ message: "静的チェックを実行できません: " + errorText(e) }], reads: [], sends: [], secrets: [], limits: [], output: "",
    })), 300);
    return () => { stale = true; clearTimeout(t); };
  }, [scenario, triggersKey]);
  return [report, setReport];
}

// useRun は実行の詳細を持つ。状態が変わったら読み直し、記録が増えたら増えた分だけ足す(足せなければ全体を読み直す)。
export function useRun(id: string): [RunView | undefined, string | undefined] {
  const [run, error, reload] = useLive(() => api.run(id), ["runs"], [id], id);
  const [events, setEvents] = useState<RunEvent[]>([]);
  const last = useRef(0);
  // 別の実行に移ったら、記録を空にする(このあとの記録は、すべてこの実行のもの)。
  useEffect(() => {
    setEvents([]);
    last.current = 0;
  }, [id]);
  useEffect(() => {
    if (!run || run.id !== id) return;
    const ev = run.events;
    const end = ev.length ? ev[ev.length - 1].seq : 0;
    // 読み込む間に足した記録は残す(読み込んだものの方が古いことがある。初めて読むときも)。
    setEvents((cur) => [...ev, ...cur.filter((e) => e.seq > end)]);
    last.current = Math.max(end, last.current);
  }, [run, id]);
  useEffect(() => {
    let timer: number | undefined;
    let live = true; // 別の実行に移ったら、読みかけの記録を足さない
    const off = onChange((t, data) => {
      if (t !== "runlog" || data !== id) return;
      clearTimeout(timer);
      timer = window.setTimeout(() => api.runEvents(id, last.current).then((more) => {
        if (!live) return;
        more = more.filter((e) => e.seq > last.current);
        if (!more.length) return;
        last.current = more[more.length - 1].seq;
        setEvents((cur) => [...cur, ...more]);
      }, () => { if (live) reload(); }), 80);
    });
    return () => { live = false; off(); clearTimeout(timer); };
  }, [id, reload]);
  return [run && { ...run, events }, error];
}
