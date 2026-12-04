import {
  experimental_decide as decide,
  generateText,
  jsonSchema,
  type LanguageModel,
  Output,
} from "ai";
import { text } from "../value.ts";
import type { Op } from "./op.ts";

/** 操作が使うモデル。language はシナリオの model(省くと既定)からモデルを引く。 */
export type Models = {
  language(id?: string): LanguageModel;
  decision: DecideOptions["model"];
};

type DecideOptions = Parameters<typeof decide>[0];

export function llmOps(models: Models): Record<string, Op> {
  return {
    llm: async ({ prompt, input, schema, model }) => {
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
    jev: async ({ state, questions }) => ({
      answers: (await decide({
        model: models.decision,
        // decide が受け付ける状態は文字列とオブジェクトだけ。
        state: typeof state === "object" && state !== null &&
            !Array.isArray(state)
          ? state as Record<string, never>
          : text(state),
        questions: questions as DecideOptions["questions"],
      })).answers,
    }),
  };
}
