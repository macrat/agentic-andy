// タスクの一覧と詳細。詳細ではシナリオをフローで示し、その場で編集できる。
import { useEffect, useState } from "preact/hooks";
import { api, errorText, useAction, useCheck, useLive, type Scenario, type TaskRow, type TaskSpec, type TaskView, type Trigger } from "./api";
import { DataFlow } from "./DataFlow";
import { errorMarks, Flow } from "./Flow";
import { authorLabel, StatusIcon, statusLabel, timeText, triggerKind, triggerText } from "./labels";
import { navigate } from "./route";

export function TaskList({ selected }: { selected?: string }) {
  const [tasks, error] = useLive(() => api.tasks(), ["tasks", "runs"]);
  const [importError, setImportError] = useState<string>();
  const importTask = () => api.importTask().then((r) => { setImportError(undefined); if (r?.task) navigate(`/tasks/${r.task.id}`); }, (e) => setImportError(errorText(e)));
  return (
    <div class="sidebar">
      <div class="sidebar-head">
        <span>タスク</span>
        <span class="sidebar-tools">
          <button title="新しいタスク" onClick={() => navigate("/tasks/new")}><i class="codicon codicon-add" /></button>
          <button title="インポート" onClick={importTask}><i class="codicon codicon-cloud-download" /></button>
        </span>
      </div>
      {(error || importError) && <div class="error-text">{error ?? importError}</div>}
      {tasks?.length === 0 && <div class="muted pad">タスクはまだありません。チャットで頼むか、+ で作ってください。</div>}
      <div class="task-list">
        {tasks?.map((t) => <Row key={t.id} t={t} selected={t.id === selected} />)}
      </div>
    </div>
  );
}

function Row({ t, selected }: { t: TaskRow; selected: boolean }) {
  return (
    <div class={`task-row${selected ? " selected" : ""}${t.enabled ? "" : " disabled"}`} onClick={() => navigate(`/tasks/${t.id}`)}>
      <div class="task-row-title">
        {t.running > 0 ? <i class="codicon codicon-sync codicon-modifier-spin" title="実行中" />
          : t.lastStatus ? <StatusIcon status={t.lastStatus} title={`前回: ${statusLabel[t.lastStatus]}`} />
          : <i class="codicon codicon-circle-large-outline" />}
        <span>{t.title}</span>
        {t.pending && <span class="badge warn">承認待ち</span>}
        {!t.enabled && <span class="badge">無効</span>}
      </div>
      <div class="task-row-sub">
        {t.triggers.map(triggerText).join("、") || "手動"}
        {t.nextRun && ` ・ 次回 ${timeText(t.nextRun)}`}
        {t.waiting.length > 0 && ` ・ 待機中(${t.waiting.map(timeText).join("、")} に再開)`}
      </div>
      {t.problem && <div class="error-text">{t.problem}</div>}
    </div>
  );
}

const emptyScenario: Scenario = { steps: [] };

