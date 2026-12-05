// タスクの一覧と詳細。詳細ではシナリオをフローで示し、その場で編集できる。
import { useEffect, useMemo, useState } from "preact/hooks";
import { api, errorText, useLive, type Report, type Scenario, type TaskView, type Trigger } from "./api";
import { DataFlow } from "./DataFlow";
import { errorMarks, Flow } from "./Flow";
import { authorLabel, statusIcon, statusLabel, timeText, triggerKind, triggerText } from "./labels";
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
        {tasks?.map((t) => <TaskRow key={t.id} t={t} selected={t.id === selected} />)}
      </div>
    </div>
  );
}

function TaskRow({ t, selected }: { t: TaskView; selected: boolean }) {
  const triggers = t.active?.triggers ?? [];
  return (
    <div class={`task-row${selected ? " selected" : ""}${t.enabled ? "" : " disabled"}`} onClick={() => navigate(`/tasks/${t.id}`)}>
      <div class="task-row-title">
        {t.running > 0 ? <i class="codicon codicon-sync codicon-modifier-spin" title="実行中" />
          : t.lastRun ? <i class={`codicon codicon-${statusIcon[t.lastRun.status].replace("~spin", "")} st-${t.lastRun.status}`} title={`前回: ${statusLabel[t.lastRun.status]}`} />
          : <i class="codicon codicon-circle-large-outline" />}
        <span>{t.title}</span>
        {t.pending && <span class="badge warn">承認待ち</span>}
        {!t.enabled && <span class="badge">無効</span>}
      </div>
      <div class="task-row-sub">
        {triggers.map(triggerText).join("、") || "手動"}
        {t.nextRun && ` ・ 次回 ${timeText(t.nextRun)}`}
        {t.waiting.length > 0 && ` ・ 待機中(${t.waiting.map(timeText).join("、")} に再開)`}
      </div>
    </div>
  );
}

const emptyScenario: Scenario = { steps: [] };

