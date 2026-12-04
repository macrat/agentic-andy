import { anthropic } from "@ai-sdk/anthropic";
import { google } from "@ai-sdk/google";
import { openai } from "@ai-sdk/openai";
import { createOpenAICompatible } from "@ai-sdk/openai-compatible";
import { typeSafeAi } from "@ai-sdk/typesafe-ai";
import { createProviderRegistry } from "ai";
import type { Models } from "./llm.ts";

/**
 * 環境変数で決めるモデル。モデルは `プロバイダ/モデル名` で指す(例: anthropic/claude-sonnet-5-5、
 * local/qwen3:8b)。local は ANDY_LOCAL_LLM_URL(既定は Ollama)の OpenAI 互換 API。
 * 既定のモデルは ANDY_MODEL。API キーは各プロバイダの環境変数(ANTHROPIC_API_KEY など)から読む。
 */
export function envModels(): Models {
  const registry = createProviderRegistry({
    anthropic,
    google,
    openai,
    local: createOpenAICompatible({
      name: "local",
      baseURL: Deno.env.get("ANDY_LOCAL_LLM_URL") ??
        "http://localhost:11434/v1",
      supportsStructuredOutputs: true,
    }),
  }, { separator: "/" });
  const fallback = Deno.env.get("ANDY_MODEL");
  return {
    language(id = fallback) {
      if (!id) throw new Error("model を書くか ANDY_MODEL を設定してください");
      return registry.languageModel(id as never);
    },
    decision: typeSafeAi.decisionModel("jev-latest"),
  };
}
