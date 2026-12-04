/** 常駐サーバーの API(`/api/...`)の型と呼び出し。Wails の窓でもヘッドレスのサーバーでも同じ。 */

/** 送った文書の中の位置(JSON Pointer。位置がなければ "")と、その誤り。 */
export type Problem = { path: string; message: string };

export type Scenario = { name: string; schedule?: string } & Record<
  string,
  unknown
>;

/** どのステップが、どこから来たデータを、どこへ渡すか。 */
export type Flow = { step: string; to: string; from: string[] };

/** 確認画面に出すもの。承認待ちの下書きだけが、承認するときに送り返す version を持つ。 */
export type Review = { scenario: Scenario; flows: Flow[]; version?: string };

export type RunState = "running" | "stopped" | "done";

export type RunSummary = {
  id: string;
  scenario: string;
  state: RunState;
  error?: Problem;
};

export type Run = {
  scenario: Scenario;
  params: Record<string, unknown>;
  output?: unknown;
  error?: Problem;
  state: RunState;
  journal: Record<string, unknown>;
};

export type ChatMessage = { role: "user" | "assistant"; text: string };

/** API が断った理由。problems はサーバーが返した誤りの一覧。 */
export class ApiError extends Error {
  readonly problems: Problem[];
  constructor(problems: Problem[]) {
    super(problems.map((p) => p.message).join("\n"));
    this.problems = problems;
  }
}

/** 失敗を、位置つきの誤りの一覧にする。 */
export const problemsOf = (error: unknown): Problem[] =>
  error instanceof ApiError
    ? error.problems
    : [{ path: "", message: (error as Error).message }];

export async function api<T>(
  path: string,
  method = "GET",
  body?: unknown,
): Promise<T> {
  const response = await fetch(`/api${path}`, {
    method,
    headers: { "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (response.status === 204) return undefined as T;
  const json = await response.json();
  if (!response.ok) throw new ApiError(json.errors);
  return json as T;
}

/** 画面に出す JSON。 */
export const pretty = (value: unknown) =>
  value === undefined ? "" : JSON.stringify(value, null, 2);
