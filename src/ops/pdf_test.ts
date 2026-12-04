import { assertEquals, assertRejects } from "@std/assert";
import { pdfOps } from "./pdf.ts";

Deno.test("PDF の文字をページごとに取り出す", async () => {
  const context = { workdir: await Deno.makeTempDir() };
  await Deno.writeTextFile(`${context.workdir}/a.pdf`, pdf(["Hello", "World"]));
  assertEquals(await pdfOps["pdf.text"]({ path: "a.pdf" }, context), [
    "Hello",
    "World",
  ]);
  await assertRejects(() => pdfOps["pdf.text"]({ path: "../a.pdf" }, context));
});

/** 1 ページに 1 行ずつ文字を置いた PDF。相互参照表のオフセットは省く。 */
function pdf(pages: string[]): string {
  const kids = pages.map((_, i) => `${3 + i * 2} 0 R`).join(" ");
  const objects = [
    "<< /Type /Catalog /Pages 2 0 R >>",
    `<< /Type /Pages /Kids [${kids}] /Count ${pages.length} >>`,
    ...pages.flatMap((text, i) => {
      const stream = `BT /F1 12 Tf 10 10 Td (${text}) Tj ET`;
      return [
        `<< /Type /Page /Parent 2 0 R /Contents ${4 + i * 2} 0 R ` +
        "/Resources << /Font << /F1 << /Type /Font /Subtype /Type1 " +
        "/BaseFont /Helvetica >> >> >> >>",
        `<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`,
      ];
    }),
  ];
  const body = objects.map((o, i) => `${i + 1} 0 obj\n${o}\nendobj`).join("\n");
  return `%PDF-1.4\n${body}\ntrailer\n<< /Root 1 0 R /Size ${
    objects.length + 1
  } >>\n%%EOF\n`;
}
