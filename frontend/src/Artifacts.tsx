import type { Artifact } from "./api.ts";
import { when } from "./queries.ts";
import { Icon } from "./ui.tsx";

const units = ["B", "KB", "MB", "GB"];
/** ファイルの大きさを読みやすくする。 */
function size(bytes: number) {
  let i = 0;
  while (bytes >= 1024 && i < units.length - 1) {
    bytes /= 1024;
    i++;
  }
  return `${i ? bytes.toFixed(1) : bytes} ${units[i]}`;
}

/**
 * シナリオが残したファイル。名前で開き(PDF や画像などはその場で、ほかはサーバーが保存させる)、
 * 隣のボタンで保存する。
 */
export function Artifacts({ artifacts }: { artifacts: Artifact[] }) {
  if (!artifacts.length) return <p className="empty">ありません。</p>;
  return (
    <ul className="artifacts">
      {artifacts.map((a) => {
        const url = `/api/runs/${a.run}/artifacts/${encodeURIComponent(a.name)}`;
        return (
          <li key={`${a.run}/${a.name}`}>
            <Icon name="file" />
            <a href={url} target="_blank" rel="noreferrer">{a.name}</a>
            <span className="detail">
              {size(a.size)} · {when(a.createdAt)}
              {a.expiresAt && ` · ${when(a.expiresAt)} まで残す`}
            </span>
            <a
              href={`${url}?download=1`}
              download={a.name}
              title={`${a.name} を保存`}
              aria-label={`${a.name} を保存`}
            >
              <Icon name="desktop-download" />
            </a>
          </li>
        );
      })}
    </ul>
  );
}
