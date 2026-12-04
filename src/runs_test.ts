import { assertEquals } from "@std/assert";
import { runs } from "./runs.ts";
import type { Scenario } from "./scenario.ts";

const scenario = (name: string): Scenario => ({ name, steps: [] });

Deno.test("終わっていない実行を、始めたときのシナリオと引数で続け、失敗を残す", async () => {
  const executed: unknown[] = [];
  const store = await runs(await Deno.makeTempDir(), ({ scenario, params }) => {
    executed.push([scenario.name, params]);
    if (scenario.name === "fails") throw new Error("止まった");
    return Promise.resolve(1);
  });
  await store.start("a", scenario("ok"), {});
  await store.start("b", scenario("fails"), { n: 1 }).catch(() => {});
  assertEquals(await store.unfinished(), ["b"]);
  assertEquals((await store.info("b")).error, "止まった");
  assertEquals((await store.info("a")).output, 1);

  await store.resume("b").catch(() => {});
  assertEquals(executed, [["ok", {}], ["fails", { n: 1 }], ["fails", {
    n: 1,
  }]]);
  assertEquals(
    (await store.list()).sort((x, y) => x.id.localeCompare(y.id)),
    [
      { id: "a", scenario: "ok", state: "done", error: undefined },
      { id: "b", scenario: "fails", state: "stopped", error: "止まった" },
    ],
  );
});
