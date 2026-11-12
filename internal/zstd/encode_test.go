package zstd

import (
	"bytes"
	"encoding/binary"
	"io"
	"os/exec"
	"testing"
)

func decodeAll(t *testing.T, data []byte) []byte {
	t.Helper()
	got, err := io.ReadAll(NewReader(bytes.NewReader(data)))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return got
}

func TestEncodeRoundtripsRawFrames(t *testing.T) {
	cases := [][]byte{
		nil,
		{},
		[]byte("hello"),
		bytes.Repeat([]byte("A"), 1),
		bytes.Repeat([]byte("abc123"), 1000),
		bytes.Repeat([]byte{0x00, 0x01, 0xfe, 0xff}, 128<<10/4),
		bytes.Repeat([]byte("0123456789abcdef"), (128<<10)/16+1),
	}
	for _, in := range cases {
		frame := Encode(in)
		if len(frame) < 9 {
			t.Fatalf("frame too short for %d-byte input", len(in))
		}
		if got := binary.LittleEndian.Uint32(frame[0:4]); got != 0xfd2fb528 {
			t.Fatalf("magic=%#x", got)
		}
		if frame[4] != 0xa0 {
			t.Fatalf("descriptor=%#x", frame[4])
		}
		if got := binary.LittleEndian.Uint32(frame[5:9]); got != uint32(len(in)) {
			t.Fatalf("content size=%d want %d", got, len(in))
		}
		if got := decodeAll(t, frame); !bytes.Equal(got, in) {
			t.Fatalf("roundtrip differs for %d-byte input: got %d bytes", len(in), len(got))
		}
	}
}

func TestEncodeIsDeterministic(t *testing.T) {
	in := bytes.Repeat([]byte("deterministic"), 20000)
	a := Encode(in)
	b := Encode(append([]byte(nil), in...))
	if !bytes.Equal(a, b) {
		t.Fatal("same input produced different frames")
	}
}

func TestEncodeOutputAcceptedByExternalZstd(t *testing.T) {
	bin, err := exec.LookPath("zstd")
	if err != nil {
		t.Skip("zstd command not available")
	}
	in := bytes.Repeat([]byte("external zstd check\n"), 20000)
	frame := Encode(in)
	cmd := exec.Command(bin, "-q", "-d", "-c")
	cmd.Stdin = bytes.NewReader(frame)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("zstd -d: %v", err)
	}
	if !bytes.Equal(out, in) {
		t.Fatalf("external decoder output differs: %d vs %d", len(out), len(in))
	}
}

func TestEncodeBlockBoundaries(t *testing.T) {
	const maxRawBlock = 128 << 10
	for _, n := range []int{0, 1, maxRawBlock - 1, maxRawBlock, maxRawBlock + 1, 2 * maxRawBlock} {
		frame := Encode(make([]byte, n))
		blockCount := (n + maxRawBlock - 1) / maxRawBlock
		if blockCount == 0 {
			blockCount = 1
		}
		want := 9 + blockCount*3 + n
		if len(frame) != want {
			t.Fatalf("input %d: frame len=%d want %d", n, len(frame), want)
		}
		// Confirm every block header carries the last-block flag only on the
		// final block.
		off := 9
		for i := 0; i < blockCount; i++ {
			h := uint32(frame[off]) | uint32(frame[off+1])<<8 | uint32(frame[off+2])<<16
			if gotLast := h&1 != 0; gotLast != (i == blockCount-1) {
				t.Fatalf("input %d block %d last=%v", n, i, gotLast)
			}
			off += 3 + int(h>>3)
		}
	}
}
