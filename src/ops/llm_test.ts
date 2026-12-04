import { assertEquals, assertStringIncludes } from "@std/assert";
import { MockLanguageModelV4 } from "ai/test";
import { llmOps, type Models } from "./llm.ts";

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
  const models: Models = {
    language(id) {
      asked.push(id);
      return model;
    },
    decision,
  };
  return { models, model, asked };
}

Deno.test("llm は指示と入力を渡して文章を返す", async () => {
  const { models, model, asked } = reply("こんにちは");
  const output = await llmOps.llm.run(
    { prompt: "挨拶する", input: { name: "A" }, model: "local/x" },
    { models },
  );
  assertEquals(output, "こんにちは");
  assertEquals(asked, ["local/x"]);
  assertStringIncludes(
    JSON.stringify(model.doGenerateCalls[0].prompt),
    '挨拶する\\n\\n{\\"name\\":\\"A\\"}',
  );
});

Deno.test("llm は schema があれば JSON を返す", async () => {
  const { models } = reply('{"urgent":true}');
  const output = await llmOps.llm.run({
    prompt: "急ぎか",
    schema: {
      type: "object",
      properties: { urgent: { type: "boolean" } },
      required: ["urgent"],
    },
  }, { models });
  assertEquals(output, { urgent: true });
});

Deno.test("jev は質問ごとの答えを answers で返す", async () => {
  const { models } = reply("");
  const questions = { ok: { type: "boolean", instructions: "良いか" } };
  assertEquals(await llmOps.jev.run({ state: [1, 2], questions }, { models }), {
    answers: { ok: { type: "boolean", probability: 0.9 } },
  });
});
