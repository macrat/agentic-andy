import { VscodeBadge, VscodeButton } from "@vscode-elements/react-elements";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useRef } from "react";
import { Link, useLocation } from "wouter";
import { api, pretty, type Revision, type TaskDocument } from "./api.ts";
import { Artifacts } from "./Artifacts.tsx";
import { Approval, Facts } from "./Review.tsx";
import {
  useTask,
  useTaskArtifacts,
  useTaskRuns,
  useTasks,
  when,
} from "./queries.ts";
import {
  EnabledToggle,
  Failure,
  Header,
  Icon,
  PauseToggle,
  RunLink,
} from "./ui.tsx";

/**
 * タスクを JSON のファイルから読み込む。ファイル名がタスクの名前になり、下書きとして置くので、
 * 登録と同じく承認するまで動かない。秘密情報はファイルに入らないので、足りなければ設定で登録する。
 */
function Import() {
  const [, navigate] = useLocation();
  const client = useQueryClient();
  const input = useRef<HTMLInputElement>(null);
  const load = useMutation({
    mutationFn: async (file: File) => {
      const name = file.name.replace(/\.json$/i, "");
      let task: TaskDocument;
      try {
        task = JSON.parse(await file.text());
      } catch {
        throw new Error(`${file.name} は JSON ではありません`);
      }
      await api(`/tasks/${encodeURIComponent(name)}/draft`, "PUT", task);
      return name;
    },
    onSuccess: (name) => {
      client.invalidateQueries({ queryKey: ["tasks"] });
      navigate(`/tasks/${name}`);
    },
  });
  return (
    <>
      <input
        ref={input}
        type="file"
        accept=".json,application/json"
        hidden
        aria-label="読み込むタスクのファイル"
        onChange={(e) => {
          const file = e.target.files?.[0];
          if (file) load.mutate(file);
          e.target.value = "";
        }}
      />
      <VscodeButton
        secondary
        disabled={load.isPending}
        onClick={() => input.current?.click()}
      >
        <Icon name="cloud-upload" slot="content-before" /> 読み込む
      </VscodeButton>
      <Failure error={load.error} />
    </>
  );
}

/** ファイルを Base64 にする(data: URL の後ろ半分)。 */
const base64 = (file: File) =>
  new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve((reader.result as string).split(",")[1]);
    reader.onerror = () => reject(reader.error);
    reader.readAsDataURL(file);
  });

/** タスクに渡すファイル(テンプレートなど)を、タスクのアーティファクトとして置く。同じ名前は置き換える。 */
function Upload({ name }: { name: string }) {
  const client = useQueryClient();
  const input = useRef<HTMLInputElement>(null);
  const put = useMutation({
    mutationFn: async (file: File) =>
      api(
        `/tasks/${name}/artifacts/${encodeURIComponent(file.name)}`,
        "PUT",
        { content: await base64(file) },
      ),
    onSuccess: () =>
      client.invalidateQueries({ queryKey: ["tasks", name, "artifacts"] }),
  });
  return (
    <>
      <input
        ref={input}
        type="file"
        hidden
        aria-label="タスクに渡すファイル"
        onChange={(e) => {
          const file = e.target.files?.[0];
          if (file) put.mutate(file);
          e.target.value = "";
        }}
      />
      <VscodeButton
        secondary
        disabled={put.isPending}
        onClick={() => input.current?.click()}
      >
        <Icon name="add" slot="content-before" /> ファイルを渡す
      </VscodeButton>
      <Failure error={put.error} />
    </>
  );
}

/** タスクの承認済みの版を、読み込める形の JSON ファイルにして保存させる。秘密情報は名前だけで、値は入らない。 */
function exportTask(name: string, { trigger, scenario }: Revision) {
  const body: TaskDocument = trigger ? { trigger, scenario } : { scenario };
  const a = document.createElement("a");
  a.href = URL.createObjectURL(
    new Blob([pretty(body)], { type: "application/json" }),
  );
  a.download = `${name}.json`;
  a.click();
  URL.revokeObjectURL(a.href);
}

/** すべてのタスクの、有効か、いつ動くか、前回どうだったか。 */
export function TaskList() {
  const { data: tasks, error } = useTasks();
  return (
    <>
      <Header icon="checklist" title="タスク">
        <PauseToggle />
        <Import />
      </Header>
      <div className="scroll">
        <Failure error={error} />
        {tasks?.length === 0 && (
          <p className="empty">
            まだタスクはありません。チャットでやりたいことを頼むと、コーディネーターがタスクを作ります。
          </p>
        )}
        {!!tasks?.length && (
          <table className="grid tasks">
            <thead>
              <tr>
                <th>タスク</th>
                <th>起動</th>
                <th>次回</th>
                <th>前回</th>
                <th>有効</th>
              </tr>
            </thead>
            <tbody>
              {tasks.map((t) => (
                <tr key={t.name}>
                  <td>
                    <Link href={`/tasks/${t.name}`}>{t.name}</Link>
                    {t.pending && <VscodeBadge>承認待ち</VscodeBadge>}
                  </td>
                  <td>
                    {t.trigger ? <code>{t.trigger.schedule}</code> : "頼んだとき"}
                  </td>
                  <td>{when(t.next)}</td>
                  <td>{t.last && <RunLink run={t.last} />}</td>
                  <td>
                    <EnabledToggle task={t} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </>
  );
}

/** タスクの中身と承認、最近の実行。変更や削除はチャットで頼む。 */
export function TaskDetail({ name }: { name: string }) {
  const { data: task, error } = useTask(name);
  const runs = useTaskRuns(name).data?.slice(0, 10);
  const artifacts = useTaskArtifacts(name).data;
  if (error) return <Failure error={error} />;
  if (!task) return null;
  const { current, draft } = task;
  return (
    <>
      <Header icon="checklist" title={name}>
        <EnabledToggle task={task} />
        {current && (
          <VscodeButton secondary onClick={() => exportTask(name, current)}>
            <Icon name="cloud-download" slot="content-before" /> 書き出す
          </VscodeButton>
        )}
      </Header>
      <div className="scroll">
        {draft && <Approval task={{ ...task, draft }} />}
        {current && (
          <section className="section">
            <h2>{draft ? "今の版" : "内容"}</h2>
            <Facts revision={current} next={task.next} />
          </section>
        )}
        <section className="section">
          <h2>最近の実行</h2>
          {runs?.length
            ? (
              <ul className="runs">
                {runs.map((r) => (
                  <li key={r.id}>
                    <RunLink run={r} />
                    {r.error && <span className="error"> {r.error.message}</span>}
                  </li>
                ))}
              </ul>
            )
            : <p className="empty">まだ動いていません。</p>}
        </section>
        <section className="section">
          <h2>アーティファクト</h2>
          <p className="description">
            タスクが残したファイルと、タスクに渡したファイルです。
          </p>
          <Artifacts artifacts={artifacts ?? []} />
          <Upload name={name} />
        </section>
      </div>
    </>
  );
}
