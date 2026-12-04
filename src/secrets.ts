/** 秘密情報を、入力先のオリジンと名前で引く。登録したオリジン以外では引けない。 */
export type Secrets = (origin: string, name: string) => Promise<string>;

/** OS のキーチェーン(macOS のキーチェーン、Windows の資格情報マネージャー、Linux の Secret Service)の項目。ネイティブモジュールは使うときだけ読み込む。 */
const entry = async (origin: string, name: string) => {
  const { origin: normalized } = new URL(origin);
  if (normalized === "null") throw new Error(`オリジンがありません: ${origin}`);
  const { AsyncEntry } = await import("@napi-rs/keyring");
  return new AsyncEntry("agentic-andy", `${name}@${normalized}`);
};

export const keyring: Secrets = async (origin, name) => {
  const value = await (await entry(origin, name)).getPassword();
  if (value === null) {
    throw new Error(`${origin} の秘密情報 ${name} がありません`);
  }
  return value;
};

export const saveSecret = async (origin: string, name: string, value: string) =>
  await (await entry(origin, name)).setPassword(value);
