/** 秘密情報を名前で引く。 */
export type Secrets = (name: string) => Promise<string>;

/** OS のキーチェーン(macOS のキーチェーン、Windows の資格情報マネージャー、Linux の Secret Service)の項目。ネイティブモジュールは使うときだけ読み込む。 */
const entry = async (name: string) =>
  new (await import("@napi-rs/keyring")).AsyncEntry("agentic-andy", name);

export const keyring: Secrets = async (name) => {
  const value = await (await entry(name)).getPassword();
  if (value === null) throw new Error(`秘密情報がありません: ${name}`);
  return value;
};

export const saveSecret = async (name: string, value: string) =>
  await (await entry(name)).setPassword(value);
