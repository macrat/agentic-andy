// 画面の場所は URL の # に持つ(#/chat、#/tasks/ID、#/runs/ID、#/settings)。
import { useEffect, useState } from "preact/hooks";

export function navigate(path: string) {
  location.hash = "#" + path;
}

export function useRoute(): string[] {
  const parse = () => (location.hash.replace(/^#\/?/, "") || "chat").split("/");
  const [route, setRoute] = useState(parse);
  useEffect(() => {
    const on = () => setRoute(parse());
    addEventListener("hashchange", on);
    return () => removeEventListener("hashchange", on);
  }, []);
  return route;
}
