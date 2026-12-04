import type { z } from "zod";

/**
 * シナリオの op が呼ぶ操作。args と output はシナリオの書き方で、run は参照を解決済みの
 * 引数を受け取る。秘密情報は SecretInput で届き、入力先のページのオリジンを渡したときだけ値になる。
 * データの送り先のうち、静的に決められるもの(MCP のサーバーとツール)は式にできない。
 * C は操作が使う、1 回の実行の中で共有するもの。
 */
export type Op<C> = {
  args: Record<string, z.ZodType>;
  output: string;
  /** 2 回動かすと外に影響が残りうる。 */
  effect?: true;
  /** 承認画面に出す送り先のうち、書いた引数から静的に決まるもの。省くと操作名。 */
  destination?(args: Record<string, unknown>): string | undefined;
  run(args: Record<string, unknown>, context: C): Promise<unknown>;
};

export type SecretInput = (origin: string) => Promise<string>;

/** シナリオごとの作業フォルダ。ファイル操作はこの中に限る。 */
export type Workdir = { workdir: string };
