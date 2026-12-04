import { useMutation } from "@tanstack/react-query";
import { useState } from "react";
import { type Problem, problemsOf } from "./api.ts";

/**
 * エディターで書き換える JSON の文書。submit は文書を JSON として action に渡し、
 * 断られたら誤りを problems に、通れば書き換えを捨てる。reveal は誤りの位置をエディターで選ぶ。
 */
export function useJsonDocument(initial: string) {
  const [edited, setEdited] = useState<string>();
  const [problems, setProblems] = useState<Problem[]>([]);
  const [focus, setFocus] = useState<{ path: string }>();
  const text = edited ?? initial;
  const mutation = useMutation({
    mutationFn: (action: (document: unknown) => Promise<unknown>) =>
      action(JSON.parse(text)),
    onSuccess: () => {
      setEdited(undefined);
      setProblems([]);
    },
    onError: (error) => setProblems(problemsOf(error)),
  });
  return {
    editor: { value: text, onChange: setEdited, problems, focus },
    problems,
    dirty: edited !== undefined,
    pending: mutation.isPending,
    submit: mutation.mutateAsync,
    reveal: ({ path }: Problem) => setFocus({ path }),
  };
}
