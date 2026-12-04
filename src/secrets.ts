export type Secrets = (name: string) => Promise<string>;

export function secretsFromFile(path: string): Secrets {
  return async (name) => {
    const value = JSON.parse(await Deno.readTextFile(path))[name];
    if (typeof value !== "string") {
      throw new Error(`秘密情報がありません: ${name}`);
    }
    return value;
  };
}
