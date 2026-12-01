import { Point } from "@frame/sdk";
import {
  inspectorContract,
  type Dimensions,
  type ImageFormat,
} from "./contracts.generated";

export type Inspector = (
  image: Uint8Array,
  signal: AbortSignal,
) => Promise<Dimensions>;

export const inspectors = new Point<ImageFormat, Inspector>(inspectorContract);
export const pngFormat = "png";
export const inspectorUnit = "png-inspector";
