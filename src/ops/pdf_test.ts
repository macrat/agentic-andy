import { assertEquals, assertRejects } from "@std/assert";
import type { OpContext } from "./op.ts";
import { pdfOps } from "./pdf.ts";

Deno.test("PDF の文字をページごとに取り出す", async () => {
  const context = { workdir: await Deno.makeTempDir() } as OpContext;
  await Deno.writeTextFile(`${context.workdir}/a.pdf`, pdf(["Hello", "World"]));
  assertEquals(await pdfOps["pdf.text"]({ path: "a.pdf" }, context), [
    "Hello",
    "World",
  ]);
  await assertRejects(() => pdfOps["pdf.text"]({ path: "../a.pdf" }, context));
});

/** 1 ページに 1 行ずつ文字を置いた PDF。相互参照表は省く。 */
function pdf(pages: string[]): string {
  const kids = pages.map((_, i) => `${3 + i * 2} 0 R`).join(" ");
  const font = "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>";
  const objects = [
    "<< /Type /Catalog /Pages 2 0 R >>",
    `<< /Type /Pages /Kids [${kids}] /Count ${pages.length} ` +
    `/Resources << /Font << /F1 ${font} >> >> >>`,
    ...pages.flatMap((text, i) => {
      const stream = `BT /F1 12 Tf 10 10 Td (${text}) Tj ET`;
      return [
        `<< /Type /Page /Parent 2 0 R /Contents ${4 + i * 2} 0 R >>`,
        `<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`,
      ];
    }),
  ];
  const body = objects.map((o, i) => `${i + 1} 0 obj\n${o}\nendobj`).join("\n");
  return `%PDF-1.4\n${body}\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n`;
}
