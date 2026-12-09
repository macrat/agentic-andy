// 画面の骨組み。左端のアクティビティバー(チャット・タスク・設定)、サイドバー、本体、右側に開けるチャット、下端のステータスバー。
import { useEffect, useState } from "preact/hooks";
import { api, errorText, useAction, useLive } from "./api";
import { Chat } from "./Chat";
import { RunDetail } from "./Run";
import { Settings, Setup } from "./Settings";
import { TaskDetail, TaskList } from "./Tasks";
import { navigate, useRoute } from "./route";

export function App() {
  const [state, stateError, reload] = useLive(() => api.state(), ["settings", "thinking"]);
  const [chats] = useLive(() => api.chat(0), ["chat"]);
  const [alerts] = useLive(() => api.alerts(), ["alerts"]);
  const [actError, , act] = useAction();
  const [dismissError, , dismiss] = useAction();
  const [dismissing, setDismissing] = useState<string[]>(); // 閉じようとした知らせ(知らせが変わったら、閉じられなかったエラーは見せない)
  const route = useRoute();
  const [sideChat, setSideChat] = useState(false);
  // seen は見たチャットの最後の発言。データフォルダに残すので、アプリを開き直しても見た発言を新しいものとしない。
  const [stored, storedError] = useLive(() => api.chatSeen(), []);
  const [seenNow, setSeenNow] = useState<number>();
  const [seenError, setSeenError] = useState<string>();
  const seen = seenNow ?? stored ?? (storedError ? 0 : undefined);
  // セットアップは、保存のあとの接続の確かめが終わるまで出したままにする(つながらなければ、そのエラーを見せる)。
  const [inSetup, setInSetup] = useState(false);
  const area = route[0];
  const chatVisible = area === "chat" || sideChat;
  useEffect(() => {
    if (!chats || seen === undefined) return;
    const id = chats.length ? chats[chats.length - 1].id : 0;
    // 覚えた発言が最後の発言より新しければ、作り直した andy.db のものなので、今ある発言を見たものとする。
    if ((chatVisible || seen > id) && seen !== id) {
      setSeenNow(id);
      api.setChatSeen(id).then(() => setSeenError(undefined), (e) => setSeenError(errorText(e)));
    }
  }, [chatVisible, chats, seen]);
  useEffect(() => { if (state?.setupNeeded) setInSetup(true); }, [state?.setupNeeded]);
  // チャットに出せなかった知らせ。上端に、ページを押し下げて出す。状態を読めないページでは、エラーと読み直すボタンを隠さないよう中身の前に置く。
  const banner = (inline: boolean) => !!alerts?.length && (
    <div class={`alerts notice error${inline ? " inline" : ""}`} role="alert">
      <i class="codicon codicon-error" />
      <div class="alerts-body">
        {alerts.map((t, i) => <p key={i}>{t}</p>)}
        {dismissError && JSON.stringify(dismissing) === JSON.stringify(alerts) && <p>{dismissError}</p>}
      </div>
      <button title="閉じる" onClick={() => { setDismissing(alerts); dismiss(() => api.dismissAlerts(alerts)); }}><i class="codicon codicon-close" /></button>
    </div>
  );
  if (!state) {
    // 状態を読めなければ、そのエラーとチャットに出せなかった知らせを出す(読み直せたら画面に進む)。
    return stateError ? (
      <div class="page">
        {banner(true)}
        <div class="error-text">{stateError}</div>
        <button onClick={reload}>読み直す</button>
      </div>
    ) : null;
  }
  if (state.setupNeeded || inSetup) {
    return (
      <div class="setup-page">
        {banner(false)}
        <Setup saved={!state.setupNeeded} onDone={() => { setInSetup(false); reload(); }} />
      </div>
    );
  }
  const unread = seen === undefined ? 0 : (chats ?? []).filter((m) => m.id > seen && m.role === "coordinator").length;
  const showTasks = area === "tasks" || area === "runs";
  return (
    <div class="app">
      {banner(false)}
      <nav class="activity">
        <button class={area === "chat" ? "active" : ""} title="チャット" onClick={() => navigate("/chat")}>
          <i class="codicon codicon-comment-discussion" />{unread > 0 && area !== "chat" && <span class="dot" />}
        </button>
        <button class={showTasks ? "active" : ""} title="タスク" onClick={() => navigate("/tasks")}><i class="codicon codicon-checklist" /></button>
        <div class="spacer" />
        <button class={area === "settings" ? "active" : ""} title="設定" onClick={() => navigate("/settings")}><i class="codicon codicon-settings-gear" /></button>
      </nav>
      {showTasks && <TaskList selected={area === "tasks" ? route[1] : undefined} />}
      <main class="main">
        {state.settingsProblem && area !== "settings" && (
          <div class="notice error"><i class="codicon codicon-error" />{state.settingsProblem}<button class="link" onClick={() => navigate("/settings")}>設定を開く</button></div>
        )}
        {area === "chat" && <Chat msgs={chats} thinking={state.thinking} />}
        {area === "tasks" && (route[1] ? <TaskDetail key={route[1]} id={route[1]} /> : <div class="page empty"><p class="muted">タスクを選んでください。</p></div>)}
        {area === "runs" && route[1] && <RunDetail key={route[1]} id={route[1]} />}
        {area === "settings" && <Settings />}
      </main>
      {area !== "chat" && sideChat && (
        <aside class="side-chat">
          <div class="sidebar-head"><span>チャット</span><button title="閉じる" onClick={() => setSideChat(false)}><i class="codicon codicon-close" /></button></div>
          <Chat msgs={chats} thinking={state.thinking} compact />
        </aside>
      )}
      <footer class={"statusbar" + (state.paused ? " warn" : "")}>
        {state.paused ? (
          <button title="スケジュールと監視フォルダによる起動を再開する" onClick={() => act(() => api.setPaused(false))}>
            <i class="codicon codicon-debug-pause" />一時停止中
          </button>
        ) : (
          <button title="スケジュールと監視フォルダによる起動を止める" onClick={() => act(() => api.setPaused(true))}>
            <i class="codicon codicon-play" />自動実行中
          </button>
        )}
        {actError && <span title={actError}><i class="codicon codicon-error" />{actError}</span>}
        {(seenError ?? storedError) && <span title={seenError ?? storedError}><i class="codicon codicon-error" />見たチャットを覚えられません: {seenError ?? storedError}</span>}
        {stateError && <span title={stateError}><i class="codicon codicon-error" />状態を読み直せません: {stateError}</span>}
        <span class="spacer" />
        {area !== "chat" && (
          <button class={sideChat ? "active" : ""} title={sideChat ? "右のチャットを閉じる" : "チャットを右に開く"} onClick={() => setSideChat(!sideChat)}>
            <i class="codicon codicon-comment-discussion" />チャット{unread > 0 && <span class="dot" />}
          </button>
        )}
      </footer>
    </div>
  );
}
