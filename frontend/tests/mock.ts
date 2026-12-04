import type { Page, Route } from "@playwright/test";
import type {
  ChatMessage,
  Review,
  Run,
  RunSummary,
  Scenario,
} from "../src/api.ts";

/** 画面のテスト用に、常駐サーバーの API を手元の値で真似る。 */
export async function mockApi(page: Page) {
  const login = {
    name: "daily-report",
    schedule: "0 9 * * 1-5",
    params: { keyword: { type: "string" } },
    steps: [
      {
        id: "open",
        op: "browser.open",
        args: { url: "https://example.com/login" },
      },
      {
        id: "post",
        op: "browser.fill",
        args: { selector: "#q", value: { $ref: "keyword" } },
      },
    ],
  };
  const state = {
    drafts: [{
      scenario: { ...login, name: "invoice-inbox" },
      version: "v1",
      flows: [{
        step: "post",
        to: "browser:https://example.com",
        from: ["param:keyword", "secret:password"],
      }],
    }] as Review[],
    scenarios: [login] as Scenario[],
    runs: [{
      id: "3f1c2a4e-0000-4000-8000-000000000001",
      scenario: "daily-report",
      state: "stopped",
      error: { path: "/steps/1", message: "セレクタ #q が見つかりません" },
    }] as RunSummary[],
    chat: [] as ChatMessage[],
    secrets: [] as unknown[],
    settings: { models: { default: "anthropic:claude-sonnet-5-5" } } as unknown,
  };
  const run = (id: string): Run => {
    const summary = state.runs.find((r) => r.id === id)!;
    return {
      scenario: state.scenarios.find((s) => s.name === summary.scenario)!,
      params: { keyword: "請求書" },
      state: summary.state,
      error: summary.error,
      journal: { open: null },
    };
  };

  await page.route("**/api/**", async (route: Route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace(/^\/api/, "");
    const body = request.postDataJSON();
    const json = (value: unknown, status = 200) =>
      route.fulfill({ status, json: value });
    const errors = (path: string, message: string, status = 400) =>
      json({ errors: [{ path, message }] }, status);
    const key = `${request.method()} ${path}`;
    let match;

    if (key === "GET /schema") return json({ type: "object" });
    if (key === "GET /drafts") return json(state.drafts);
    if (key === "POST /drafts") {
      const index = body.steps?.findIndex((s: { op?: string }) =>
        s.op === "unknown"
      );
      if (index >= 0) {
        return errors(`/steps/${index}/op`, "操作 unknown はありません");
      }
      const review = { scenario: body, version: "v2", flows: [] };
      state.drafts = [
        ...state.drafts.filter((d) => d.scenario.name !== body.name),
        review,
      ];
      return json(review);
    }
    if ((match = key.match(/^POST \/drafts\/(.+)\/approve$/))) {
      const draft = state.drafts.find((d) => d.scenario.name === match![1])!;
      if (draft.version !== body.version) {
        return errors("", "下書きが承認画面で見たものから変わっています");
      }
      state.drafts = state.drafts.filter((d) => d !== draft);
      state.scenarios.push(draft.scenario);
      return route.fulfill({ status: 204 });
    }
    if (key === "GET /scenarios") return json(state.scenarios);
    if ((match = key.match(/^GET \/scenarios\/([^/]+)$/))) {
      const scenario = state.scenarios.find((s) => s.name === match![1]);
      return scenario
        ? json({ scenario, flows: [] })
        : errors("", "ありません", 404);
    }
    if ((match = key.match(/^POST \/scenarios\/(.+)\/runs$/))) {
      if (typeof body.keyword !== "string") {
        return errors("/keyword", "文字列で指定する");
      }
      const id = "3f1c2a4e-0000-4000-8000-000000000002";
      state.runs.push({ id, scenario: match[1], state: "running" });
      return json({ id });
    }
    if (key === "GET /runs") return json(state.runs);
    if ((match = key.match(/^GET \/runs\/([^/]+)$/))) return json(run(match[1]));
    if (key.match(/^GET \/runs\/.+\/events$/)) {
      return route.fulfill({
        headers: { "content-type": "text/event-stream" },
        body: "",
      });
    }
    if (key === "GET /chat") return json(state.chat);
    if (key === "POST /chat") {
      state.chat.push(
        { role: "user", text: body.text },
        { role: "assistant", text: `**${body.text}** のシナリオを作ります。` },
      );
      return json(state.chat);
    }
    if (key === "PUT /secrets") {
      state.secrets.push(body);
      return route.fulfill({ status: 204 });
    }
    if (key === "GET /settings") return json(state.settings);
    if (key === "PUT /settings") {
      if (typeof body.models?.default !== "string") {
        return errors("/models/default", "モデル名を指定する");
      }
      state.settings = body;
      return route.fulfill({ status: 204 });
    }
    return errors("", `未対応: ${key}`, 404);
  });
  return state;
}
