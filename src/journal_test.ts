import { assertEquals } from "@std/assert";
import { openJournal } from "./journal.ts";

Deno.test("記録はファイルに残り、開き直しても読める", async () => {
  const path = await Deno.makeTempFile();
  await (await openJournal(path)).put("a", { n: 1 });
  assertEquals(await (await openJournal(path)).get("a"), { output: { n: 1 } });
  assertEquals(await (await openJournal(path)).get("b"), undefined);
});