export function TaskDetail({ id }: { id: string }) {
  const isNew = id === "new";
  const [task, loadError] = useLive(() => (isNew ? Promise.resolve(undefined) : api.task(id)), ["tasks", "runs"], [id]);
  const [runs] = useLive(() => (isNew ? Promise.resolve([]) : api.runs(id, 20)), ["runs"], [id]);
  // 画面はタスクごとに作り直す(App の key)ので、新しいタスクは最初から下書きで始める。
  const [draft, setDraft] = useState<TaskSpec | undefined>(() => (isNew ? newDraft() : undefined));
  const [error, busy, act] = useAction();
  const [showFlow, setShowFlow] = useState(true);
  const [showJson, setShowJson] = useState(false);

  // 編集中は、保存する前にエラーを示す。
  const [problems, setProblems] = useCheck(draft?.scenario, draft?.triggers);
  const reset = (d?: TaskSpec) => setDraft(d);

  if (!isNew && !task) return <div class="page">{loadError && <div class="error-text">{loadError}</div>}</div>;
  // 直して保存すると、読めなかったものを失ったり、承認を待つ変更を承認なしで動かしたりするときは直させない。
  const locked = task?.active?.problem
    ? "動いているバージョンに読めないところがあるので、ここでは直せません(保存すると読めなかったものを失います)。直すときはチャットで頼むか、タスクを削除して作り直してください。"
    : task && !task.active && task.pending
      ? "承認を待つバージョンしかないので、ここでは直せません。直すときはチャットの承認カードで直します。"
      : undefined;
  const shown = draft ?? fromTask(task!);
  const report = draft ? problems : task?.active?.report;
  const marks = errorMarks(draft ? problems?.errors : undefined);
  const lastFailed = runs?.find((r) => r.status === "failed" && !r.endedAt);
  const edit = (patch: Partial<TaskSpec>) => { if (!locked) setDraft({ ...shown, ...patch }); };
  const save = () => act(async () => {
    const res = await api.saveTask(isNew ? "" : id, shown);
    if (res.problems) { setProblems(res.problems); throw new Error("シナリオにエラーがあるので保存できません。"); }
    // 新しいタスクは、保存したタスクの画面に移れば作り直される(下書きを先に消すと、タスクのないまま描いてしまう)。
    if (isNew) navigate(`/tasks/${res.task!.id}`);
    else setDraft(undefined);
  });

  return (
    <div class="page task-detail">
      <div class="page-head">
        <input class="title-input" value={shown.title} placeholder="タイトル" readOnly={!!locked} onInput={(e) => edit({ title: (e.target as HTMLInputElement).value })} />
        {!isNew && task && (
          <div class="page-tools">
            <label class="switch" title="有効・無効">
              <input type="checkbox" checked={task.enabled} disabled={busy} onChange={(e) => act(() => api.setEnabled(id, (e.target as HTMLInputElement).checked))} />
              {task.enabled ? "有効" : "無効"}
            </label>
            <button disabled={busy || !task.activeVersion} onClick={() => act(() => api.runTask(id))}><i class="codicon codicon-play" /> 今すぐ実行</button>
            <button title="エクスポート" disabled={busy || !task.activeVersion} onClick={() => act(() => api.exportTask(id))}><i class="codicon codicon-cloud-upload" /></button>
            <DeleteButton busy={busy} onDelete={() => act(() => api.deleteTask(id).then(() => navigate("/tasks")))} />
          </div>
        )}
      </div>
      <textarea class="desc-input" value={shown.description} placeholder="説明文" rows={2} readOnly={!!locked} onInput={(e) => edit({ description: (e.target as HTMLTextAreaElement).value })} />
      {task?.pending && (
        <div class="notice warn">
          <i class="codicon codicon-shield" /> バージョン {task.pending.version}({authorLabel[task.pending.author]}による変更)が承認を待っています。承認はチャットのカードで行います。承認されるまでは{task.activeVersion ? `バージョン ${task.activeVersion} が動きます` : "動きません"}。
        </div>
      )}
      {draft && (
        <div class="notice">
          <i class="codicon codicon-edit" /> 編集中です。
          <button class="primary" disabled={busy || !!locked} onClick={save}>保存</button>
          {!isNew && <button onClick={() => reset()}>キャンセル</button>}
        </div>
      )}
      {[task?.active, task?.pending].map((v) => v?.problem && <div class="error-text" key={v.version}>バージョン {v.version}: {v.problem}</div>)}
      {locked && <div class="notice"><i class="codicon codicon-lock" /> {locked}</div>}
      {loadError && <div class="error-text">{loadError}</div>}
      {error && <div class="error-text">{error}</div>}
      {marks.general.map((m, i) => <div class="error-text" key={i}>{m}</div>)}

      <fieldset class="plain" disabled={!!locked}>
        <h3>起動のきっかけ</h3>
        <TriggersEditor triggers={shown.triggers} onChange={(triggers) => edit({ triggers })} />
        <label class="check"><input type="checkbox" checked={shown.browserVisible} onChange={(e) => edit({ browserVisible: (e.target as HTMLInputElement).checked })} /> 実行中のブラウザの画面を表示する</label>
      </fieldset>

      <h3>
        <button class="link" onClick={() => setShowFlow(!showFlow)}><i class={`codicon codicon-chevron-${showFlow ? "down" : "right"}`} /> シナリオ</button>
        <button class="link small" onClick={() => setShowJson(!showJson)}>{showJson ? "フローで見る" : "JSON で見る"}</button>
      </h3>
      {showFlow && (showJson
        ? <JsonEditor value={shown.scenario} readOnly={!!locked} onChange={(scenario) => edit({ scenario })} />
        : <Flow scenario={shown.scenario} onChange={locked ? undefined : (scenario) => edit({ scenario })}
            marks={{ errors: marks.byStep, stopped: draft ? undefined : lastFailed?.errorStep, stoppedReason: lastFailed?.error }} />)}

      {report && <><h3>読むもの・送るもの</h3><DataFlow report={report} /></>}

      {!isNew && (
        <>
          <h3>最近の実行</h3>
          {runs?.length === 0 && <div class="muted">まだ実行していません。</div>}
          <table class="runs">
            <tbody>
              {runs?.map((r) => (
                <tr key={r.id} onClick={() => navigate(`/runs/${r.id}`)}>
                  <td><StatusIcon status={r.status} /> {statusLabel[r.status]}</td>
                  <td>{timeText(r.startedAt)}</td>
                  <td class="muted">{triggerKind(r.trigger)}</td>
                  <td class="muted ellipsis">{r.status === "waiting" ? `${timeText(r.waitUntil)} に再開` : r.error ?? ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
    </div>
  );
}

function newDraft(): TaskSpec {
  return { title: "", description: "", scenario: emptyScenario, triggers: [], browserVisible: false };
}

// fromTask は、タスクを今のまま描くためのもの(動いているバージョンがなければ、承認を待つバージョンを見せる)。
function fromTask(t: TaskView): TaskSpec {
  const v = t.active ?? t.pending;
  return { title: t.title, description: t.description, scenario: v?.scenario ?? emptyScenario, triggers: v?.triggers ?? [], browserVisible: t.browserVisible };
}

function DeleteButton({ onDelete, busy }: { onDelete: () => void; busy: boolean }) {
  const [confirm, setConfirm] = useState(false);
  if (confirm) {
    return (
      <span class="confirm">
        削除しますか?
        <button class="danger" disabled={busy} onClick={onDelete}>削除</button>
        <button onClick={() => setConfirm(false)}>キャンセル</button>
      </span>
    );
  }
  return <button title="削除" onClick={() => setConfirm(true)}><i class="codicon codicon-trash" /></button>;
}

function TriggersEditor({ triggers, onChange }: { triggers: Trigger[]; onChange: (t: Trigger[]) => void }) {
  const set = (i: number, t: Trigger) => onChange(triggers.map((x, j) => (j === i ? t : x)));
  return (
    <div class="triggers">
      {triggers.length === 0 && <div class="muted">なし(手動でだけ実行)</div>}
      {triggers.map((t, i) => (
        <div class="row" key={i}>
          <select value={t.type} onChange={(e) => set(i, (e.target as HTMLSelectElement).value === "schedule" ? { type: "schedule", cron: "0 9 * * *" } : { type: "folder", folder: "" })}>
            <option value="schedule">スケジュール</option>
            <option value="folder">監視フォルダ</option>
          </select>
          {t.type === "schedule"
            ? <input value={t.cron} placeholder="分 時 日 月 曜日(例: 0 9 * * 1-5)" onInput={(e) => set(i, { ...t, cron: (e.target as HTMLInputElement).value })} />
            : <>
              <input value={t.folder} placeholder="フォルダの絶対パス" onInput={(e) => set(i, { ...t, folder: (e.target as HTMLInputElement).value })} />
              <input value={t.pattern ?? ""} placeholder="ファイルの名前(例: *.pdf。空ならすべて)" aria-label="ファイルの名前のパターン"
                onInput={(e) => set(i, { ...t, pattern: (e.target as HTMLInputElement).value || undefined })} />
            </>}
          <span class="muted">{t.type === "schedule" ? triggerText(t) : ""}</span>
          <button title="削除" onClick={() => onChange(triggers.filter((_, j) => j !== i))}><i class="codicon codicon-close" /></button>
        </div>
      ))}
      <button class="link" onClick={() => onChange([...triggers, { type: "schedule", cron: "0 9 * * *" }])}><i class="codicon codicon-add" /> きっかけを足す</button>
    </div>
  );
}

function JsonEditor({ value, readOnly, onChange }: { value: Scenario; readOnly?: boolean; onChange: (s: Scenario) => void }) {
  // 読み直すたびに value は別のものになるので、中身が変わったときだけ書き直す(打ちかけの文字を消さない)。
  const initial = JSON.stringify(value, null, 2);
  const [text, setText] = useState(initial);
  const [error, setError] = useState<string>();
  useEffect(() => setText(initial), [initial]);
  return (
    <div class="json-editor">
      <textarea spellcheck={false} value={text} readOnly={readOnly} rows={Math.min(40, text.split("\n").length + 1)}
        onInput={(e) => setText((e.target as HTMLTextAreaElement).value)}
        onBlur={() => {
          try {
            const v = JSON.parse(text);
            setError(undefined);
            if (JSON.stringify(v) !== JSON.stringify(value)) onChange(v);
          } catch (e) {
            setError(errorText(e));
          }
        }} />
      {error && <div class="error-text">{error}</div>}
    </div>
  );
}
