import { Hono } from "@hono/hono";
import { z } from "zod";
import { type Andy, Rejected } from "./andy.ts";

const Approval = z.object({ version: z.string() });
const SecretEntry = z.object({
  origin: z.url(),
  name: z.string().min(1),
  value: z.string().min(1),
});

/**
 * GUI とコーディネーターが使う API。手元の GUI からだけ使えるように、ホスト名が手元のもので、
 * 書き込みは JSON の要求だけを受ける(ほかのサイトのページからは、事前確認なしに送れない)。
 */
export function http(andy: Andy): Hono {
  const app = new Hono();

  app.use(async (c, next) => {
    const host = new URL(c.req.url).hostname;
    if (!["localhost", "127.0.0.1", "[::1]"].includes(host)) {
      return c.json({ errors: [`手元以外のホスト名です: ${host}`] }, 403);
    }
    const json = c.req.header("content-type")?.startsWith("application/json");
    if (c.req.method !== "GET" && !json) {
      return c.json({ errors: ["本文は application/json で送る"] }, 415);
    }
    await next();
  });

  app.onError((error, c) => {
    if (error instanceof Rejected) {
      return c.json({ errors: error.errors }, error.missing ? 404 : 400);
    }
    if (error instanceof z.ZodError || error instanceof SyntaxError) {
      return c.json({ errors: [error.message] }, 400);
    }
    console.error(error);
    return c.json({ errors: [error.message] }, 500);
  });

  app.get("/schema", (c) => c.json(andy.schema()));

  app.post(
    "/drafts",
    async (c) => c.json(await andy.draft(await c.req.json())),
  );

  app.post("/drafts/:name/approve", async (c) => {
    const { version } = Approval.parse(await c.req.json());
    await andy.approve(c.req.param("name"), version);
    return c.body(null, 204);
  });

  app.get("/scenarios", async (c) => c.json(await andy.scenarios()));
  app.get("/scenarios/:name", async (c) => {
    return c.json(await andy.scenario(c.req.param("name")));
  });
  app.post("/scenarios/:name/runs", async (c) => {
    const params = z.record(z.string(), z.unknown()).parse(await c.req.json());
    return c.json(await andy.start(c.req.param("name"), params));
  });

  app.get("/runs", async (c) => c.json(await andy.runs()));
  app.get("/runs/:id", async (c) => c.json(await andy.run(c.req.param("id"))));

  app.put("/secrets", async (c) => {
    const { origin, name, value } = SecretEntry.parse(await c.req.json());
    await andy.saveSecret(origin, name, value);
    return c.body(null, 204);
  });

  return app;
}
