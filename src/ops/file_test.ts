import { assertEquals, assertRejects } from "@std/assert";
import { join } from "@std/path";
import { fileOps } from "./file.ts";

Deno.test("作業フォルダの中だけを読み書きする", async () => {
  const context = { workdir: await Deno.makeTempDir() };
  await fileOps["file.write"].run({ path: "a.txt", content: "hi" }, context);
  assertEquals(
    await fileOps["file.read"].run({ path: "a.txt" }, context),
    "hi",
  );
  await assertRejects(() =>
    fileOps["file.read"].run({ path: "../a.txt" }, context)
  );
});

Deno.test("JSON と CSV は読んだ値にして返す", async () => {
  const context = { workdir: await Deno.makeTempDir() };
  await fileOps["file.write"].run(
    { path: "a.json", content: { n: 1 } },
    context,
  );
  await fileOps["file.write"].run(
    { path: "a.csv", content: "x,y\n1,2\n" },
    context,
  );
  const read = (path: string, format: string) =>
    fileOps["file.read"].run({ path, format }, context);
  assertEquals(await read("a.json", "json"), { n: 1 });
  assertEquals(await read("a.csv", "csv"), [{ x: "1", y: "2" }]);
});

Deno.test("シンボリックリンクで作業フォルダの外へは出られない", async () => {
  const outside = await Deno.makeTempDir();
  await Deno.writeTextFile(join(outside, "secret.txt"), "secret");
  const context = { workdir: await Deno.makeTempDir() };
  await Deno.symlink(outside, join(context.workdir, "out"));
  await Deno.symlink(
    join(outside, "new.txt"),
    join(context.workdir, "dangling.txt"),
  );

  await assertRejects(() =>
    fileOps["file.read"].run({ path: "out/secret.txt" }, context)
  );
  await assertRejects(() =>
    fileOps["file.write"].run({ path: "out/new.txt", content: "x" }, context)
  );
  await assertRejects(() =>
    fileOps["file.write"].run({ path: "dangling.txt", content: "x" }, context)
  );
  assertEquals([...Deno.readDirSync(outside)].length, 1);
});

Deno.test("作業フォルダの中のファイルを glob で一覧し、あるかを確かめる", async () => {
  const context = { workdir: await Deno.makeTempDir() };
  await Deno.mkdir(join(context.workdir, "d"));
  for (const path of ["b.pdf", "a.pdf", "d/c.pdf", "x.txt"]) {
    await Deno.writeTextFile(join(context.workdir, path), "");
  }
  const list = (pattern: string) =>
    fileOps["file.list"].run({ pattern }, context);
  assertEquals(await list("*.pdf"), ["a.pdf", "b.pdf"]);
  assertEquals(await list("**/*.pdf"), ["a.pdf", "b.pdf", join("d", "c.pdf")]);
  await assertRejects(() => list("../*"));

  const exists = (path: string) =>
    fileOps["file.exists"].run({ path }, context);
  assertEquals(await exists("a.pdf"), true);
  assertEquals(await exists("nope/z.pdf"), false);
  await assertRejects(() => exists("../a.pdf"));
});
