import { z } from "zod";
import { parse } from "./src/check.ts";
import { flows } from "./src/flows.ts";
import { openJournal } from "./src/journal.ts";
import { ops } from "./src/ops/mod.ts";
import { pathSegment } from "./src/path_segment.ts";
import { run } from "./src/runner.ts";
import { Scenario } from "./src/scenario.ts";
import { secretsFromFile } from "./src/secrets.ts";

const usage = "usage: main.ts schema | (run|flows) <scenario.json> [run-id]";
const [command, path, runId = crypto.randomUUID()] = Deno.args;
if (command === "schema") {
  console.log(JSON.stringify(z.toJSONSchema(Scenario), null, 2));
  Deno.exit();
}
if (!path) throw new Error(usage);
const parsed = parse(JSON.parse(await Deno.readTextFile(path)));
if (!("scenario" in parsed)) throw new Error(parsed.errors.join("\n"));
const { scenario } = parsed;

if (command === "flows") {
  console.log(JSON.stringify(flows(scenario), null, 2));
} else if (command === "run") {
  const workdir = `data/work/${pathSegment(scenario.name)}`;
  await Deno.mkdir(workdir, { recursive: true });
  await Deno.mkdir("data/runs", { recursive: true });
  await run(scenario, {
    ops,
    journal: await openJournal(`data/runs/${pathSegment(runId)}.jsonl`),
    secrets: secretsFromFile("data/secrets.json"),
    workdir,
  });
  console.log(runId);
} else {
  throw new Error(usage);
}
