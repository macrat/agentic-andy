import { VscodeCheckbox } from "@vscode-elements/react-elements";
import type { ReactNode } from "react";
import { Link } from "wouter";
import { problemsOf, type RunSummary } from "./api.ts";
import {
  states,
  useScheduler,
  useSetEnabled,
  useSetPaused,
  when,
} from "./queries.ts";

export const Icon = ({ name, slot }: { name: string; slot?: string }) => (
  <i className={`codicon codicon-${name}`} slot={slot} aria-hidden />
);

/** 失敗した操作の誤り。位置があれば添える。失敗していなければ何も出さない。 */
export const Failure = ({ error }: { error: unknown }) =>
  error
    ? problemsOf(error).map((p, i) => (
      <p key={i} className="problem">
        <Icon name="error" />
        <span>{p.message}</span>
        {p.path && <span className="path">{p.path}</span>}
      </p>
    ))
    : null;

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
    {run.trial && "試し · "}
    {states[run.state].label} · {when(run.createdAt)}
  </Link>
);

/** タスクを有効か無効にするスイッチ。承認済みの版がなければ出さない。 */
export function EnabledToggle(
  { task }: { task: { name: string; approved: boolean; enabled: boolean } },
) {
  const set = useSetEnabled(task.name);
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

/** すべてのタスクの定期起動を一時停止するスイッチ。動いている実行と、手で動かす実行は止めない。 */
export function PauseToggle() {
  const paused = useScheduler().data?.paused;
  const set = useSetPaused();
  if (paused === undefined) return null;
  return (
    <>
      <VscodeCheckbox
        toggle
        label="すべて一時停止"
        checked={paused}
        disabled={set.isPending}
        onChange={(e) => set.mutate((e.target as HTMLInputElement).checked)}
      />
      <Failure error={set.error} />
    </>
  );
}
