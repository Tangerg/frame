import { contribution, defineUnit } from "@frame/sdk";
import { inspectors, inspectorUnit, pngFormat, type Inspector } from "./contracts";

const pngSignature = Uint8Array.of(137, 80, 78, 71, 13, 10, 26, 10);
const pngHeaderType = "IHDR";
const pngHeaderLength = 13;
const chunkPrefixLength = 8;
const chunkChecksumLength = 4;

const inspect: Inspector = async (image, signal) => {
  signal.throwIfAborted();
  const dataOffset = pngSignature.length + chunkPrefixLength;
  if (
    image.length < dataOffset + pngHeaderLength + chunkChecksumLength ||
    !pngSignature.every((byte, offset) => image[offset] === byte)
  ) {
    throw new Error("the image is not a PNG file");
  }
  const header = new DataView(image.buffer, image.byteOffset, image.byteLength);
  const type = new TextDecoder().decode(
    image.subarray(pngSignature.length + Uint32Array.BYTES_PER_ELEMENT, dataOffset),
  );
  if (type !== pngHeaderType || header.getUint32(pngSignature.length) !== pngHeaderLength) {
    throw new Error(`the PNG file does not start with the chunk ${pngHeaderType}`);
  }
  const width = header.getUint32(dataOffset);
  const height = header.getUint32(dataOffset + Uint32Array.BYTES_PER_ELEMENT);
  if (width === 0 || height === 0) throw new Error("the PNG file has no width or no height");
  return { width, height };
};

export const units = [
  defineUnit({
    id: inspectorUnit,
    imports: {},
    exports: { [pngFormat]: inspectors },
    setup() {
      return { [pngFormat]: contribution({ format: pngFormat }, inspect) };
    },
  }),
];
