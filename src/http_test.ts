import { assertEquals } from "@std/assert";
import { andy } from "./andy.ts";
import { http } from "./http.ts";

/** 保管庫の代わりに Map を使うサーバー。 */
async function server() {
  const vault = new Map<string, string>();
  const service = await andy(
    await Deno.makeTempDir(),
    (origin, name) => Promise.resolve(vault.get(`${name}@${origin}`)!),
    (origin, name, value) => {
      vault.set(`${name}@${origin}`, value);
      return Promise.resolve();
    },
  );
  const app = http(service);
  const call = async (method: string, path: string, body?: unknown) => {
    const response = await app.request(`http://localhost${path}`, {
      method,
      headers: { "content-type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await response.text();
    return { status: response.status, body: text ? JSON.parse(text) : null };
  };
  return { app, call, vault, service };
}

Deno.test("下書きを検証し、見せた版だけを承認して、引数を渡して動かす", async () => {
  const { call, service } = await server();
  const bad = await call("POST", "/drafts", { name: "x", steps: [{ id: 1 }] });
  assertEquals(bad.status, 400);

  const scenario = {
    name: "echo",
    params: { n: { type: "number" } },
    steps: [],
    output: { $ref: "n" },
  };
  const draft = await call("POST", "/drafts", scenario);
  assertEquals(draft.body.flows, []);
  assertEquals((await call("GET", "/scenarios/echo")).status, 404);

  await call("POST", "/drafts", { ...scenario, output: 1 });
  const stale = await call("POST", "/drafts/echo/approve", draft.body);
  assertEquals(stale.status, 400);
  const fresh = await call("POST", "/drafts", scenario);
  assertEquals(
    (await call("POST", "/drafts/echo/approve", fresh.body)).status,
    204,
  );
  assertEquals((await call("GET", "/scenarios")).body, [scenario]);

  assertEquals((await call("POST", "/scenarios/echo/runs", {})).status, 400);
  assertEquals(
    (await call("POST", "/scenarios/echo/runs", { n: "2" })).body.errors
      .length,
    1,
  );
  const { id } = (await call("POST", "/scenarios/echo/runs", { n: 2 })).body;
  await service.settled(id);
  const run = await call("GET", `/runs/${id}`);
  assertEquals(run.body.state, "done");
  assertEquals(run.body.output, 2);
  assertEquals(
    (await call("GET", "/runs")).body.map((r: { id: string }) => r.id),
    [id],
  );
});

Deno.test("秘密情報を登録し、手元以外からの要求と JSON でない書き込みは断る", async () => {
  const { app, call, vault } = await server();
  const secret = { origin: "https://a.example/x", name: "pw", value: "v" };
  assertEquals((await call("PUT", "/secrets", secret)).status, 204);
  assertEquals(vault.get("pw@https://a.example/x"), "v");

  const foreign = await app.request("http://evil.example/schema");
  assertEquals(foreign.status, 403);
  const form = await app.request("http://localhost/drafts", {
    method: "POST",
    headers: { "content-type": "text/plain" },
    body: "{}",
  });
  assertEquals(form.status, 415);
});
