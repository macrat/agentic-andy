import { assertEquals, assertRejects } from "@std/assert";
import { fileOps } from "./file.ts";

Deno.test("作業フォルダの中だけを読み書きする", async () => {
  const context = { workdir: await Deno.makeTempDir() };
  await fileOps["file.write"]({ path: "a.txt", text: "hi" }, context);
  assertEquals(await fileOps["file.read"]({ path: "a.txt" }, context), "hi");
  await assertRejects(() =>
    fileOps["file.read"]({ path: "../a.txt" }, context)
  );
});
