// 画面のテストで Go(internal/gui.Service)の代わりをする。ブラウザの中で動く。
// 返す値は src/api.ts の型に合わせる(型が Go の JSON とずれていれば、画面も同じようにずれる)。
import type { Approval, ChatMessage, Report, Run, RunEvent, Scenario, SecretRef, SecretRequest, Settings, TaskView, Version } from "../src/api";

export function installMock(initial: { setupNeeded?: boolean; chatSeen?: number } = {}) {
  type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
  const emit = (topic: string, data?: unknown) => setTimeout(() => (window as Any).__andyEmit?.(topic, data), 0);
  const now = () => new Date().toISOString();
  const report = (extraDest?: string): Report => ({
    reads: [{ source: "https://example.com", type: "string" }],
    sends: [{ dest: "https://example.com", data: [{ type: "string", sources: ["secret:https://example.com password"] }] },
      ...(extraDest ? [{ dest: extraDest, data: [{ type: "string", sources: ["https://example.com"] }] }] : [])],
    secrets: [{ origin: "https://example.com", name: "password" }],
    limits: [{ step: "send", op: "browser.click", max: 10, per: "day" }],
    output: "null",
  });
  const scenario: Scenario = {
    steps: [
      { id: "open", op: "browser.open", args: { url: "https://example.com/login" } },
      { id: "check", if: "$x > 1", then: [{ id: "send", op: "browser.click", args: { selector: "#send" }, limit: { max: 10, per: "day" } }], else: [] },
    ],
  };
  const active: Version = { taskId: "t1", version: 1, scenario, triggers: [{ type: "schedule", cron: "0 9 * * *" }], report: report(), author: "human", status: "active", createdAt: now() };
  const tasks: TaskView[] = [{
    id: "t1", title: "応募の送信", description: "毎朝送る", enabled: true, browserVisible: false, activeVersion: 1, createdAt: now(), updatedAt: now(),
    active, running: 0, waiting: [], nextRun: now(),
  }];
  const runs: (Run & { events: RunEvent[] })[] = [{ id: "r1", taskId: "t1", version: 1, trigger: { type: "schedule" }, status: "failed", errorStep: "send", error: "要素がありません", startedAt: now(),
    investigation: { cause: "ボタンの id が変わった", confidence: "高", fix: "selector を #submit にする" }, scenario,
    events: [{ seq: 1, at: now(), step: "open", kind: "op", message: "browser.open" }, { seq: 2, at: now(), step: "open", kind: "sent", message: "ページを開きました" }] }];
  const approvals: Record<string, Approval> = {
    a1: { id: "a1", kind: "task", taskId: "t1", status: "pending", createdAt: now(), task: tasks[0], previous: active,
      version: { taskId: "t1", version: 2, scenario, triggers: [{ type: "schedule", cron: "0 9 * * *" }], report: report("llm:openai"), author: "ai", status: "pending", createdAt: now() } },
    a2: { id: "a2", kind: "oneshot", status: "pending", createdAt: now(), oneShot: { scenario, report: report(), purpose: "ページの見出しを読む" } },
  };
  const secretRequests: Record<string, SecretRequest> = { s1: { id: "s1", origin: "https://example.com", name: "token", reason: "ログインに使う", done: false } };
  const settings: Omit<Settings, "keys" | "providers" | "llmProviders"> = {
    connections: [{ name: "openai", provider: "openai" }], coordinator: initial.setupNeeded ? "" : "openai/model", investigator: "", artifactDays: 365, runDays: 30,
  };
  const s: Any = {
    settings,
    keys: { openai: true } as Record<string, boolean>,
    secrets: [{ origin: "https://example.com", name: "password" }] as SecretRef[],
    secretValues: {} as Record<string, string>,
    tasks, runs, approvals, secretRequests,
    chat: [] as ChatMessage[],
    calls: [] as Any[],
    thinking: false,
    paused: false,
    alerts: [] as string[],
    chatSeen: initial.chatSeen ?? 0,
  };
  let nextId = 1;
  const post = (m: Omit<ChatMessage, "id" | "at">) => { s.chat.push({ id: nextId++, at: now(), ...m }); emit("chat"); };
  post({ role: "user", text: "毎朝送って" });
  post({ role: "coordinator", text: "タスクを**変更**しました。承認をお願いします。" });
  post({ role: "coordinator", text: "タスク「応募の送信」の承認をお願いします。", cardKind: "approval", cardRef: "a1" });
  post({ role: "coordinator", text: "シナリオを 1 回だけ実行する承認をお願いします。", cardKind: "approval", cardRef: "a2" });
  post({ role: "coordinator", text: "https://example.com で使う「token」を入力してください。", cardKind: "secret", cardRef: "s1" });
  post({ role: "coordinator", text: "タスク「応募の送信」の実行が失敗しました。", cardKind: "failure", cardRef: "r1" });

  const runView = (id: string) => {
    const r = s.runs.find((r: Any) => r.id === id);
    const open = !r.endedAt && !["skip", "disable"].includes(r.decision);
    return { ...r, events: [...r.events], taskTitle: "応募の送信", canCancel: open, canResume: open && r.status !== "running", awaitingDecision: open && r.status === "failed" && !r.decision };
  };
  const andy: Record<string, (...a: Any[]) => unknown> = {
    State: () => {
      if (s.failState) throw new Error("一時停止しているかを読めません: database is locked");
      if (s.settingsProblem) return { setupNeeded: false, paused: s.paused, thinking: s.thinking, settingsProblem: s.settingsProblem };
      return { setupNeeded: s.settings.coordinator === "", paused: s.paused, thinking: s.thinking };
    },
    Settings: () => ({ ...s.settings, keys: s.keys, providers: ["openai", "anthropic", "google", "openai-compatible", "typesafe"],
      llmProviders: ["openai", "anthropic", "google", "openai-compatible"], problem: s.settingsProblem }),
    SaveSettings: (st: Any, keys: Record<string, string>) => {
      if (s.saveGate) return s.saveGate.then(() => { s.saveGate = undefined; return andy.SaveSettings(st, keys); });
      s.calls.push(["SaveSettings", st, keys]);
      s.settingsProblem = undefined;
      s.settings = { ...st };
      for (const k of Object.keys(keys)) if (keys[k]) s.keys[k] = true;
      emit("settings");
      if (Object.values(keys).includes("bad")) throw new Error("保存しました。接続 openai につながりません: 401");
    },
    SetPaused: (p: boolean) => {
      if (s.failPause) throw new Error("一時停止を切り替えられません: disk full");
      s.paused = p; emit("settings");
    },
    Alerts: () => [...s.alerts],
    DismissAlerts: (texts: string[]) => { s.alerts = s.alerts.filter((t: string) => !texts.includes(t)); emit("alerts"); },
    Secrets: () => s.secrets,
    SetSecret: (origin: string, name: string, value: string) => {
      if (!/^https?:\/\/[^/]+$/.test(origin)) throw new Error("オリジンが正しくありません");
      s.secretValues[origin + " " + name] = value;
      if (!s.secrets.some((x: Any) => x.origin === origin && x.name === name)) s.secrets.push({ origin, name });
      emit("settings");
    },
    DeleteSecret: (origin: string, name: string) => { s.secrets = s.secrets.filter((x: Any) => !(x.origin === origin && x.name === name)); emit("settings"); },
    Tasks: () => s.tasks.map((t: Any) => ({ ...t, triggers: t.active?.triggers ?? [], pending: !!t.pending, lastStatus: t.lastRun?.status })),
    Task: (id: string) => { const t = s.tasks.find((x: Any) => x.id === id); if (!t) throw new Error("見つかりません"); return t; },
    Check: (v: Any) => {
      const errors: Any[] = [];
      const walk = (steps: Any[]) => steps?.forEach((st) => { if (st.op === "nope") errors.push({ step: st.id, message: "操作 nope はありません" }); walk(st.then); walk(st.else); walk(st.do); });
      walk(v.steps);
      return { ...report(), errors };
    },
    SaveTask: (id: string, { title, description, scenario, triggers, browserVisible }: Any) => {
      s.calls.push(["SaveTask", id, title, JSON.stringify(scenario)]);
      const chk = andy.Check(scenario) as Any;
      if (chk.errors.length) return { problems: chk };
      let t = s.tasks.find((x: Any) => x.id === id);
      if (!t) { t = { id: "t" + (s.tasks.length + 1), enabled: true, running: 0, waiting: [], activeVersion: 0, createdAt: now() }; s.tasks.push(t); }
      Object.assign(t, { title, description, browserVisible, activeVersion: t.activeVersion + 1,
        active: { version: t.activeVersion + 1, scenario, triggers, report: report(), author: "human", status: "active" } });
      emit("tasks");
      return { task: t };
    },
    SetEnabled: (id: string, e: boolean) => { s.tasks.find((x: Any) => x.id === id).enabled = e; emit("tasks"); },
    DeleteTask: (id: string) => { s.tasks = s.tasks.filter((x: Any) => x.id !== id); emit("tasks"); },
    RunTask: (id: string) => { s.calls.push(["RunTask", id]); return {}; },
    ExportTask: () => true,
    ImportTask: () => null,
    Runs: (taskId: string) => s.runs.filter((r: Any) => !taskId || r.taskId === taskId),
    Run: (id: string) => runView(id),
    RunEvents: (id: string, after: number) => s.runs.find((r: Any) => r.id === id).events.filter((e: Any) => e.seq > after),
    CancelRun: (id: string) => { s.calls.push(["CancelRun", id]); },
    ResumeRun: (id: string) => { s.calls.push(["ResumeRun", id]); },
    Chat: () => s.chat,
    ChatSeen: () => s.chatSeen,
    SetChatSeen: (id: number) => { s.chatSeen = id; },
    SendChat: (text: string, files: Any[]): unknown => {
      if (s.sendGate) return s.sendGate.then(() => { s.sendGate = undefined; return andy.SendChat(text, files); });
      s.calls.push(["SendChat", text, files.map((f) => f.name)]);
      post({ role: "user", text, attachments: files.map((f) => `chat/x/${f.name}`) });
      s.thinking = true; emit("thinking");
      setTimeout(() => { s.thinking = false; post({ role: "coordinator", text: "了解しました。" }); emit("thinking"); }, 50);
    },
    Approval: (id: string) => s.approvals[id],
    Decide: (id: string, d: string, edited: Any) => {
      s.calls.push(edited ? ["Decide", id, d, JSON.stringify(edited)] : ["Decide", id, d]);
      s.approvals[id].status = ["cancel", "reject"].includes(d) ? "rejected" : "approved"; emit("chat");
    },
    DecideFailure: (id: string, d: string) => { s.calls.push(["DecideFailure", id, d]); s.runs[0].decision = d; emit("runs", id); },
    SecretRequest: (id: string) => s.secretRequests[id],
    SubmitSecret: (id: string, v: string) => { s.secretValues[id] = v; s.secretRequests[id].done = true; emit("settings"); },
    SaveArtifact: () => true,
  };
  // Go の答えと同じく、呼ぶたびに新しいものを返す(同じものを返すと、画面が変化に気づかない)。
  const fresh = (v: unknown): unknown => v instanceof Promise ? v.then(fresh) : structuredClone(v);
  (window as Any).__andy = Object.fromEntries(Object.entries(andy).map(([k, f]) => [k, (...a: Any[]) => fresh(f(...a))]));
  (window as Any).__mock = s;
}
