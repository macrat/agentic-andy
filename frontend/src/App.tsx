import { VscodeBadge } from "@vscode-elements/react-elements";
import { type ReactNode, useState } from "react";
import { Link, Route, Switch, useLocation } from "wouter";
import { Chat } from "./Chat.tsx";
import { useLiveUpdates, useRuns, useSettings, useTasks } from "./queries.ts";
import { RunDetail } from "./RunDetail.tsx";
import { SettingsView, Welcome } from "./Settings.tsx";
import { TaskDetail, TaskList } from "./Tasks.tsx";
import { Icon } from "./ui.tsx";

/** 今の画面を指していれば aria-current を付ける、アクティビティバーのリンク。 */
function NavLink(
  { href, title, children }: { href: string; title: string; children: ReactNode },
) {
  const [location] = useLocation();
  const current = href === "/" ? location === "/" : location.startsWith(href);
  return (
    <Link
      href={href}
      title={title}
      aria-label={title}
      aria-current={current ? "page" : undefined}
    >
      {children}
    </Link>
  );
}

function StatusBar() {
  const { data, isError } = useRuns();
  const running = data?.filter((r) => r.state === "running").length ?? 0;
  return (
    <footer className="statusbar">
      {isError
        ? (
          <span className="error">
            <Icon name="debug-disconnect" /> サーバーに繋がりません
          </span>
        )
        : (
          <span>
            <Icon name="sync" /> 実行中 {running}
          </span>
        )}
    </footer>
  );
}

/** ホームはチャット。ほかの画面では、チャットを右に開いたまま見ながら頼める。初めてならチャットより先に LLM を設定する。 */
export function App() {
  useLiveUpdates();
  const [location] = useLocation();
  const [side, setSide] = useState(true);
  const settings = useSettings().data;
  const pending = useTasks().data?.filter((t) => t.pending).length;
  const home = location === "/";
  if (settings && !settings.llm?.model && !location.startsWith("/settings")) {
    return (
      <div className="shell">
        <main className="main">
          <Welcome settings={settings} />
        </main>
      </div>
    );
  }
  return (
    <div className="shell">
      <nav className="activity">
        <NavLink href="/" title="チャット">
          <Icon name="comment-discussion" />
        </NavLink>
        <NavLink href="/tasks" title="タスク">
          <Icon name="checklist" />
          {!!pending && <VscodeBadge variant="counter">{pending}</VscodeBadge>}
        </NavLink>
        <span className="spacer" />
        {!home && (
          <button
            type="button"
            title="チャットを横に開く"
            aria-label="チャットを横に開く"
            aria-pressed={side}
            onClick={() => setSide(!side)}
          >
            <Icon name="layout-sidebar-right" />
          </button>
        )}
        <NavLink href="/settings" title="設定">
          <Icon name="settings-gear" />
        </NavLink>
      </nav>
      <main className="main">
        <Switch>
          <Route path="/">
            <Chat />
          </Route>
          <Route path="/tasks" component={TaskList} />
          <Route path="/tasks/:name">
            {({ name }) => <TaskDetail key={name} name={name} />}
          </Route>
          <Route path="/runs/:id">
            {({ id }) => <RunDetail key={id} id={id} />}
          </Route>
          <Route path="/settings" component={SettingsView} />
        </Switch>
      </main>
      {!home && side && <Chat side />}
      <StatusBar />
    </div>
  );
}
