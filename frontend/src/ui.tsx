import { VscodeCheckbox } from "@vscode-elements/react-elements";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "wouter";
import { api, type Problem, problemsOf, type RunSummary } from "./api.ts";
import { states, when } from "./queries.ts";

export const Icon = ({ name, slot }: { name: string; slot?: string }) => (
  <i className={`codicon codicon-${name}`} slot={slot} aria-hidden />
);

/** 誤りの一覧。onSelect があれば、押すとその位置を選ぶ。 */
export function Problems(
  { problems, onSelect }: {
    problems: Problem[];
    onSelect?: (problem: Problem) => void;
  },
) {
  return problems.map((p, i) => (
    <button
      type="button"
      key={i}
      className="problem"
      disabled={!onSelect}
      onClick={() => onSelect?.(p)}
    >
      <Icon name="error" />
      <span>{p.message}</span>
      {p.path && <span className="path">{p.path}</span>}
    </button>
  ));
}

/** 失敗した操作の誤り。失敗していなければ何も出さない。 */
export const Failure = ({ error }: { error: unknown }) =>
  error ? <Problems problems={problemsOf(error)} /> : null;

/** 画面の見出し。actions は右端に並べる。 */
export const Header = (
  { icon, title, detail, children }: {
    icon: string;
    title: string;
    detail?: ReactNode;
    children?: ReactNode;
  },
) => (
  <header className="header">
    <Icon name={icon} />
    <h1>{title}</h1>
    {detail && <span className="detail">{detail}</span>}
    {children && <span className="actions">{children}</span>}
  </header>
);

/** 実行の状態と始めた日時。実行の詳細へのリンク。 */
export const RunLink = ({ run }: { run: RunSummary }) => (
  <Link href={`/runs/${run.id}`} className="run-link">
    <Icon name={states[run.state].icon} />
    {states[run.state].label} · {when(run.createdAt)}
  </Link>
);

/**
 * タスクを有効か無効にする。止めるのは LLM が使えなくても効くよう、チャットを通さず画面から直接行う。
 * 承認済みの版がなければ出さない。
 */
export function EnabledToggle(
  { task }: { task: { name: string; approved: boolean; enabled: boolean } },
) {
  const client = useQueryClient();
  const set = useMutation({
    mutationFn: (enabled: boolean) =>
      api(`/tasks/${task.name}/enabled`, "PUT", { enabled }),
    onSettled: () => client.invalidateQueries({ queryKey: ["tasks"] }),
  });
  if (!task.approved) return null;
  return (
    <>
      <VscodeCheckbox
        toggle
        label="有効"
        aria-label={`${task.name} を有効にする`}
        checked={task.enabled}
        disabled={set.isPending}
        onChange={(e) => set.mutate((e.target as HTMLInputElement).checked)}
      />
      <Failure error={set.error} />
    </>
  );
}
