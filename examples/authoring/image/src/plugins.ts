import { contribution, defineUnit } from "@frame/sdk";
import { inspectors, INSPECTOR_UNIT, PNG_FORMAT, type Inspector } from "./contracts";

const PNG_SIGNATURE = Uint8Array.of(137, 80, 78, 71, 13, 10, 26, 10);
const PNG_HEADER_TYPE = "IHDR";
const PNG_HEADER_LENGTH = 13;
const CHUNK_PREFIX_LENGTH = 8;
const CHUNK_CHECKSUM_LENGTH = 4;

const inspect: Inspector = async (image, signal) => {
  signal.throwIfAborted();
  const dataOffset = PNG_SIGNATURE.length + CHUNK_PREFIX_LENGTH;
  if (
    image.length < dataOffset + PNG_HEADER_LENGTH + CHUNK_CHECKSUM_LENGTH ||
    !PNG_SIGNATURE.every((byte, offset) => image[offset] === byte)
  ) {
    throw new Error("the image is not a PNG file");
  }
  const header = new DataView(image.buffer, image.byteOffset, image.byteLength);
  const type = new TextDecoder().decode(
    image.subarray(PNG_SIGNATURE.length + Uint32Array.BYTES_PER_ELEMENT, dataOffset),
  );
  if (type !== PNG_HEADER_TYPE || header.getUint32(PNG_SIGNATURE.length) !== PNG_HEADER_LENGTH) {
    throw new Error(`the PNG file does not start with the chunk ${PNG_HEADER_TYPE}`);
  }
  const width = header.getUint32(dataOffset);
  const height = header.getUint32(dataOffset + Uint32Array.BYTES_PER_ELEMENT);
  if (width === 0 || height === 0) throw new Error("the PNG file has no width or no height");
  return { width, height };
};

export const units = [
  defineUnit({
    id: INSPECTOR_UNIT,
    imports: {},
    exports: { [PNG_FORMAT]: inspectors },
    setup() {
      return { [PNG_FORMAT]: contribution({ format: PNG_FORMAT }, inspect) };
    },
  }),
];
