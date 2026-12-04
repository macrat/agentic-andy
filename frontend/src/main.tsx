import "@vscode/codicons/dist/codicon.css";
import "./theme.css";
import { loader } from "@monaco-editor/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import * as monaco from "monaco-editor";
import EditorWorker from "monaco-editor/editor/editor.worker?worker";
import JsonWorker from "monaco-editor/language/json/json.worker?worker";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { Router } from "wouter";
import { useHashLocation } from "wouter/use-hash-location";
import { App } from "./App.tsx";

// エディターは窓に同梱したものを使い、ネットワークから読まない
self.MonacoEnvironment = {
  getWorker: (_, label) =>
    label === "json" ? new JsonWorker() : new EditorWorker(),
};
loader.config({ monaco });

// 書き換えたときと実行の経過が届いたときに読み直すので、開き直すたびには読まない
const client = new QueryClient({
  // 手元のサーバーなので、断られた読み込みは繰り返さずにすぐ理由を出す
  defaultOptions: { queries: { staleTime: 30_000, retry: false } },
});

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={client}>
      <Router hook={useHashLocation}>
        <App />
      </Router>
    </QueryClientProvider>
  </StrictMode>,
);
