import { promptSecret } from "@std/cli/prompt-secret";
import { join } from "@std/path";
import { z } from "zod";
import { parse } from "./src/check.ts";
import { flows } from "./src/flows.ts";
import { browserSession } from "./src/ops/browser.ts";
import { mcpServersFromFile, mcpSession } from "./src/ops/mcp.ts";
import { ops } from "./src/ops/mod.ts";
import { envModels } from "./src/ops/models.ts";
import { pathSegment } from "./src/paths.ts";
import { run } from "./src/runner.ts";
import { runs } from "./src/runs.ts";
import { Scenario } from "./src/scenario.ts";
import { keyring, saveSecret } from "./src/secrets.ts";

const usage =
  "usage: main.ts schema | serve | secret <origin> <name> | (run|flows) <scenario.json>";
const [command, path] = Deno.args;

async function read(path: string): Promise<Scenario> {
  const parsed = parse(JSON.parse(await Deno.readTextFile(path)));
  if (!("scenario" in parsed)) throw new Error(parsed.errors.join("\n"));
  return parsed.scenario;
}

const store = runs("data/runs", async (scenario, journal, id) => {
  const workdir = `data/work/${pathSegment(scenario.name)}`;
  await Deno.mkdir(workdir, { recursive: true });
  const mcp = mcpSession(await mcpServersFromFile("data/mcp.json"), keyring);
  const browser = browserSession(
    `data/runs/${pathSegment(id)}.browser.json`,
    scenario.origins ?? [],
  );
  try {
    await run(scenario, {
      ops,
      journal,
      secrets: keyring,
      context: { workdir, browser, mcp, models: envModels() },
    });
  } finally {
    await Promise.all([mcp.close(), browser.close()]);
  }
});

/** 終わるのを待たずに戻る。失敗した実行は、次に serve したときに続きから動かす。 */
function background(id: string, running: Promise<void>) {
  running.then(
    () => console.log(`${id}: 終了`),
    (error) => console.error(`${id}: 失敗`, error),
  );
}

if (command === "schema") {
  console.log(JSON.stringify(z.toJSONSchema(Scenario), null, 2));
} else if (command === "serve") {
  for await (const id of store.unfinished()) background(id, store.resume(id));
  await Deno.mkdir("data/scenarios", { recursive: true });
  for await (const { name } of Deno.readDir("data/scenarios")) {
    const scenario = await read(join("data/scenarios", name));
    if (!scenario.schedule) continue;
    Deno.cron(scenario.name, scenario.schedule, () => {
      const id = crypto.randomUUID();
      background(id, store.start(id, scenario));
    });
  }
} else if (command === "secret" && Deno.args.length === 3) {
  const [, origin, name] = Deno.args;
  const value = promptSecret(`${origin} の ${name}: `);
  if (!value) throw new Error("値が入力されませんでした");
  await saveSecret(origin, name, value);
} else if (command === "flows" && path) {
  console.log(JSON.stringify(flows(await read(path)), null, 2));
} else if (command === "run" && path) {
  const id = crypto.randomUUID();
  await store.start(id, await read(path));
  console.log(id);
} else {
  throw new Error(usage);
}
