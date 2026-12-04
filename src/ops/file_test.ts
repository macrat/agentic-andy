import { assertEquals, assertRejects } from "@std/assert";
import { join } from "@std/path";
import { browserSession } from "./browser.ts";
import { fileOps } from "./file.ts";

Deno.test("作業フォルダの中だけを読み書きする", async () => {
  const context = {
    workdir: await Deno.makeTempDir(),
    browser: browserSession(""),
  };
  await fileOps["file.write"]({ path: "a.txt", content: "hi" }, context);
  assertEquals(await fileOps["file.read"]({ path: "a.txt" }, context), "hi");
  await assertRejects(() =>
    fileOps["file.read"]({ path: "../a.txt" }, context)
  );
});

Deno.test("シンボリックリンクで作業フォルダの外へは出られない", async () => {
  const outside = await Deno.makeTempDir();
  await Deno.writeTextFile(join(outside, "secret.txt"), "secret");
  const context = {
    workdir: await Deno.makeTempDir(),
    browser: browserSession(""),
  };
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
