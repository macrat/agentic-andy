import { parse } from "@std/csv";
import { expandGlob } from "@std/fs";
import { isAbsolute, relative, SEPARATOR_PATTERN } from "@std/path";
import { z } from "zod";
import { Expr, text } from "../expr.ts";
import { inside } from "../paths.ts";
import type { Op, Workdir } from "./op.ts";

export const fileOps = {
  "file.read": {
    args: {
      path: Expr,
      format: z.enum(["text", "json", "csv"]).optional().describe(
        "省くと text。csv は 1 行目を見出しにした行オブジェクトの配列",
      ),
    },
    output: "ファイルの内容",
    async run({ path, format }, { workdir }) {
      const raw = await Deno.readTextFile(await inside(workdir, String(path)));
      if (format === "json") return JSON.parse(raw);
      if (format === "csv") return parse(raw, { skipFirstRow: true });
      return raw;
    },
  },
  "file.write": {
    args: {
      path: Expr,
      content: Expr.describe("文字列はそのまま、それ以外は JSON にして書く"),
      append: z.boolean().optional(),
    },
    output: "null",
    effect: true,
    async run({ path, content, append }, { workdir }) {
      await Deno.writeTextFile(
        await inside(workdir, String(path)),
        text(content),
        { append: append === true },
      );
      return null;
    },
  },
  "file.list": {
    args: { pattern: Expr.describe("作業フォルダからの glob") },
    output: "一致したファイルのパスの配列",
    async run({ pattern }, { workdir }) {
      const glob = String(pattern);
      if (isAbsolute(glob) || glob.split(SEPARATOR_PATTERN).includes("..")) {
        throw new Error(`作業フォルダの外です: ${glob}`);
      }
      const root = await Deno.realPath(workdir);
      const found = await Array.fromAsync(
        expandGlob(glob, { root, includeDirs: false }),
      );
      return found.map((f) => relative(root, f.path)).sort();
    },
  },
  "file.exists": {
    args: { path: Expr },
    output: "true か false",
    async run({ path }, { workdir }) {
      try {
        await Deno.stat(await inside(workdir, String(path)));
        return true;
      } catch (error) {
        if (error instanceof Deno.errors.NotFound) return false;
        throw error;
      }
    },
  },
} satisfies Record<string, Op<Workdir>>;
