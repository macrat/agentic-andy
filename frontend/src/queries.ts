import { useQuery } from "@tanstack/react-query";
import * as monaco from "monaco-editor";
import { useEffect } from "react";
import { api, type Review, type RunSummary, type Scenario } from "./api.ts";

/** 画面のあちこちで使う API の読み込み。同じキーは react-query が 1 つにまとめる。 */
export const useDrafts = () =>
  useQuery({ queryKey: ["drafts"], queryFn: () => api<Review[]>("/drafts") });
export const useScenarios = () =>
  useQuery({
    queryKey: ["scenarios"],
    queryFn: () => api<Scenario[]>("/scenarios"),
  });
/** 動いている実行があるあいだだけ、一覧を読み直して状態の変化を拾う。 */
export const useRuns = () =>
  useQuery({
    queryKey: ["runs"],
    queryFn: () => api<RunSummary[]>("/runs"),
    refetchInterval: ({ state }) =>
      state.data?.some((r) => r.state === "running") ? 5000 : false,
  });

export const stateIcon = ({ state, error }: Pick<RunSummary, "state" | "error">) =>
  error
    ? "error"
    : { running: "sync codicon-modifier-spin", stopped: "debug-pause", done: "pass" }[
      state
    ];
export const stateLabel = { running: "実行中", stopped: "停止中", done: "完了" };

/** シナリオを書くエディター(モデル名 scenarios/*)に、サーバーのシナリオの JSON Schema を当てる。 */
export function useScenarioSchema() {
  const { data } = useQuery({
    queryKey: ["schema"],
    queryFn: () => api<unknown>("/schema"),
    staleTime: Infinity,
  });
  useEffect(() => {
    if (!data) return;
    monaco.json.jsonDefaults.setDiagnosticsOptions({
      validate: true,
      schemas: [{
        uri: "andy://schema/scenario",
        fileMatch: ["scenarios/*"],
        schema: data,
      }],
    });
  }, [data]);
}
