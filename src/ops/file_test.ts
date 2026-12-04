import { assertEquals, assertRejects } from "@std/assert";
import { join } from "@std/path";
import { fileOps } from "./file.ts";
import type { OpContext } from "./op.ts";

Deno.test("作業フォルダの中だけを読み書きする", async () => {
  const context = { workdir: await Deno.makeTempDir() } as OpContext;
  await fileOps["file.write"]({ path: "a.txt", content: "hi" }, context);
  assertEquals(await fileOps["file.read"]({ path: "a.txt" }, context), "hi");
  await assertRejects(() =>
    fileOps["file.read"]({ path: "../a.txt" }, context)
  );
});

Deno.test("JSON と CSV は読んだ値にして返す", async () => {
  const context = { workdir: await Deno.makeTempDir() } as OpContext;
  await fileOps["file.write"]({ path: "a.json", content: { n: 1 } }, context);
  await fileOps["file.write"](
    { path: "a.csv", content: "x,y\n1,2\n" },
    context,
  );
  const read = (path: string, format: string) =>
    fileOps["file.read"]({ path, format }, context);
  assertEquals(await read("a.json", "json"), { n: 1 });
  assertEquals(await read("a.csv", "csv"), [{ x: "1", y: "2" }]);
});

Deno.test("シンボリックリンクで作業フォルダの外へは出られない", async () => {
  const outside = await Deno.makeTempDir();
  await Deno.writeTextFile(join(outside, "secret.txt"), "secret");
  const context = { workdir: await Deno.makeTempDir() } as OpContext;
  await Deno.symlink(outside, join(context.workdir, "out"));
  await Deno.symlink(
    join(outside, "new.txt"),
    join(context.workdir, "dangling.txt"),
  );

  await assertRejects(() =>
    fileOps["file.read"]({ path: "out/secret.txt" }, context)
  );
  await assertRejects(() =>
    fileOps["file.write"]({ path: "out/new.txt", content: "x" }, context)
  );
  await assertRejects(() =>
    fileOps["file.write"]({ path: "dangling.txt", content: "x" }, context)
  );
  assertEquals([...Deno.readDirSync(outside)].length, 1);
});
