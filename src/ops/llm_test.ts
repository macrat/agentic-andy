import { assertEquals, assertStringIncludes } from "@std/assert";
import { MockLanguageModelV4 } from "ai/test";
import { llmOps, type Models } from "./llm.ts";

import type { OpContext } from "./op.ts";

const context = { workdir: "." } as OpContext;

const decision: Models["decision"] = {
  specificationVersion: "v4",
  provider: "test",
  modelId: "jev",
  supportedQuestionTypes: ["boolean"],
  doDecide: () =>
    Promise.resolve({
      answers: { ok: { type: "boolean", probability: 0.9 } },
      warnings: [],
    }),
};

function reply(text: string) {
  const model = new MockLanguageModelV4({
    doGenerate: {
      content: [{ type: "text", text }],
      finishReason: { unified: "stop", raw: undefined },
      usage: {
        inputTokens: {
          total: 1,
          noCache: 1,
          cacheRead: undefined,
          cacheWrite: undefined,
        },
        outputTokens: { total: 1, text: 1, reasoning: undefined },
      },
      warnings: [],
    },
  });
  const asked: (string | undefined)[] = [];
  const ops = llmOps({
    language(id) {
      asked.push(id);
      return model;
    },
    decision,
  });
  return { ops, model, asked };
}

Deno.test("llm は指示と入力を渡して文章を返す", async () => {
  const { ops, model, asked } = reply("こんにちは");
  const output = await ops.llm(
    { prompt: "挨拶する", input: { name: "A" }, model: "local/x" },
    context,
  );
  assertEquals(output, "こんにちは");
  assertEquals(asked, ["local/x"]);
  assertStringIncludes(
    JSON.stringify(model.doGenerateCalls[0].prompt),
    '挨拶する\\n\\n{\\"name\\":\\"A\\"}',
  );
});

Deno.test("llm は schema があれば JSON を返す", async () => {
  const { ops } = reply('{"urgent":true}');
  const output = await ops.llm({
    prompt: "急ぎか",
    schema: {
      type: "object",
      properties: { urgent: { type: "boolean" } },
      required: ["urgent"],
    },
  }, context);
  assertEquals(output, { urgent: true });
});

Deno.test("jev は質問ごとの答えを answers で返す", async () => {
  const ops = llmOps({ language: () => reply("").model, decision });
  const questions = { ok: { type: "boolean", instructions: "良いか" } };
  assertEquals(await ops.jev({ state: [1, 2], questions }, context), {
    answers: { ok: { type: "boolean", probability: 0.9 } },
  });
});
