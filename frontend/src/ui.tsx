import type { Problem } from "./api.ts";

export const Icon = ({ name, slot }: { name: string; slot?: string }) => (
  <i className={`codicon codicon-${name}`} slot={slot} aria-hidden />
);

/** 誤りの一覧。onSelect があれば、押すとその位置を選ぶ。 */
export function Problems(
  { problems, onSelect }: {
    problems: Problem[];
    onSelect?: (problem: Problem) => void;
  },
) {
  return problems.map((p, i) => (
    <button
      type="button"
      key={i}
      className="problem"
      disabled={!onSelect}
      onClick={() => onSelect?.(p)}
    >
      <Icon name="error" />
      <span>{p.message}</span>
      {p.path && <span className="path">{p.path}</span>}
    </button>
  ));
}
