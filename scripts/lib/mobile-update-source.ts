const OFFICIAL_UPDATE_HOSTS = ["expo.dev", "expo.io", "exp.host", "eas.sh", "t3.codes"];

/** A public feed URL, never a credential or an upstream account switch. */
export function resolveT3liteUpdateUrl(
  value: string | undefined,
  allowLocalHttp = false,
): string | undefined {
  if (!value?.trim()) return undefined;
  let url: URL;
  try {
    url = new URL(value.trim());
  } catch {
    throw new Error("T3LITE_UPDATE_URL must be an absolute self-hosted HTTPS URL.");
  }
  const hostname = url.hostname.toLowerCase().replace(/\.$/, "");
  const loopback = ["localhost", "127.0.0.1", "[::1]"].includes(hostname);
  if (
    (url.protocol !== "https:" && !(allowLocalHttp && loopback && url.protocol === "http:")) ||
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    OFFICIAL_UPDATE_HOSTS.some((host) => hostname === host || hostname.endsWith(`.${host}`))
  ) {
    throw new Error(
      "T3LITE_UPDATE_URL requires self-hosted HTTPS without credentials, query or fragment; loopback HTTP needs T3LITE_UPDATE_ALLOW_LOCAL_HTTP=1.",
    );
  }
  return url.href;
}
