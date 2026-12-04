import { join } from "@std/path";
import { z } from "zod";
import { parse } from "./src/check.ts";
import { flows } from "./src/flows.ts";
import { ops } from "./src/ops/mod.ts";
import { pathSegment } from "./src/path_segment.ts";
import { run } from "./src/runner.ts";
import { runs } from "./src/runs.ts";
import { Scenario } from "./src/scenario.ts";
import { secretsFromFile } from "./src/secrets.ts";

const usage =
  "usage: main.ts schema | serve | (run|flows) <scenario.json> [run-id]";
const [command, path, runId = crypto.randomUUID()] = Deno.args;

async function read(path: string): Promise<Scenario> {
  const parsed = parse(JSON.parse(await Deno.readTextFile(path)));
  if (!("scenario" in parsed)) throw new Error(parsed.errors.join("\n"));
  return parsed.scenario;
}

await Deno.mkdir("data/runs", { recursive: true });
const store = runs("data/runs", async (scenario, journal) => {
  const workdir = `data/work/${pathSegment(scenario.name)}`;
  await Deno.mkdir(workdir, { recursive: true });
  await run(scenario, {
    ops,
    journal,
    secrets: secretsFromFile("data/secrets.json"),
    workdir,
  });
});

/** 終わるのを待たずに戻る。失敗した実行は、次に serve したときに続きから動かす。 */
function start(id: string, scenario: Scenario) {
  store.start(id, scenario).then(
    () => console.log(`${id}: 終了`),
    (error) => console.error(`${id}: 失敗`, error),
  );
}

if (command === "schema") {
  console.log(JSON.stringify(z.toJSONSchema(Scenario), null, 2));
} else if (command === "serve") {
  for await (const { id, scenario } of store.unfinished()) start(id, scenario);
  await Deno.mkdir("data/scenarios", { recursive: true });
  for await (const { name } of Deno.readDir("data/scenarios")) {
    const scenario = await read(join("data/scenarios", name));
    if (!scenario.schedule) continue;
    Deno.cron(scenario.name, scenario.schedule, () => {
      start(crypto.randomUUID(), scenario);
    });
  }
} else if (command === "flows" && path) {
  console.log(JSON.stringify(flows(await read(path)), null, 2));
} else if (command === "run" && path) {
  await store.start(runId, await read(path));
  console.log(runId);
} else {
  throw new Error(usage);
}
