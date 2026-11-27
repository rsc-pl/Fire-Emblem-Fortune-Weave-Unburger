package nxtexture_test

import (
	"bytes"
	"encoding/binary"
	"image"
	"testing"

	"fefw/internal/nxtexture"
	"fefw/internal/nxtexture/nxtexturetest"
)

func TestParseBNTXRejectsForeignContainers(t *testing.T) {
	if _, err := nxtexture.ParseBNTX([]byte("NOPE")); err == nil {
		t.Fatal("foreign magic accepted")
	}
	if _, err := nxtexture.ParseBNTX(make([]byte, 0x40)); err == nil {
		t.Fatal("empty container accepted")
	}
}

func TestBNTXFindAndPayloadReplacement(t *testing.T) {
	raw := nxtexturetest.BuildBNTX(nxtexturetest.Options{
		Platform: "Ounc",
		Textures: []nxtexturetest.Texture{
			{Name: "Other^q", Width: 64, Height: 64, BlockHeight: 4},
			{Name: "Title_TitleLogo_USen^q", Width: 1400, Height: 560, BlockHeight: 4},
		},
	})
	c, err := nxtexture.ParseBNTX(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Textures) != 2 || c.Textures[1].Name != "Title_TitleLogo_USen^q" {
		t.Fatalf("textures %+v", c.Textures)
	}
	tex := c.Textures[1]
	if !tex.BC3SRGB() || tex.FormatName() != "BC3 SRGB" {
		t.Fatalf("texture identity %+v", tex)
	}
	if tex.BlockHeightLog2 != 4 || tex.Alignment != 512 || tex.ChannelSelect != [4]byte{2, 3, 4, 5} {
		t.Fatalf("texture descriptor fields %+v", tex)
	}
	if _, err := c.Find("Missing"); err == nil {
		t.Fatal("missing texture accepted")
	}
	before, err := c.Payload(tex.Name)
	if err != nil {
		t.Fatal(err)
	}
	other, err := c.Payload("Other^q")
	if err != nil {
		t.Fatal(err)
	}
	replacement := bytes.Repeat([]byte{0x5a}, len(before))
	if err := c.ReplacePayload(tex.Name, replacement); err != nil {
		t.Fatal(err)
	}
	if err := c.ReplacePayload(tex.Name, replacement[:len(replacement)-1]); err == nil {
		t.Fatal("short payload accepted")
	}
	after, err := c.Payload(tex.Name)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, replacement) {
		t.Fatal("payload not replaced")
	}
	otherAfter, err := c.Payload("Other^q")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(other, otherAfter) {
		t.Fatal("unrelated texture payload changed")
	}
	if len(c.Bytes()) != len(raw) {
		t.Fatalf("container length changed %d -> %d", len(raw), len(c.Bytes()))
	}
	// Only the target payload range may differ.
	start, end := tex.PayloadOffset, tex.PayloadOffset+tex.ImageSize
	for i := range raw {
		same := raw[i] == c.Bytes()[i]
		inside := int64(i) >= start && int64(i) < end
		if inside {
			continue
		}
		if !same {
			t.Fatalf("byte %d outside the payload changed", i)
		}
	}
}

func TestBNTXResolveBC3PayloadMatchesDescriptor(t *testing.T) {
	raw := nxtexturetest.BuildBNTX(nxtexturetest.Options{
		Platform: "Ounc",
		Textures: []nxtexturetest.Texture{
			{Name: "Title_TitleLogo_USen^q", Width: 1400, Height: 560, BlockHeight: 4},
		},
	})
	c, err := nxtexture.ParseBNTX(raw)
	if err != nil {
		t.Fatal(err)
	}
	tex, err := c.Find("Title_TitleLogo_USen^q")
	if err != nil {
		t.Fatal(err)
	}
	size, err := nxtexture.BC3PayloadSize(int(tex.Width), int(tex.Height), tex.BlockHeightLog2)
	if err != nil {
		t.Fatal(err)
	}
	if int64(size) != tex.ImageSize {
		t.Fatalf("payload %d vs descriptor %d", size, tex.ImageSize)
	}
}

