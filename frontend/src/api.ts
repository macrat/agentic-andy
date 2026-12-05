/** 常駐サーバーの API(`/api/...`)の型と呼び出し。窓でもブラウザでも同じオリジンで呼ぶ。 */

/** 送った文書かシナリオの中の位置(JSON Pointer。位置がなければ "")と、その誤り。 */
export type Problem = { path: string; message: string };

export type Scenario = {
  origins?: string[];
  params?: Record<string, unknown>;
} & Record<string, unknown>;

/** 自動で起動するきっかけ。schedule と watch のどちらか 1 つを持つ。 */
export type Trigger = {
  schedule?: string;
  /** folder に pattern に合うファイルが置かれるか変わったら、そのファイルを引数 param に渡して起動する。 */
  watch?: { folder: string; pattern: string; param: string };
  args?: Record<string, unknown>;
};

/** タスクの書き出しと読み込みに使う形。PUT /tasks/{name}/draft の本文と同じ。 */
export type TaskDocument = { trigger?: Trigger; scenario: Scenario };

/** どのステップ(path はシナリオの中の位置)が、どこから来たデータを、どこへ渡すか。 */
export type Flow = {
  step: string;
  path: string;
  to: string;
  from: string[];
  /** 試しに動かすときも動かす。 */
  trial: boolean;
};

/** タスクの 1 つの版。承認するときは version を送り返す。trial はこの版をいちばん新しく試しに動かした実行。 */
export type Revision = TaskDocument & {
  version: string;
  flows: Flow[];
  trial?: RunSummary;
};

export type RunState = "running" | "failed" | "done" | "cancelled" | "skipped";

/** 実行のエラー。key があれば、外に影響が残る操作が動いたか分からないまま止まった。 */
export type RunError = Problem & { key?: string };

export type RunSummary = {
  id: string;
  task: string;
  /** 始めたタスクの版。 */
  version: string;
  /** 実行の種類。trial は試しに動かした実行で、送信や保存は動かしていない。automatic は自動の起動(日時かフォルダの見張り)で始めた実行。 */
  kind: "manual" | "trial" | "automatic";
  state: RunState;
  /** 待つステップで待っているときの、待ち終えて続きを動かす日時。 */
  waitUntil?: string;
  error?: RunError;
  createdAt: string;
  updatedAt: string;
};

export type TaskSummary = {
  name: string;
  /** 承認済みの版がある。なければ承認を待つ新しいタスク。 */
  approved: boolean;
  trigger?: Trigger;
  enabled: boolean;
  next?: string;
  last?: RunSummary;
  /** 承認を待つ下書き(新しいタスクか変更)がある。 */
  pending: boolean;
};

export type Task = TaskSummary & { current?: Revision; draft?: Revision };

/** シナリオが残したファイル。実行が消えても、保持期間までは残る。 */
export type Artifact = {
  run: string;
  task: string;
  name: string;
  size: number;
  createdAt: string;
  expiresAt?: string;
};

export type Run = RunSummary & {
  scenario: Scenario;
  output?: unknown;
  artifacts: Artifact[];
};

/** 実行の経過。 */
export type RunEvent = {
  time: string;
  type: "start" | "done" | "error" | "skip" | "state" | "investigation" | "wait" | "report";
  key?: string;
  path?: string;
  error?: string;
  state?: RunState;
  /** 待つステップの待ち終わる日時。 */
  until?: string;
};

export type Secret = { origin: string; name: string };

/** 発言が指すもの。カードとして、そのときの状態で描く。secret は値の入力の依頼、deletion はタスクを消すかの確認。 */
export type Ref =
  | { kind: "task"; id: string }
  | { kind: "run"; id: string }
  | { kind: "deletion"; id: string }
  | ({ kind: "secret" } & Secret);

/** 発言に添えたファイル。中身はアーティファクトとして残す。 */
export type Attachment = { run: string; name: string; size: number };

export type ChatMessage = {
  role: "user" | "assistant";
  text: string;
  refs?: Ref[];
  files?: Attachment[];
};

export type Settings = Record<string, unknown> & {
  llm?: {
    model?: string;
    providers?: Record<string, Provider>;
  } & Record<string, unknown>;
};

/** 設定の JSON Schema のうち、画面が読むところ。 */
export type Schema = {
  properties?: Record<string, Schema>;
  default?: unknown;
};

type Provider = {
  type: string;
  baseURL?: string;
  apiKey?: { $secret: string };
} & Record<string, unknown>;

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
    // 本文がなくても JSON の要求として送る(サーバーはそれ以外の書き込みを断る)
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

/** ファイルを Base64 にする(data: URL の後ろ半分)。 */
export const base64 = (file: File) =>
  new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve((reader.result as string).split(",")[1]);
    reader.onerror = () => reject(reader.error);
    reader.readAsDataURL(file);
  });

/** アーティファクトを開く URL。 */
export const artifactUrl = (run: string, name: string) =>
  `/api/runs/${run}/artifacts/${encodeURIComponent(name)}`;