export function TaskDetail({ id }: { id: string }) {
  const isNew = id === "new";
  const [task, loadError] = useLive(() => (isNew ? Promise.resolve(undefined) : api.task(id)), ["tasks", "runs"], [id]);
  const [runs] = useLive(() => (isNew ? Promise.resolve([]) : api.runs(id, 20)), ["runs"], [id]);
  const [draft, setDraft] = useState<Draft>();
  const [problems, setProblems] = useState<Report>();
  const [error, setError] = useState<string>();
  const [showFlow, setShowFlow] = useState(true);
  const [showJson, setShowJson] = useState(false);

  useEffect(() => { setDraft(isNew ? newDraft() : undefined); setProblems(undefined); setError(undefined); }, [id]);

  // 編集中は、保存する前に誤りを示す。
  useEffect(() => {
    if (!draft) return;
    const t = setTimeout(() => api.check(JSON.stringify(draft.scenario), draft.triggers).then(setProblems, () => {}), 300);
    return () => clearTimeout(t);
  }, [draft?.scenario, draft?.triggers]);

  if (loadError) return <div class="page"><div class="error-text">{loadError}</div></div>;
  if (!isNew && !task) return <div class="page" />;
  const shown = draft ?? fromTask(task!);
  const report = draft ? problems : task?.active?.report;
  const marks = errorMarks(draft ? problems?.errors : undefined);
  const lastFailed = runs?.find((r) => r.status === "failed" && !r.endedAt);
  const edit = (patch: Partial<Draft>) => setDraft({ ...shown, ...patch });
  const save = async () => {
    setError(undefined);
    try {
      const res = await api.saveTask(isNew ? "" : id, shown.title, shown.description, JSON.stringify(shown.scenario), shown.triggers, shown.browserVisible);
      if (res.problems) { setProblems(res.problems); setError("シナリオに誤りがあるので保存できません。"); return; }
      setDraft(undefined);
      if (isNew && res.task) navigate(`/tasks/${res.task.id}`);
    } catch (e) {
      setError(errorText(e));
    }
  };
  const act = (fn: () => Promise<unknown>) => fn().then(() => setError(undefined), (e) => setError(errorText(e)));

  return (
    <div class="page task-detail">
      <div class="page-head">
        <input class="title-input" value={shown.title} placeholder="タイトル" onInput={(e) => edit({ title: (e.target as HTMLInputElement).value })} />
        {!isNew && task && (
          <div class="page-tools">
            <label class="switch" title="有効・無効">
              <input type="checkbox" checked={task.enabled} onChange={(e) => act(() => api.setEnabled(id, (e.target as HTMLInputElement).checked))} />
              {task.enabled ? "有効" : "無効"}
            </label>
            <button disabled={!task.activeVersion} onClick={() => act(() => api.runTask(id))}><i class="codicon codicon-play" /> 今すぐ実行</button>
            <button title="エクスポート" disabled={!task.activeVersion} onClick={() => act(() => api.exportTask(id))}><i class="codicon codicon-cloud-upload" /></button>
            <DeleteButton onDelete={() => act(() => api.deleteTask(id).then(() => navigate("/tasks")))} />
          </div>
        )}
      </div>
      <textarea class="desc-input" value={shown.description} placeholder="説明文" rows={2} onInput={(e) => edit({ description: (e.target as HTMLTextAreaElement).value })} />
      {task?.pending && (
        <div class="notice warn">
          <i class="codicon codicon-shield" /> バージョン {task.pending.version}({authorLabel[task.pending.author]}による変更)が承認を待っています。承認はチャットのカードで行います。承認されるまでは{task.activeVersion ? `バージョン ${task.activeVersion} が動きます` : "動きません"}。
        </div>
      )}
      {draft && (
        <div class="notice">
          <i class="codicon codicon-edit" /> 編集中です。
          <button class="primary" onClick={save}>保存</button>
          {!isNew && <button onClick={() => { setDraft(undefined); setProblems(undefined); setError(undefined); }}>キャンセル</button>}
        </div>
      )}
      {error && <div class="error-text">{error}</div>}
      {marks.general.map((m) => <div class="error-text">{m}</div>)}

      <h3>起動のきっかけ</h3>
      <TriggersEditor triggers={shown.triggers} onChange={(triggers) => edit({ triggers })} />
      <label class="check"><input type="checkbox" checked={shown.browserVisible} onChange={(e) => edit({ browserVisible: (e.target as HTMLInputElement).checked })} /> 実行中のブラウザの画面を表示する</label>

      <h3>
        <button class="link" onClick={() => setShowFlow(!showFlow)}><i class={`codicon codicon-chevron-${showFlow ? "down" : "right"}`} /> シナリオ</button>
        <button class="link small" onClick={() => setShowJson(!showJson)}>{showJson ? "フローで見る" : "JSON で見る"}</button>
      </h3>
      {showFlow && (showJson
        ? <JsonEditor value={shown.scenario} onChange={(scenario) => edit({ scenario })} />
        : <Flow scenario={shown.scenario} onChange={(scenario) => edit({ scenario })}
            marks={{ errors: marks.byStep, stopped: draft ? undefined : lastFailed?.errorStep, stoppedReason: lastFailed?.error }} />)}

      {report && <><h3>読むもの・送るもの</h3><DataFlow report={report} /></>}

      {!isNew && (
        <>
          <h3>最近の実行</h3>
          {runs?.length === 0 && <div class="muted">まだ実行していません。</div>}
          <table class="runs">
            <tbody>
              {runs?.map((r) => (
                <tr onClick={() => navigate(`/runs/${r.id}`)}>
                  <td><i class={`codicon codicon-${statusIcon[r.status].replace("~spin", "")} st-${r.status}`} /> {statusLabel[r.status]}</td>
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

type Draft = { title: string; description: string; scenario: Scenario; triggers: Trigger[]; browserVisible: boolean };

function newDraft(): Draft {
  return { title: "", description: "", scenario: emptyScenario, triggers: [], browserVisible: false };
}

function fromTask(t: TaskView): Draft {
  const v = t.active ?? t.pending;
  return { title: t.title, description: t.description, scenario: v?.scenario ?? emptyScenario, triggers: v?.triggers ?? [], browserVisible: t.browserVisible };
}

function DeleteButton({ onDelete }: { onDelete: () => void }) {
  const [confirm, setConfirm] = useState(false);
  if (confirm) {
    return (
      <span class="confirm">
        削除しますか?
        <button class="danger" onClick={onDelete}>削除</button>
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
        <div class="row">
          <select value={t.type} onChange={(e) => set(i, (e.target as HTMLSelectElement).value === "schedule" ? { type: "schedule", cron: "0 9 * * *" } : { type: "folder", folder: "" })}>
            <option value="schedule">スケジュール</option>
            <option value="folder">監視フォルダ</option>
          </select>
          {t.type === "schedule"
            ? <input value={t.cron} placeholder="分 時 日 月 曜日(例: 0 9 * * 1-5)" onInput={(e) => set(i, { ...t, cron: (e.target as HTMLInputElement).value })} />
            : <input value={t.folder} placeholder="フォルダの絶対パス" onInput={(e) => set(i, { ...t, folder: (e.target as HTMLInputElement).value })} />}
          <span class="muted">{t.type === "schedule" ? triggerText(t) : ""}</span>
          <button title="削除" onClick={() => onChange(triggers.filter((_, j) => j !== i))}><i class="codicon codicon-close" /></button>
        </div>
      ))}
      <button class="link" onClick={() => onChange([...triggers, { type: "schedule", cron: "0 9 * * *" }])}><i class="codicon codicon-add" /> きっかけを足す</button>
    </div>
  );
}

function JsonEditor({ value, onChange }: { value: Scenario; onChange: (s: Scenario) => void }) {
  const initial = useMemo(() => JSON.stringify(value, null, 2), [value]);
  const [text, setText] = useState(initial);
  const [error, setError] = useState<string>();
  useEffect(() => setText(initial), [initial]);
  return (
    <div class="json-editor">
      <textarea spellcheck={false} value={text} rows={Math.min(40, text.split("\n").length + 1)}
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
