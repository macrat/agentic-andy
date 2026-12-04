import { assertEquals } from "@std/assert";
import { runs } from "./runs.ts";
import type { Scenario } from "./scenario.ts";

const scenario = (name: string): Scenario => ({ name, steps: [] });

Deno.test("終わっていない実行を、始めたときのシナリオで続ける", async () => {
  const executed: string[] = [];
  const store = runs(await Deno.makeTempDir(), (s) => {
    executed.push(s.name);
    if (s.name === "fails") throw new Error("止まった");
    return Promise.resolve();
  });
  await store.start("a", scenario("ok"));
  await store.start("b", scenario("fails")).catch(() => {});
  assertEquals(await Array.fromAsync(store.unfinished()), ["b"]);

  await store.resume("b").catch(() => {});
  assertEquals(executed, ["ok", "fails", "fails"]);
});
