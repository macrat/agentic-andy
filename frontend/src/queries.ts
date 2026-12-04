import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import {
  api,
  type Run,
  type RunState,
  type RunSummary,
  type Secret,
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
export const useRun = (id: string) =>
  useQuery({ queryKey: ["runs", id], queryFn: () => api<Run>(`/runs/${id}`) });
export const useSecrets = () =>
  useQuery({ queryKey: ["secrets"], queryFn: () => api<Secret[]>("/secrets") });
export const useSettings = () =>
  useQuery({
    queryKey: ["settings"],
    queryFn: () => api<Settings>("/settings"),
  });

/**
 * すべての実行の経過を受け、変わった実行とタスクを読み直す。
 * 定期起動で始まった実行もここで拾うので、画面は読み直しを待たずに今の状態を出す。
 */
export function useLiveUpdates() {
  const client = useQueryClient();
  useEffect(() => {
    const events = new EventSource("/api/events");
    events.onmessage = (e) => {
      const { run } = JSON.parse(e.data) as { run: string };
      client.invalidateQueries({ queryKey: ["runs", run] });
      client.invalidateQueries({ queryKey: ["runs"], exact: true });
      client.invalidateQueries({ queryKey: ["tasks"] });
    };
    return () => events.close();
  }, [client]);
}

export const states: Record<RunState, { icon: string; label: string }> = {
  running: { icon: "sync codicon-modifier-spin", label: "実行中" },
  done: { icon: "pass", label: "完了" },
  failed: { icon: "error", label: "失敗" },
  cancelled: { icon: "debug-stop", label: "中止" },
};

const format = new Intl.DateTimeFormat("ja-JP", {
  month: "numeric",
  day: "numeric",
  weekday: "short",
  hour: "2-digit",
  minute: "2-digit",
});
/** 画面に出す日時。 */
export const when = (time?: string) => time ? format.format(new Date(time)) : "";
