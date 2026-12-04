import { extractText, getDocumentProxy } from "unpdf";
import { inside } from "./file.ts";
import type { Op } from "./op.ts";

export const pdfOps: Record<string, Op> = {
  /** PDF の文字をページごとの文字列の配列で返す。画像だけのページは空になる。 */
  "pdf.text": async ({ path }, { workdir }) => {
    const data = await Deno.readFile(await inside(workdir, String(path)));
    const { text } = await extractText(await getDocumentProxy(data));
    return text;
  },
};
