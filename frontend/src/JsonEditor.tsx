import Editor, { type OnMount } from "@monaco-editor/react";
import { findNodeAtLocation, type Node, parseTree } from "jsonc-parser";
import type * as monaco from "monaco-editor";
import { useEffect, useRef, useSyncExternalStore } from "react";
import type { Problem } from "./api.ts";

type Monaco = typeof monaco;

/** JSON Pointer が指す文字の範囲。指せなければ文書の先頭。 */
function range(tree: Node | undefined, pointer: string) {
  const path = pointer.split("/").slice(1).map((s) => {
    const key = s.replaceAll("~1", "/").replaceAll("~0", "~");
    return /^\d+$/.test(key) ? Number(key) : key;
  });
  const node = tree && findNodeAtLocation(tree, path);
  // 値より、その値のキーから指すほうが読みやすい
  const target = node?.parent?.type === "property" ? node.parent : node;
  return target ?? { offset: 0, length: 0 };
}

const light = matchMedia("(prefers-color-scheme: light)");
/** OS の明暗の設定に合わせた、エディターの配色。画面の CSS と同じく、設定が変われば追従する。 */
const useTheme = () =>
  useSyncExternalStore(
    (change) => {
      light.addEventListener("change", change);
      return () => light.removeEventListener("change", change);
    },
    () => light.matches ? "vs" : "vs-dark",
  );

const none: Problem[] = [];

const options = (readOnly: boolean) => ({
  readOnly,
  // 読むだけのエディターでも誤りの印を描く
  renderValidationDecorations: "on" as const,
  minimap: { enabled: false },
  fontSize: 13,
  scrollBeyondLastLine: false,
  automaticLayout: true,
});
const editable = options(false);
const readable = options(true);

/**
 * JSON を見せて書き換えさせ、problems の位置に印を付ける。focus が変わるとその位置を選ぶ。
 * path はエディターのモデルの名前で、JSON Schema はこの名前で当てる(useScenarioSchema)。
 */
export function JsonEditor({
  path,
  value,
  onChange,
  problems = none,
  focus,
  readOnly = false,
}: {
  path: string;
  value: string;
  onChange?: (value: string) => void;
  problems?: Problem[];
  focus?: { path: string };
  readOnly?: boolean;
}) {
  const editor = useRef<monaco.editor.IStandaloneCodeEditor>(null);
  const api = useRef<Monaco>(null);
  const theme = useTheme();

  /** JSON Pointer が指す、エディター上の範囲。 */
  const rangeOf = (
    model: monaco.editor.ITextModel,
    tree: Node | undefined,
    pointer: string,
  ) => {
    const { offset, length } = range(tree, pointer);
    return api.current!.Range.fromPositions(
      model.getPositionAt(offset),
      model.getPositionAt(offset + length),
    );
  };

  const mark = () => {
    const model = editor.current?.getModel();
    if (!model || !api.current) return;
    const tree = parseTree(model.getValue());
    api.current.editor.setModelMarkers(
      model,
      "andy",
      problems.map(({ path, message }) => ({
        ...rangeOf(model, tree, path),
        message,
        severity: api.current!.MarkerSeverity.Error,
      })),
    );
  };

  const select = () => {
    const model = editor.current?.getModel();
    if (!focus || !model) return;
    const selection = rangeOf(model, parseTree(model.getValue()), focus.path);
    editor.current!.setSelection(selection);
    editor.current!.revealRangeInCenter(selection);
    editor.current!.focus();
  };

  useEffect(mark, [problems, value]);
  useEffect(select, [focus]);

  const mount: OnMount = (instance, monaco) => {
    editor.current = instance;
    api.current = monaco;
    mark();
    select();
  };

  return (
    <Editor
      path={path}
      language="json"
      theme={theme}
      value={value}
      onChange={(v) => onChange?.(v ?? "")}
      onMount={mount}
      options={readOnly ? readable : editable}
    />
  );
}
