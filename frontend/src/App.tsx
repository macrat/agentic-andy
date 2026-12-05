// 画面の骨組み。左端のアクティビティバー(チャット・タスク・設定)、サイドバー、本体、右側に開けるチャット。
import { useEffect, useState } from "preact/hooks";
import { api, useLive } from "./api";
import { Chat } from "./Chat";
import { RunDetail } from "./Run";
import { Settings, Setup } from "./Settings";
import { TaskDetail, TaskList } from "./Tasks";
import { navigate, useRoute } from "./route";

export function App() {
  const [state, , reload] = useLive(() => api.state(), ["settings", "thinking"]);
  const [chats] = useLive(() => api.chat(0), ["chat"]);
  const route = useRoute();
  const [sideChat, setSideChat] = useState(false);
  const [seen, setSeen] = useState(0);
  const area = route[0];
  useEffect(() => { if (area === "chat" && chats?.length) setSeen(chats[chats.length - 1].id); }, [area, chats]);
  if (!state) return null;
  if (state.setupNeeded) return <Setup onDone={reload} />;
  const unread = (chats ?? []).filter((m) => m.id > seen && m.role === "coordinator").length;
  const showTasks = area === "tasks" || area === "runs";
  return (
    <div class="app">
      <nav class="activity">
        <button class={area === "chat" ? "active" : ""} title="チャット" onClick={() => navigate("/chat")}>
          <i class="codicon codicon-comment-discussion" />{unread > 0 && area !== "chat" && <span class="dot" />}
        </button>
        <button class={showTasks ? "active" : ""} title="タスク" onClick={() => navigate("/tasks")}><i class="codicon codicon-checklist" /></button>
        <div class="spacer" />
        {state.paused ? (
          <button title="一時停止中(押すと再開)" onClick={() => api.setPaused(false)}><i class="codicon codicon-debug-pause warn" /></button>
        ) : !state.tray && (
          <button title="一時停止" onClick={() => api.setPaused(true)}><i class="codicon codicon-debug-pause" /></button>
        )}
        <button class={area === "settings" ? "active" : ""} title="設定" onClick={() => navigate("/settings")}><i class="codicon codicon-settings-gear" /></button>
        {!state.tray && <button title="終了" onClick={() => api.quit()}><i class="codicon codicon-sign-out" /></button>}
      </nav>
      {showTasks && <TaskList selected={area === "tasks" ? route[1] : undefined} />}
      <main class="main">
        {area === "chat" && <Chat msgs={chats} thinking={state.thinking} />}
        {area === "tasks" && (route[1] ? <TaskDetail id={route[1]} /> : <div class="page empty"><p class="muted">タスクを選んでください。</p></div>)}
        {area === "runs" && route[1] && <RunDetail id={route[1]} />}
        {area === "settings" && <Settings />}
      </main>
      {area !== "chat" && (
        sideChat ? (
          <aside class="side-chat">
            <div class="sidebar-head"><span>チャット</span><button title="閉じる" onClick={() => setSideChat(false)}><i class="codicon codicon-close" /></button></div>
            <Chat msgs={chats} thinking={state.thinking} compact />
          </aside>
        ) : (
          <button class="open-chat" title="チャットを右に開く" onClick={() => setSideChat(true)}>
            <i class="codicon codicon-comment-discussion" />{unread > 0 && <span class="dot" />}
          </button>
        )
      )}
      {state.paused && <div class="statusbar warn">一時停止中: スケジュールと監視フォルダによる起動を止めています</div>}
    </div>
  );
}
