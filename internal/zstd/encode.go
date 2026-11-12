package zstd

import "encoding/binary"

// Encode produces a deterministic Zstandard frame made only of raw blocks.
//
// The output is intentionally simple: one single-segment frame with an
// explicit 4-byte content size and 128 KiB raw blocks. It is valid RFC 8878
// data that any conforming decoder can read. The encoder does not use
// dictionaries, back-references or entropy coding, so identical input always
// produces byte-identical output and the result is independent of the host
// zstd library version.
//
// Raw blocks are a lossless representation, not a compression win. Callers use
// this when reproducibility and zero external dependencies matter more than
// file size. Inputs larger than 4 GiB are not supported by the single-segment
// frame content-size field.
func Encode(src []byte) []byte {
	const maxRawBlock = 128 << 10
	const frameHeaderLen = 9 // magic(4) + descriptor(1) + content size(4)

	blocks := (len(src) + maxRawBlock - 1) / maxRawBlock
	if blocks == 0 {
		blocks = 1
	}
	out := make([]byte, 0, frameHeaderLen+blocks*3+len(src))

	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], 0xfd2fb528)
	out = append(out, hdr[:]...)
	// 0xA0: single-segment frame, 4-byte Frame_Content_Size, no checksum and
	// no dictionary id. RFC 8878 section 3.1.1.1.1.
	out = append(out, 0xa0)
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(src)))
	out = append(out, hdr[:]...)

	offset := 0
	for {
		size := len(src) - offset
		if size > maxRawBlock {
			size = maxRawBlock
		}
		last := offset+size == len(src)
		blockHeader := uint32(size) << 3
		if last {
			blockHeader |= 1
		}
		out = append(out,
			byte(blockHeader),
			byte(blockHeader>>8),
			byte(blockHeader>>16),
		)
		out = append(out, src[offset:offset+size]...)
		offset += size
		if last {
			return out
		}
	}
}
