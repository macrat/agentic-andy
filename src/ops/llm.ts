import {
  experimental_decide as decide,
  generateText,
  jsonSchema,
  type LanguageModel,
  Output,
} from "ai";
import { z } from "zod";
import { Expr, Json, Name, text } from "../expr.ts";
import type { Op } from "./op.ts";

/** 操作が使うモデル。language はシナリオの model(省くと既定)からモデルを引く。 */
export type Models = {
  language(id?: string): LanguageModel;
  decision: DecideOptions["model"];
};

type DecideOptions = Parameters<typeof decide>[0];

const Question = z.discriminatedUnion("type", [
  z.strictObject({
    type: z.literal("boolean"),
    instructions: z.string(),
    criteria: z.strictObject({
      true: z.string().optional(),
      false: z.string().optional(),
    }).optional(),
  }),
  z.strictObject({
    type: z.literal("choice"),
    instructions: z.string(),
    criteria: z.record(z.string(), z.string()),
  }),
  z.strictObject({
    type: z.literal("score"),
    instructions: z.string(),
    criteria: z.array(z.string()).min(2).max(10),
  }),
]);

export const llmOps = {
  llm: {
    args: {
      prompt: Expr,
      input: Expr.optional(),
      schema: Json.optional().describe("出力の JSON Schema"),
      model: z.string().optional(),
    },
    output: "schema があればそれに合う値、なければ文字列",
    async run({ prompt, input, schema, model }, { models }) {
      const result = await generateText({
        model: models.language(model as string | undefined),
        prompt: input === undefined
          ? text(prompt)
          : `${text(prompt)}\n\n${text(input)}`,
        output: schema === undefined
          ? undefined
          : Output.object({ schema: jsonSchema(schema as object) }),
      });
      return schema === undefined ? result.text : result.output;
    },
  },
  jev: {
    args: {
      state: Expr.describe("判定する対象"),
      questions: z.record(Name, Question),
    },
    output:
      '{ answers: { キー: boolean なら { probability }、choice なら { choice, probabilities? }、score なら { score, probabilities? }。答えられないと { type: "refusal" } } }',
    async run({ state, questions }, { models }) {
      const { answers } = await decide({
        model: models.decision,
        // decide が受け付ける状態は文字列とオブジェクトだけ。
        state: typeof state === "object" && state !== null &&
            !Array.isArray(state)
          ? state as Record<string, never>
          : text(state),
        questions: questions as DecideOptions["questions"],
      });
      return { answers };
    },
  },
} satisfies Record<string, Op<{ models: Models }>>;
