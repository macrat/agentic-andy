import { assertEquals, assertThrows } from "@std/assert";
import { pathSegment } from "./path_segment.ts";

Deno.test("区切りや .. を含む名前はパスに使わない", () => {
  assertEquals(pathSegment("請求の確認"), "請求の確認");
  for (const name of ["", ".", "..", "../x", "a/b", "a\\b"]) {
    assertThrows(() => pathSegment(name));
  }
});
