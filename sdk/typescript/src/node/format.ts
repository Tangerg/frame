import { isIPv6 } from "node:net";
import profile from "./profile.generated.json" with { type: "json" };

export function checkFormat(name: unknown): asserts name is string {
  if (typeof name !== "string" || !Object.values(profile.formats).includes(name))
    throw new Error("portable: unsupported schema format");
}

// MIME tokens follow RFC 2045. The web MIME parser accepts broken
// parameters and discards duplicates that the retained declaration keeps.
const mimeToken = /[!#$%&'*+.^_`{|}~\w-]+/.source;
const mimeEssence = new RegExp(String.raw`^\p{White_Space}*${mimeToken}/${mimeToken}\p{White_Space}*$`, "u");
const quotedParameter = /"(?:[^"\\\r\n]|\\[^\r\n])*"/.source;

function mediaType(value: string): boolean {
  const start = value.indexOf(";");
  const essence = start < 0 ? value : value.slice(0, start);
  if (!mimeEssence.test(essence)) return false;
  if (start < 0) return true;

  const parameter = new RegExp(
    String.raw`;\p{White_Space}*(${mimeToken})\p{White_Space}*=\p{White_Space}*(${mimeToken}|${quotedParameter})\p{White_Space}*`,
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

const resourceSyntax = new RegExp(profile.resourceUriPattern, "u");

function resourceURI(value: string): boolean {
  const match = resourceSyntax.exec(value);
  const parts = match?.groups;
  if (!parts?.scheme || match?.[0] !== value) return false;
  if (parts.ip && !isIPv6(parts.ip)) return false;
  if (parts.port && Number(parts.port) > 65535) return false;
  switch (parts.scheme.toLowerCase()) {
    case "http":
    case "https":
    case "ws":
    case "wss":
    case "ftp":
      return !!parts.host;
    case "file":
      return !parts.user && !parts.port;
    default:
      return true;
  }
}

const minutesPerHour = 60;
const hoursPerDay = 24;
const minutesPerDay = minutesPerHour * hoursPerDay;
const maximumSecond = 60;
const twoDigitInteger = /^[0-9]{2}$/;

function date(value: string): boolean {
  const match = /^([0-9]{4})-([0-9]{2})-([0-9]{2})$/.exec(value);
  if (!match) return false;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const instant = new Date(0);
  // Date.UTC treats years below 100 as 1900-based, unlike the schema compiler.
  instant.setUTCFullYear(year, month - 1, day);
  return instant.getUTCFullYear() === year && instant.getUTCMonth() === month - 1 && instant.getUTCDate() === day;
}

function clockPart(value: string): number {
  return twoDigitInteger.test(value) ? Number(value) : Number.NaN;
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
    hour < hoursPerDay &&
    minute >= 0 &&
    minute < minutesPerHour &&
    second >= 0 &&
    second <= maximumSecond
    ? { hour, minute, second }
    : undefined;
}

/** Reads a zone designator as minutes to add to reach UTC. */
function zoneOffset(zone: string): number | undefined {
  if (zone === "Z" || zone === "z") return 0;
  if (zone.length !== 6 || (zone[0] !== "+" && zone[0] !== "-") || zone[3] !== ":") return undefined;
  const hour = clockPart(zone.slice(1, 3));
  const minute = clockPart(zone.slice(4, 6));
  if (!(hour >= 0 && hour < hoursPerDay) || !(minute >= 0 && minute < minutesPerHour)) return undefined;
  const offset = hour * minutesPerHour + minute;
  return zone[0] === "-" ? offset : -offset;
}

/** A leap second is valid only in the last minute of the UTC day. */
function time(value: string): boolean {
  const parts = clock(value);
  if (!parts) return false;
  const zone = value.slice(8).replace(/^\.[0-9]+/, "");
  if (zone.startsWith(".")) return false;
  const offset = zoneOffset(zone);
  if (offset === undefined) return false;
  const utcMinute = (parts.hour * minutesPerHour + parts.minute + offset + minutesPerDay) % minutesPerDay;
  return parts.second < maximumSecond || utcMinute === minutesPerDay - 1;
}

function pointer(value: string): boolean {
  if (value !== "" && !value.startsWith("/")) return false;
  for (let index = 0; index < value.length; index++) {
    if (value[index] === "~" && !["0", "1"].includes(value[++index]!)) return false;
  }
  return true;
}

// These predicates implement the portable format contract; engine defaults
// cannot widen it independently of the Go and Node conformance corpus.
export function validateFormat(name: string, value: unknown): boolean {
  if (typeof value !== "string") return true;
  const formats = profile.formats;
  switch (name) {
    case formats.base64:
      return value.length % 4 === 0 && /^[a-zA-Z0-9+/]*={0,2}$/.test(value);
    case formats.mediaType:
      return mediaType(value);
    case formats.resourceUri:
      return resourceURI(value);
    case formats.date:
      return date(value);
    case formats.time:
      return time(value);
    case formats.dateTime:
      return (
        value.length >= 20 &&
        (value[10] === "T" || value[10] === "t") &&
        date(value.slice(0, 10)) &&
        time(value.slice(11))
      );
    case formats.uuid:
      return /^[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$/.test(value);
    case formats.jsonPointer:
      return pointer(value);
    case formats.relativeJSONPointer: {
      const prefix = /^(?:0|[1-9][0-9]*)/.exec(value);
      if (!prefix) return false;
      const suffix = value.slice(prefix[0].length);
      return suffix === "#" || pointer(suffix);
    }
    default:
      throw new Error("portable: unsupported schema format");
  }
}
