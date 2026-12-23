const loopbackIPv4 = /^127(?:\.\d{1,3}){3}$/;
const loopbackIPv6 = "[::1]";
const localhostName = "localhost";
const localhostSuffix = ".localhost";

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
    hostname === localhostName ||
    hostname.endsWith(localhostSuffix) ||
    hostname === loopbackIPv6 ||
    loopbackIPv4.test(hostname)
  );
}
