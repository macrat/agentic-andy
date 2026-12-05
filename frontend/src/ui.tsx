import { VscodeCheckbox } from "@vscode-elements/react-elements";
import type { UseMutationResult } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "wouter";
import { problemsOf, type RunSummary, type Trigger } from "./api.ts";
import {
  runLabel,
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

/** 自動で起動するきっかけ。なければ頼んだときだけ動く。 */
export const TriggerLabel = ({ trigger }: { trigger?: Trigger }) =>
  trigger?.watch
    ? (
      <>
        フォルダ <code>{trigger.watch.folder}</code> に <code>{trigger.watch.pattern}</code>{" "}
        が置かれるか変わったとき
      </>
    )
    : trigger?.schedule
    ? <>スケジュール <code>{trigger.schedule}</code></>
    : <>頼んだとき</>;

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
    {runLabel(run)} · {when(run.createdAt)}
  </Link>
);

/** 実行へのリンクと、失敗していればその理由。 */
export const RunResult = ({ run }: { run: RunSummary }) => (
  <>
    <RunLink run={run} />
    {run.error && <span className="error"> {run.error.message}</span>}
  </>
);

/** 切り替えて、すぐ API に送るスイッチ。送れなければ理由を添える。 */
function Switch(
  { label, ariaLabel, checked, set }: {
    label: string;
    ariaLabel?: string;
    checked: boolean;
    set: UseMutationResult<unknown, Error, boolean>;
  },
) {
  return (
    <>
      <VscodeCheckbox
        toggle
        label={label}
        aria-label={ariaLabel}
        checked={checked}
        disabled={set.isPending}
        onChange={(e) => set.mutate((e.target as HTMLInputElement).checked)}
      />
      <Failure error={set.error} />
    </>
  );
}

/** タスクを有効か無効にするスイッチ。承認済みの版がなければ出さない。 */
export function EnabledToggle(
  { task }: { task: { name: string; approved: boolean; enabled: boolean } },
) {
  const set = useSetEnabled(task.name);
  if (!task.approved) return null;
  return (
    <Switch
      label="有効"
      ariaLabel={`${task.name} を有効にする`}
      checked={task.enabled}
      set={set}
    />
  );
}

/** すべてのタスクの自動の起動を一時停止するスイッチ。動いている実行と、手で動かす実行は止めない。 */
export function PauseToggle() {
  const paused = useScheduler().data?.paused;
  const set = useSetPaused();
  if (paused === undefined) return null;
  return <Switch label="すべて一時停止" checked={paused} set={set} />;
}
