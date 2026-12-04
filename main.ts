import { andy } from "./src/andy.ts";
import { http } from "./src/http.ts";

/** 常駐サーバー。GUI とコーディネーターは、手元のこのポートの API を使う。 */
const port = Number(Deno.env.get("ANDY_PORT") ?? 8510);
Deno.serve({ hostname: "127.0.0.1", port }, http(await andy("data")).fetch);