func TestSARCParseAndReplaceMember(t *testing.T) {
	members := map[string][]byte{
		"timg/__Combined.bntx": []byte("first member payload"),
	}
	order := []string{"timg/__Combined.bntx"}
	raw := nxtexturetest.BuildSARC(members, order)
	a, err := nxtexture.ParseSARC(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !a.ExactlyOneFile() || len(a.Entries) != 1 {
		t.Fatalf("entries %+v", a.Entries)
	}
	body, err := a.ReadMember("timg/__Combined.bntx")
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "first member payload" {
		t.Fatalf("member body %q", body)
	}
	replacement := []byte("second member payoff") // same length
	if err := a.ReplaceMember("timg/__Combined.bntx", replacement); err != nil {
		t.Fatal(err)
	}
	if err := a.ReplaceMember("timg/__Combined.bntx", []byte("short")); err == nil {
		t.Fatal("short member accepted")
	}
	if got, _ := a.ReadMember("timg/__Combined.bntx"); !bytes.Equal(got, replacement) {
		t.Fatalf("member not replaced: %q", got)
	}
	if len(a.Bytes()) != len(raw) {
		t.Fatalf("archive length changed %d -> %d", len(raw), len(a.Bytes()))
	}
	if _, err := a.Member("nope"); err == nil {
		t.Fatal("missing member accepted")
	}
}

func TestSARCMultipleMembersKeepUnrelatedBytes(t *testing.T) {
	members := map[string][]byte{
		"a.bin": bytes.Repeat([]byte{1}, 16),
		"b.bin": bytes.Repeat([]byte{2}, 24),
	}
	raw := nxtexturetest.BuildSARC(members, []string{"a.bin", "b.bin"})
	a, err := nxtexture.ParseSARC(raw)
	if err != nil {
		t.Fatal(err)
	}
	if a.ExactlyOneFile() {
		t.Fatal("a two-member archive must not claim to be a single-file archive")
	}
	b, err := a.Member("b.bin")
	if err != nil {
		t.Fatal(err)
	}
	original := append([]byte(nil), a.Bytes()...)
	if err := a.ReplaceMember("a.bin", bytes.Repeat([]byte{9}, 16)); err != nil {
		t.Fatal(err)
	}
	aEntry, _ := a.Member("a.bin")
	for i := range original {
		if int64(i) >= aEntry.Start && int64(i) < aEntry.End {
			continue
		}
		if original[i] != a.Bytes()[i] {
			t.Fatalf("byte %d outside the replaced member changed", i)
		}
	}
	_ = b
}

func TestSARCRejectsCorruptHeaders(t *testing.T) {
	raw := nxtexturetest.BuildSARC(map[string][]byte{"x": []byte("abc")}, []string{"x"})
	bad := append([]byte(nil), raw...)
	bad[0] = 'X'
	if _, err := nxtexture.ParseSARC(bad); err == nil {
		t.Fatal("bad magic accepted")
	}
	bad = append([]byte(nil), raw...)
	binary.LittleEndian.PutUint32(bad[8:], uint32(len(raw)+1))
	if _, err := nxtexture.ParseSARC(bad); err == nil {
		t.Fatal("inconsistent file size accepted")
	}
	bad = append([]byte(nil), raw...)
	bad[6] = 0
	if _, err := nxtexture.ParseSARC(bad); err == nil {
		t.Fatal("bad byte order mark accepted")
	}
}

func TestDecodePNGRejectsMissingFile(t *testing.T) {
	if _, err := nxtexture.DecodePNGFile("does-not-exist.png"); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestEncodeBC3ReusingRejectsWrongPayloadSize(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1400, 560))
	if _, _, _, err := nxtexture.EncodeBC3Reusing(img, make([]byte, 10)); err == nil {
		t.Fatal("short payload accepted")
	}
}
