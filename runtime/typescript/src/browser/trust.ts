const LOOPBACK_IPV4 = /^127(?:\.\d{1,3}){3}$/;
const LOOPBACK_IPV6 = "[::1]";
const LOCALHOST_NAME = "localhost";
const LOCALHOST_SUFFIX = ".localhost";

export function potentiallyTrustworthy(url: URL): boolean {
  switch (url.protocol) {
    case "https:":
    case "file:":
    case "data:":
      return true;
    case "http:":
      return loopback(url.hostname);
    default:
      return false;
  }
}

// The URL parser has already rewritten forms such as "127.1" and "LOCALHOST".
function loopback(hostname: string): boolean {
  return (
    hostname === LOCALHOST_NAME ||
    hostname.endsWith(LOCALHOST_SUFFIX) ||
    hostname === LOOPBACK_IPV6 ||
    LOOPBACK_IPV4.test(hostname)
  );
}
