package nxtexture

import "fmt"

// Block-linear GOB addressing.
//
// A block-linear (a.k.a. "GOB") texture stores 4x4 blocks in a fixed address
// permutation so each 64-byte grain and each GOB (a 512-byte unit of 8 rows by
// 64 bytes) is contiguous. Two bit orders exist in the shipped data:
//
//	Switch 1: [x0..x3, y0, x4, y1, y2, x5]
//	Switch 2: [x0..x3, y0, y1, x4, y2, x5]
//
// The title-screen archive is a Switch 2 ('Ounc') container, so the Switch 2
// order is the default; the Switch 1 order stays available for completeness.

// gobAddress computes the payload offset of one block at block coordinates
// (bx, by). blockXBytes is the byte offset of the block within its row of
// blocks (bx * 16 for BC3).
func gobAddress(blockXBytes int, by, blockHeight, pitchGobs int, switch2 bool) int {
	base := (by/(8*blockHeight))*512*blockHeight*pitchGobs +
		(blockXBytes/64)*512*blockHeight +
		((by%(8*blockHeight))/8)*512
	x := blockXBytes
	var inner int
	if switch2 {
		inner = ((x>>5)&1)*256 + ((by>>2)&1)*128 +
			((x>>4)&1)*64 + ((by>>1)&1)*32 +
			(by&1)*16 + (x % 16)
	} else {
		inner = ((x%64)/32)*256 + ((by%8)/2)*64 +
			((x%32)/16)*32 + (by%2)*16 + (x % 16)
	}
	return base + inner
}

// DeswizzleBlocks turns a block-linear payload into the plain row-major block
// order that DecodeBC3 consumes.
func DeswizzleBlocks(payload []byte, width, height, blockHeightLog2 int, switch2 bool) ([]byte, error) {
	blocksX, blocksY := BlockCount(width, height)
	if blockHeightLog2 < 0 || blockHeightLog2 > 16 {
		return nil, fmt.Errorf("invalid block height log2 %d", blockHeightLog2)
	}
	blockHeight := 1 << blockHeightLog2
	pitchGobs := (blocksX*BlockBytes + 63) / 64
	slices := (blocksY + 8*blockHeight - 1) / (8 * blockHeight)
	need := slices * 512 * blockHeight * pitchGobs
	if len(payload) < need {
		return nil, fmt.Errorf("block-linear payload is %d bytes, need %d", len(payload), need)
	}
	out := make([]byte, blocksX*blocksY*BlockBytes)
	for by := 0; by < blocksY; by++ {
		for bx := 0; bx < blocksX; bx++ {
			src := gobAddress(bx*BlockBytes, by, blockHeight, pitchGobs, switch2)
			dst := (by*blocksX + bx) * BlockBytes
			copy(out[dst:dst+BlockBytes], payload[src:src+BlockBytes])
		}
	}
	return out, nil
}

// SwizzleBlocks is the inverse of DeswizzleBlocks. The produced payload always
// has the block-linear extent (including the GOB padding), which the shipped
// archive stores in full.
func SwizzleBlocks(linear []byte, width, height, blockHeightLog2 int, switch2 bool) ([]byte, error) {
	blocksX, blocksY := BlockCount(width, height)
	if len(linear) != blocksX*blocksY*BlockBytes {
		return nil, fmt.Errorf("linear block array is %d bytes, need %d", len(linear), blocksX*blocksY*BlockBytes)
	}
	if blockHeightLog2 < 0 || blockHeightLog2 > 16 {
		return nil, fmt.Errorf("invalid block height log2 %d", blockHeightLog2)
	}
	blockHeight := 1 << blockHeightLog2
	pitchGobs := (blocksX*BlockBytes + 63) / 64
	slices := (blocksY + 8*blockHeight - 1) / (8 * blockHeight)
	out := make([]byte, slices*512*blockHeight*pitchGobs)
	for by := 0; by < blocksY; by++ {
		for bx := 0; bx < blocksX; bx++ {
			dst := gobAddress(bx*BlockBytes, by, blockHeight, pitchGobs, switch2)
			src := (by*blocksX + bx) * BlockBytes
			copy(out[dst:dst+BlockBytes], linear[src:src+BlockBytes])
		}
	}
	return out, nil
}
