import { VscodeBadge } from "@vscode-elements/react-elements";
import { type ReactNode, useState } from "react";
import { Link, Route, Switch, useLocation } from "wouter";
import { Chat } from "./Chat.tsx";
import {
  stateIcon,
  useDrafts,
  useRuns,
  useScenarioSchema,
  useScenarios,
} from "./queries.ts";
import { RunView } from "./RunView.tsx";
import { ScenarioView } from "./ScenarioView.tsx";
import { SettingsView } from "./SettingsView.tsx";
import { Icon } from "./ui.tsx";

/** 今の画面を指していれば aria-current を付けるリンク。prefix なら下の階層も含む。 */
function NavLink(
  { href, prefix, children, ...props }: {
    href: string;
    prefix?: boolean;
    children: ReactNode;
    className?: string;
    title?: string;
  },
) {
  const [location] = useLocation();
  const current = prefix ? location.startsWith(href) : location === href;
  return (
    <Link
      href={href}
      aria-label={props.title}
      aria-current={current ? "page" : undefined}
      {...props}
    >
      {children}
    </Link>
  );
}

function Row(
  { href, icon, name, detail }: {
    href: string;
    icon: string;
    name: string;
    detail?: string;
  },
) {
  return (
    <NavLink href={href} className="row">
      <Icon name={icon} />
      <span className="name">{name}</span>
      {detail && <span className="detail">{detail}</span>}
    </NavLink>
  );
}

/** 読み込んだ一覧。空なら empty を出す。 */
function List<T>(
  { items, empty, children }: {
    items?: T[];
    empty: string;
    children: (item: T) => ReactNode;
  },
) {
  if (items?.length === 0) return <p className="empty">{empty}</p>;
  return items?.map(children);
}

function ScenarioList() {
  const drafts = useDrafts();
  const scenarios = useScenarios();
  return (
    <>
      <h2>シナリオ</h2>
      <h3>
        承認待ち
        {!!drafts.data?.length && (
          <VscodeBadge variant="counter">{drafts.data.length}</VscodeBadge>
        )}
      </h3>
      <List items={drafts.data} empty="ありません">
        {({ scenario }) => (
          <Row
            key={scenario.name}
            href={`/drafts/${scenario.name}`}
            icon="git-pull-request-draft"
            name={scenario.name}
          />
        )}
      </List>
      <h3>承認済み</h3>
      <List items={scenarios.data} empty="ありません">
        {(s) => (
          <Row
            key={s.name}
            href={`/scenarios/${s.name}`}
            icon="symbol-event"
            name={s.name}
            detail={s.schedule}
          />
        )}
      </List>
    </>
  );
}

function RunList() {
  const { data } = useRuns();
  return (
    <>
      <h2>実行</h2>
      <List items={data} empty="まだありません">
        {(r) => (
          <Row
            key={r.id}
            href={`/runs/${r.id}`}
            icon={stateIcon(r)}
            name={r.scenario}
            detail={r.id.slice(0, 8)}
          />
        )}
      </List>
    </>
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

const Welcome = () => (
  <div className="welcome">
    <Icon name="hubot" />
    <p>シナリオはコーディネーターとのチャットで作ります。</p>
    <p>左の一覧から、承認待ちのシナリオや実行の記録を開けます。</p>
  </div>
);

export function App() {
  useScenarioSchema();
  const [chat, setChat] = useState(true);
  const [location] = useLocation();
  const sidebar = location.startsWith("/runs")
    ? <RunList />
    : location.startsWith("/settings")
    ? null
    : <ScenarioList />;
  return (
    <div className={sidebar ? "shell" : "shell no-sidebar"}>
      <nav className="activity">
        <NavLink href="/scenarios" prefix title="シナリオ">
          <Icon name="type-hierarchy" />
        </NavLink>
        <NavLink href="/runs" prefix title="実行">
          <Icon name="history" />
        </NavLink>
        <span className="spacer" />
        <button
          type="button"
          title="コーディネーター"
          aria-label="コーディネーター"
          aria-pressed={chat}
          onClick={() => setChat(!chat)}
        >
          <Icon name="comment-discussion" />
        </button>
        <NavLink href="/settings" prefix title="設定">
          <Icon name="settings-gear" />
        </NavLink>
      </nav>
      {sidebar && <aside className="sidebar">{sidebar}</aside>}
      <main className="main">
        <Switch>
          <Route path="/drafts/:name">
            {({ name }) => <ScenarioView key={`d${name}`} name={name} draft />}
          </Route>
          <Route path="/scenarios/:name">
            {({ name }) => <ScenarioView key={`s${name}`} name={name} />}
          </Route>
          <Route path="/runs/:id">
            {({ id }) => <RunView key={id} id={id} />}
          </Route>
          <Route path="/settings" component={SettingsView} />
          <Route component={Welcome} />
        </Switch>
      </main>
      {chat && <Chat />}
      <StatusBar />
    </div>
  );
}
