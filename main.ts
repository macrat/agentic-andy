import { promptSecret } from "@std/cli/prompt-secret";
import { z } from "zod";
import { parse } from "./src/check.ts";
import { flows } from "./src/flows.ts";
import { openJournal } from "./src/journal.ts";
import { ops } from "./src/ops/mod.ts";
import { pathSegment } from "./src/path_segment.ts";
import { run } from "./src/runner.ts";
import { Scenario } from "./src/scenario.ts";
import { keyring, saveSecret } from "./src/secrets.ts";

const usage =
  "usage: main.ts schema | secret <origin> <name> | (run|flows) <scenario.json> [run-id]";
const [command, arg, runId = crypto.randomUUID()] = Deno.args;
if (command === "schema") {
  console.log(JSON.stringify(z.toJSONSchema(Scenario), null, 2));
  Deno.exit();
}
if (!arg) throw new Error(usage);
if (command === "secret") {
  const name = Deno.args[2];
  if (!name) throw new Error(usage);
  const value = promptSecret(`${arg} の ${name}: `);
  if (!value) throw new Error("値が入力されませんでした");
  await saveSecret(arg, name, value);
  Deno.exit();
}
const parsed = parse(JSON.parse(await Deno.readTextFile(arg)));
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
    secrets: keyring,
    workdir,
  });
  console.log(runId);
} else {
  throw new Error(usage);
}
