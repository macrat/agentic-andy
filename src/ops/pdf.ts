import { extractText } from "unpdf";
import { Expr } from "../expr.ts";
import { inside } from "../paths.ts";
import type { Op, Workdir } from "./op.ts";

export const pdfOps = {
  "pdf.text": {
    args: { path: Expr },
    output: "ページごとの文字列の配列。画像だけのページは空になる",
    async run({ path }, { workdir }) {
      const data = await Deno.readFile(await inside(workdir, String(path)));
      return (await extractText(data)).text;
    },
  },
} satisfies Record<string, Op<Workdir>>;
