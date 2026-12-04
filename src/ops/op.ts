import type { BrowserSession } from "./browser.ts";

/**
 * シナリオの OpStep が呼ぶ操作。args は参照を解決済みの値。秘密情報は SecretInput で届き、
 * 入力先のページのオリジンを渡したときだけ値になる。
 */
export type Op = (
  args: Record<string, unknown>,
  context: OpContext,
) => Promise<unknown>;

/** 1 回の実行の中で操作が共有するもの。 */
export type OpContext = {
  /** シナリオごとの作業フォルダ。ファイル操作はこの中に限る。 */
  workdir: string;
  browser: BrowserSession;
};

export type SecretInput = (origin: string) => Promise<string>;
