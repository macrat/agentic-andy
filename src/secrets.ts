import { AsyncEntry } from "@napi-rs/keyring";

/** 秘密情報を名前で引く。 */
export type Secrets = (name: string) => Promise<string>;

const service = "agentic-andy";

/** OS のキーチェーン(macOS のキーチェーン、Windows の資格情報マネージャー、Linux の Secret Service)に置く。 */
export const keyring: Secrets = async (name) => {
  const value = await new AsyncEntry(service, name).getPassword();
  if (value === null) throw new Error(`秘密情報がありません: ${name}`);
  return value;
};

export const saveSecret = (name: string, value: string): Promise<void> =>
  new AsyncEntry(service, name).setPassword(value);
