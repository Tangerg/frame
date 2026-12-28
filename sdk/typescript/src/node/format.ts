import { isIPv6 } from "node:net";
import { PROFILE } from "./profile.generated.js";

// RFC 2045. The MIMEType class also accepts malformed parameters.
const MIME_TOKEN = /[!#$%&'*+.^_`{|}~\w-]+/.source;
const MIME_ESSENCE = new RegExp(String.raw`^\p{White_Space}*${MIME_TOKEN}/${MIME_TOKEN}\p{White_Space}*$`, "u");
const QUOTED_PARAMETER = /"(?:[^"\\\r\n]|\\[^\r\n])*"/.source;

function mediaType(value: string): boolean {
  const start = value.indexOf(";");
  const essence = start < 0 ? value : value.slice(0, start);
  if (!MIME_ESSENCE.test(essence)) return false;
  if (start < 0) return true;

  const parameter = new RegExp(
    String.raw`;\p{White_Space}*(${MIME_TOKEN})\p{White_Space}*=\p{White_Space}*(${MIME_TOKEN}|${QUOTED_PARAMETER})\p{White_Space}*`,
    "uy",
  );
  const seen = new Map<string, string>();
  parameter.lastIndex = start;
  while (parameter.lastIndex < value.length) {
    const offset = parameter.lastIndex;
    const match = parameter.exec(value);
    const key = match?.[1]?.toLowerCase();
    const raw = match?.[2];
    if (!key || !raw) {
      if (/^;\p{White_Space}*$/u.test(value.slice(offset))) break;
      return false;
    }
    const decoded = raw.startsWith('"') ? raw.slice(1, -1).replace(/\\([()<>@,;:\\"/[\]?=])/g, "$1") : raw;
    if (seen.has(key) && seen.get(key) !== decoded) return false;
    seen.set(key, decoded);
  }
  return true;
}

// These two only split. A pattern that also checked the text would repeat
// alternatives, which exhausts the stack on a long data URI.
const URI_SYNTAX =
  /^(?<scheme>[a-zA-Z][a-zA-Z0-9+.-]*):(?:\/\/(?<authority>[^/?#]*))?(?<path>[^?#]*)(?:\?(?<query>[^#]*))?(?:#(?<fragment>.*))?$/s;
const AUTHORITY_SYNTAX =
  /^(?:(?:(?<user>[^@]*)@)?(?:\[(?<ip>[0-9a-fA-F:.]+)\]|(?<name>[^:%]+))(?::(?<port>[0-9]+))?)?$/;

function uriText(delimiters: string): (text: string | undefined) => boolean {
  const refused = new RegExp(
    String.raw`[^\w.~!$&'()*+,;=%${delimiters}\u{a1}-\u{10ffff}-]|\p{White_Space}|%(?![0-9a-fA-F]{2})`,
    "u",
  );
  return (text = "") => !refused.test(text);
}

const uriName = uriText("");
const uriUser = uriText(":");
const uriPath = uriText(":@/");
const uriQuery = uriText(":@/?");

function resourceURI(value: string): boolean {
  const uri = URI_SYNTAX.exec(value)?.groups;
  if (!uri?.scheme || !(uri.authority || uri.path)) return false;
  if (!uriPath(uri.path) || !uriQuery(uri.query) || !uriQuery(uri.fragment)) return false;
  const authority = AUTHORITY_SYNTAX.exec(uri.authority ?? "")?.groups;
  if (!authority || !uriUser(authority.user) || !uriName(authority.name)) return false;
  if ((authority.ip && !isIPv6(authority.ip)) || Number(authority.port) > 65535) return false;
  switch (uri.scheme.toLowerCase()) {
    case "http":
    case "https":
    case "ws":
    case "wss":
    case "ftp":
      return !!uri.authority;
    case "file":
      return authority.user === undefined && authority.port === undefined;
    default:
      return true;
  }
}

const MINUTES_PER_HOUR = 60;
const HOURS_PER_DAY = 24;
const MINUTES_PER_DAY = MINUTES_PER_HOUR * HOURS_PER_DAY;
const MAX_SECOND = 60;
const TWO_DIGIT_INTEGER = /^[0-9]{2}$/;

function date(value: string): boolean {
  const match = /^([0-9]{4})-([0-9]{2})-([0-9]{2})$/.exec(value);
  if (!match) return false;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const instant = new Date(0);
  // Date.UTC maps years below 100 to the twentieth century.
  instant.setUTCFullYear(year, month - 1, day);
  return instant.getUTCFullYear() === year && instant.getUTCMonth() === month - 1 && instant.getUTCDate() === day;
}

function clockPart(value: string): number {
  return TWO_DIGIT_INTEGER.test(value) ? Number(value) : Number.NaN;
}

interface Clock {
  readonly hour: number;
  readonly minute: number;
  readonly second: number;
}

function clock(value: string): Clock | undefined {
  if (value.length < 9 || value[2] !== ":" || value[5] !== ":") return undefined;
  const hour = clockPart(value.slice(0, 2));
  const minute = clockPart(value.slice(3, 5));
  const second = clockPart(value.slice(6, 8));
  return hour >= 0 &&
    hour < HOURS_PER_DAY &&
    minute >= 0 &&
    minute < MINUTES_PER_HOUR &&
    second >= 0 &&
    second <= MAX_SECOND
    ? { hour, minute, second }
    : undefined;
}

function zoneOffset(zone: string): number | undefined {
  if (zone === "Z" || zone === "z") return 0;
  if (zone.length !== 6 || (zone[0] !== "+" && zone[0] !== "-") || zone[3] !== ":") return undefined;
  const hour = clockPart(zone.slice(1, 3));
  const minute = clockPart(zone.slice(4, 6));
  if (!(hour >= 0 && hour < HOURS_PER_DAY) || !(minute >= 0 && minute < MINUTES_PER_HOUR)) return undefined;
  const offset = hour * MINUTES_PER_HOUR + minute;
  return zone[0] === "-" ? offset : -offset;
}

/** RFC 3339 allows a leap second only in the last minute of a UTC day. */
function time(value: string): boolean {
  const parts = clock(value);
  if (!parts) return false;
  const zone = value.slice(8).replace(/^\.[0-9]+/, "");
  if (zone.startsWith(".")) return false;
  const offset = zoneOffset(zone);
  if (offset === undefined) return false;
  const utcMinute = (parts.hour * MINUTES_PER_HOUR + parts.minute + offset + MINUTES_PER_DAY) % MINUTES_PER_DAY;
  return parts.second < MAX_SECOND || utcMinute === MINUTES_PER_DAY - 1;
}

function pointer(value: string): boolean {
  if (value !== "" && !value.startsWith("/")) return false;
  for (let index = 0; index < value.length; index++) {
    if (value[index] === "~" && !["0", "1"].includes(value[++index]!)) return false;
  }
  return true;
}

type Format = keyof typeof PROFILE.formats;
const FORMATS = Object.keys(PROFILE.formats) as Format[];
const PREDICATES: Record<Format, (text: string) => boolean> = {
  base64: (value) => value.length % 4 === 0 && /^[a-zA-Z0-9+/]*={0,2}$/.test(value),
  mediaType,
  resourceUri: resourceURI,
  date,
  time,
  dateTime: (value) =>
    value.length >= 20 && (value[10] === "T" || value[10] === "t") && date(value.slice(0, 10)) && time(value.slice(11)),
  uuid: (value) => /^[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$/.test(value),
  jsonPointer: pointer,
  relativeJSONPointer(value) {
    const prefix = /^(?:0|[1-9][0-9]*)/.exec(value);
    if (!prefix) return false;
    const suffix = value.slice(prefix[0].length);
    return suffix === "#" || pointer(suffix);
  },
};

export function compileFormat(name: unknown): (value: unknown) => boolean {
  const key = FORMATS.find((key) => PROFILE.formats[key] === name);
  if (key === undefined) throw new Error(`the schema format ${JSON.stringify(name)} is not supported`);
  const accepts = PREDICATES[key];
  return (value) => typeof value !== "string" || accepts(value);
}
