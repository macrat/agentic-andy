import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import {
  api,
  type Artifact,
  type Run,
  type RunState,
  type RunSummary,
  type Secret,
  type Schema,
  type Settings,
  type Task,
  type TaskSummary,
} from "./api.ts";

/** 画面のあちこちで使う API の読み込み。同じキーは react-query が 1 つにまとめる。 */
export const useTasks = () =>
  useQuery({
    queryKey: ["tasks"],
    queryFn: () => api<TaskSummary[]>("/tasks"),
  });
export const useTask = (name: string) =>
  useQuery({
    queryKey: ["tasks", name],
    queryFn: () => api<Task>(`/tasks/${name}`),
  });
export const useRuns = () =>
  useQuery({ queryKey: ["runs"], queryFn: () => api<RunSummary[]>("/runs") });
/** タスクの実行。キーをタスクの下に置き、タスクを読み直すときに一緒に読み直す。 */
export const useTaskRuns = (name: string) =>
  useQuery({
    queryKey: ["tasks", name, "runs"],
    queryFn: () => api<RunSummary[]>(`/runs?task=${encodeURIComponent(name)}`),
  });
export const useRun = (id: string) =>
  useQuery({ queryKey: ["runs", id], queryFn: () => api<Run>(`/runs/${id}`) });
export const useSecrets = () =>
  useQuery({ queryKey: ["secrets"], queryFn: () => api<Secret[]>("/secrets") });
/** タスクのアーティファクト。実行が消えた後も引けるよう、実行ではなくタスクで引く。 */
export const useTaskArtifacts = (name: string) =>
  useQuery({
    queryKey: ["tasks", name, "artifacts"],
    queryFn: () =>
      api<Artifact[]>(`/artifacts?task=${encodeURIComponent(name)}`),
  });
export const useSettingsSchema = () =>
  useQuery({
    queryKey: ["settings", "schema"],
    queryFn: () => api<Schema>("/settings/schema"),
    staleTime: Infinity,
  });
/** 自動の起動の一時停止。トレイから切り替えたときは useLiveUpdates が読み直す。 */
export const useScheduler = () =>
  useQuery({
    queryKey: ["scheduler"],
    queryFn: () => api<{ paused: boolean }>("/scheduler"),
  });
export function useSetPaused() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (paused: boolean) => api("/scheduler", "PUT", { paused }),
    onSettled: () => client.invalidateQueries({ queryKey: ["scheduler"] }),
  });
}
export const useSettings = () =>
  useQuery({
    queryKey: ["settings"],
    queryFn: () => api<Settings>("/settings"),
  });

/**
 * すべての実行の経過を受け、状態が変わった実行と、そのタスクと一覧を読み直す。失敗の調査が終わったら会話を読み直す。
 * 自動で始まった実行もここで拾うので、画面は読み直しを待たずに今の状態を出す。
 * ステップごとの経過は実行の詳細が自分で受けるので、ここでは読み直さない。
 */
export function useLiveUpdates() {
  const client = useQueryClient();
  useEffect(() => {
    const events = new EventSource("/api/events");
    events.onmessage = (e) => {
      const { run, task, event } = JSON.parse(e.data) as {
        run: string;
        task: string;
        event: { type: string };
      };
      if (event.type === "investigation") {
        // 調べ終えた結果はコーディネーターの発言として会話に入っている
        client.invalidateQueries({ queryKey: ["chat"] });
        return;
      }
      if (event.type !== "state" && event.type !== "wait") return;
      // 自動の起動で終わった実行は、報告が会話に入っている
      if (event.type === "state") client.invalidateQueries({ queryKey: ["chat"] });
      client.invalidateQueries({ queryKey: ["runs", run] });
      client.invalidateQueries({ queryKey: ["runs"], exact: true });
      client.invalidateQueries({ queryKey: ["tasks"], exact: true });
      client.invalidateQueries({ queryKey: ["tasks", task] });
    };
    events.addEventListener(
      "scheduler",
      () => client.invalidateQueries({ queryKey: ["scheduler"] }),
    );
    return () => events.close();
  }, [client]);
}

/** タスクを有効か無効にする。止めるのは LLM が使えなくても効くよう、チャットを通さず直接行う。 */
export function useSetEnabled(name: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (enabled: boolean) =>
      api(`/tasks/${name}/enabled`, "PUT", { enabled }),
    onSettled: () => {
      client.invalidateQueries({ queryKey: ["tasks"], exact: true });
      client.invalidateQueries({ queryKey: ["tasks", name] });
    },
  });
}

export const states: Record<RunState, { icon: string; label: string }> = {
  running: { icon: "sync codicon-modifier-spin", label: "実行中" },
  done: { icon: "pass", label: "完了" },
  failed: { icon: "error", label: "失敗" },
  cancelled: { icon: "debug-stop", label: "中止" },
  skipped: { icon: "debug-step-over", label: "見送り" },
};
/** 実行の状態のアイコン。待つステップで待っている間は時計にする。 */
export const runIcon = (run: RunSummary) =>
  run.waitUntil ? "watch" : states[run.state].icon;
/** 実行の状態の名前。試しに動かした実行はそうとわかるようにし、待っている間は続きを動かす日時を添える。 */
export const runLabel = (run: RunSummary) =>
  (run.trial ? "試し · " : "") +
  (run.waitUntil
    ? `待機中、再開は ${when(run.waitUntil)}`
    : states[run.state].label);

const format = new Intl.DateTimeFormat("ja-JP", {
  month: "numeric",
  day: "numeric",
  weekday: "short",
  hour: "2-digit",
  minute: "2-digit",
});
/** 画面に出す日時。 */
export const when = (time?: string) => time ? format.format(new Date(time)) : "";

/** 失敗したか止めた実行を、続けずに見送る。 */
export function useSkip(id: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: () => api(`/runs/${id}/skip`, "POST"),
    onSettled: () => client.invalidateQueries({ queryKey: ["runs", id] }),
  });
}
