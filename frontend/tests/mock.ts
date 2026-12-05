import type { Page, Route } from "@playwright/test";
import type {
  Artifact,
  ChatMessage,
  Ref,
  Revision,
  Run,
  RunSummary,
  Secret,
  Settings,
  Task,
} from "../src/api.ts";

const scenario = {
  origins: ["https://example.com"],
  params: { keyword: { type: "string" } },
  steps: [
    { id: "open", op: "browser.open", args: { url: "https://example.com/login" } },
    {
      id: "post",
      op: "browser.click",
      args: { selector: "#q", fill: { "#q": { $ref: "keyword" } } },
    },
  ],
};
export const revision = (version: string, extra: Partial<Revision> = {}): Revision => ({
  version,
  scenario,
  trigger: { schedule: "0 9 * * 1-5", args: { keyword: "請求書" } },
  flows: [{
    step: "post",
    path: "/steps/1",
    to: "browser.click:https://example.com",
    from: ["param:keyword"],
    trial: false,
  }],
  ...extra,
});

/** 画面のテスト用に、常駐サーバーの API を手元の値で真似る。chat は POST /chat への返事を決める。 */
export async function mockApi(
  page: Page,
  { settings = { llm: { model: "anthropic/claude-sonnet-5-5" } } as Settings, reply = (_text: string): Ref[] => [] } = {},
) {
  const state = {
    tasks: {
      "daily-report": {
        name: "daily-report",
        approved: true,
        enabled: true,
        pending: false,
        current: revision("v1"),
        next: "2026-12-07T00:00:00Z",
      },
    } as Record<string, Task>,
    runs: [{
      id: "run-1",
      task: "daily-report",
      version: "v1",
      kind: "manual",
      state: "failed",
      error: { path: "/steps/1", message: "セレクタ #q が見つかりません", key: "post" },
      createdAt: "2026-12-04T00:00:00Z",
      updatedAt: "2026-12-04T00:01:00Z",
    }] as RunSummary[],
    artifacts: [{
      run: "run-1",
      task: "daily-report",
      name: "請求書 1.pdf",
      size: 2048,
      createdAt: "2026-12-04T00:00:40Z",
      expiresAt: "2027-12-04T00:00:40Z",
    }] as Artifact[],
    calls: [] as string[],
    chat: [] as ChatMessage[],
    secrets: [] as (Secret & { value?: string })[],
    settings,
    paused: false,
  };
  const summary = (t: Task) => {
    const { current, draft, ...rest } = t;
    return { ...rest, trigger: current?.trigger, pending: !!draft, last: state.runs.find((r) => r.task === t.name) };
  };

  await page.route("**/api/**", async (route: Route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace(/^\/api/, "");
    const body = request.postDataJSON();
    const key = `${request.method()} ${path}`;
    state.calls.push(key);
    const json = (value: unknown, status = 200) =>
      route.fulfill({ status, json: value });
    const none = () => route.fulfill({ status: 204 });
    const errors = (path: string, message: string, status = 400) =>
      json({ errors: [{ path, message }] }, status);
    let m;

    if (key === "GET /tasks") return json(Object.values(state.tasks).map(summary));
    if ((m = key.match(/^GET \/tasks\/([^/]+)$/))) {
      const t = state.tasks[m[1]];
      if (!t) return errors("", "ありません", 404);
      const trial = (r?: Revision) =>
        r && { ...r, trial: state.runs.find((x) => x.task === t.name && x.kind === "trial" && x.version === r.version) };
      return json({ ...t, ...summary(t), current: trial(t.current), draft: trial(t.draft) });
    }
    if ((m = key.match(/^DELETE \/tasks\/([^/]+)$/))) {
      delete state.tasks[m[1]];
      return none();
    }
    if ((m = key.match(/^PUT \/tasks\/([^/]+)\/draft$/))) {
      if (!body.scenario) return errors("/scenario", "シナリオが要る");
      const t = state.tasks[m[1]] ??= { name: m[1], approved: false, enabled: false, pending: true };
      t.draft = revision("v2", { trigger: body.trigger, scenario: body.scenario });
      return json(t.draft);
    }
    if ((m = key.match(/^DELETE \/tasks\/([^/]+)\/draft$/))) {
      delete state.tasks[m[1]].draft;
      return none();
    }
    if ((m = key.match(/^POST \/tasks\/([^/]+)\/approve$/))) {
      const t = state.tasks[m[1]];
      if (t.draft?.version !== body.version) return errors("/version", "版が違います");
      if (!t.approved) t.enabled = true;
      Object.assign(t, { current: t.draft, approved: true, draft: undefined });
      return none();
    }
    if ((m = key.match(/^PUT \/tasks\/([^/]+)\/enabled$/))) {
      state.tasks[m[1]].enabled = body.enabled;
      return none();
    }
    if ((m = key.match(/^POST \/tasks\/([^/]+)\/runs$/))) {
      const t = state.tasks[m[1]];
      const run: RunSummary = {
        id: `run-${state.runs.length + 1}`,
        task: m[1],
        version: ((body?.trial && t.draft) || t.current)!.version,
        kind: body?.trial ? "trial" : "manual",
        state: "done",
        createdAt: "2026-12-05T00:00:00Z",
        updatedAt: "2026-12-05T00:00:10Z",
      };
      state.runs.unshift(run);
      return json({ id: run.id });
    }
    if (key === "GET /scheduler") return json({ paused: state.paused });
    if (key === "PUT /scheduler") {
      state.paused = body.paused;
      return none();
    }
    if (key === "GET /runs") {
      const task = new URL(request.url()).searchParams.get("task");
      return json(state.runs.filter((r) => !task || r.task === task));
    }
    if ((m = key.match(/^GET \/runs\/([^/]+)$/))) {
      const r = state.runs.find((r) => r.id === m![1])!;
      const artifacts = state.artifacts.filter((a) => a.run === r.id);
      return json({ ...r, scenario, artifacts } satisfies Run);
    }
    if ((m = key.match(/^POST \/runs\/([^/]+)\/(resume|cancel|effects|skip)$/))) {
      const r = state.runs.find((r) => r.id === m![1])!;
      if (m[2] === "resume") Object.assign(r, { state: "running", error: undefined });
      if (m[2] === "skip") r.state = "skipped";
      return none();
    }
    if (key.endsWith("/events")) {
      return route.fulfill({
        headers: { "content-type": "text/event-stream" },
        body: path === "/events" ? "" : `data: ${
          JSON.stringify({ time: "2026-12-04T00:00:30Z", type: "error", key: "post", path: "/steps/1", error: "セレクタ #q が見つかりません" })
        }\n\n`,
      });
    }
    if (key === "GET /artifacts") {
      const task = new URL(request.url()).searchParams.get("task");
      return json(state.artifacts.filter((a) => a.task === task));
    }
    if (key === "GET /settings/schema") {
      const days = (d: number) => ({ properties: { retentionDays: { type: "integer", default: d } } });
      return json({ properties: { artifacts: days(365), runs: days(30) } });
    }
    if (key === "GET /chat") return json(state.chat);
    if (key === "POST /chat") {
      const files = (body.files ?? []).map((f: { name: string; content: string }, i: number) => ({
        run: `chat-${state.chat.length}-${i}`,
        name: f.name,
        size: atob(f.content).length,
      }));
      state.chat.push(
        { role: "user", text: body.text, refs: body.refs, ...(files.length ? { files } : {}) },
        { role: "assistant", text: `**${body.text}** を受けました。`, refs: reply(body.text) },
      );
      return json(state.chat);
    }
    if (key === "GET /secrets") return json(state.secrets.map(({ origin, name }) => ({ origin, name })));
    if (key === "PUT /secrets") {
      if (!body.value) return errors("/value", "値が要る");
      state.secrets = [...state.secrets.filter((s) => s.origin !== body.origin || s.name !== body.name), body];
      return none();
    }
    if (key === "DELETE /secrets") {
      state.secrets = state.secrets.filter((s) => s.origin !== body.origin || s.name !== body.name);
      return none();
    }
    if (key === "GET /settings") return json(state.settings);
    if (key === "PUT /settings") {
      state.settings = body;
      return none();
    }
    return errors("", `未対応: ${key}`, 404);
  });
  return state;
}
