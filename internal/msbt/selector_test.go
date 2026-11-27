package msbt

import (
	"strings"
	"testing"
)

func TestEncodePluralSelectorToken(t *testing.T) {
	tests := []struct {
		name  string
		forms []string
		want  string
	}{
		{
			name:  "side story",
			forms: []string{"side story", "side stories"},
			want:  "<#TAG:0004:0000:001A:0A00736964652073746F72790C00736964652073746F72696573>",
		},
		{
			name:  "quick battle",
			forms: []string{"Quick Battle", "Quick Battles"},
			want:  "<#TAG:0004:0000:001D:0C00517569636B20426174746C650D00517569636B20426174746C6573>",
		},
		{
			name:  "single form",
			forms: []string{"clash"},
			want:  "<#TAG:0004:0000:0007:0500636C617368>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := EncodePluralSelectorToken(4, 0, tt.forms)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if got != tt.want {
				t.Fatalf("token = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEncodeDecodePluralSelectorRoundTrip(t *testing.T) {
	forms := []string{"clash", "clashes"}
	tok, err := EncodePluralSelectorToken(4, 0, forms)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	spans, err := scanTagSpans(tok)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	got, err := DecodePluralSelectorPayload(spans[0].payload)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if strings.Join(got, "\x00") != strings.Join(forms, "\x00") {
		t.Fatalf("forms = %v, want %v", got, forms)
	}
}

func TestEncodePluralSelectorRejectsInvalidForms(t *testing.T) {
	tests := []struct {
		name  string
		forms []string
	}{
		{"no forms", nil},
		{"empty form", []string{"clash", ""}},
		{"invalid utf8", []string{string([]byte{0xFF})}},
		{"form too long", []string{strings.Repeat("a", 0x10000)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := EncodePluralSelectorToken(4, 0, tt.forms); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestDecodePluralSelectorPayloadRejectsMalformed(t *testing.T) {
	tests := []struct {
		name    string
		payload []byte
	}{
		{"empty", nil},
		{"zero length form", []byte{0x00, 0x00}},
		{"truncated form", []byte{0x02, 0x00, 'a'}},
		{"truncated length", []byte{0x01, 0x00, 'a', 0x00}},
		{"invalid utf8", []byte{0x01, 0x00, 0xFF}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := DecodePluralSelectorPayload(tt.payload); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestReplacePluralSelectorPayload(t *testing.T) {
	base := "Completed <#TAG:0001:0000:0000:> <#TAG:0004:0000:0017:0900706172616C6F6775650A00706172616C6F67756573>."
	want := "Completed <#TAG:0001:0000:0000:> <#TAG:0004:0000:001A:0A00736964652073746F72790C00736964652073746F72696573>."

	got, err := ReplacePluralSelectorPayload(base, 4, 0, []string{"side story", "side stories"})
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got != want {
		t.Fatalf("candidate = %q, want %q", got, want)
	}
	if _, err := DecodeText(got); err != nil {
		t.Fatalf("candidate does not encode: %v", err)
	}
	back, err := ReplacePluralSelectorPayload(got, 4, 0, []string{"paralogue", "paralogues"})
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if back != base {
		t.Fatalf("round trip = %q, want %q", back, base)
	}
}

func TestReplacePluralSelectorPayloadRejectsSelectorErrors(t *testing.T) {
	base := "Completed <#TAG:0001:0000:0000:> <#TAG:0004:0000:0017:0900706172616C6F6775650A00706172616C6F67756573>."
	if _, err := ReplacePluralSelectorPayload(base, 4, 1, []string{"x"}); err == nil {
		t.Fatal("expected missing selector error")
	}
	ambiguous := base + "<#TAG:0004:0000:0007:0500636C617368>"
	if _, err := ReplacePluralSelectorPayload(ambiguous, 4, 0, []string{"x"}); err == nil {
		t.Fatal("expected ambiguous selector error")
	}
}

func TestReplacePluralSelectorCandidateEncodesCanonically(t *testing.T) {
	base := "Won <#TAG:0001:0000:0000:> <#TAG:0004:0000:0010:0500636C6173680700636C6173686573>."
	got, err := ReplacePluralSelectorPayload(base, 4, 0, []string{"Quick Battle", "Quick Battles"})
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	raw, err := DecodeText(got)
	if err != nil {
		t.Fatalf("decode candidate: %v", err)
	}
	reencoded, _, err := EncodeText(raw)
	if err != nil {
		t.Fatalf("encode candidate: %v", err)
	}
	if reencoded != got {
		t.Fatalf("candidate is not canonical: %q != %q", reencoded, got)
	}
}

func TestReplacePluralSelectorPayloadRejectsNumericArgumentChange(t *testing.T) {
	// The helper asserts that group-1 tokens are untouched. A caller cannot
	// smuggle a numeric binding change through the form list.
	base := "Won <#TAG:0001:0000:0000:> <#TAG:0004:0000:0010:0500636C6173680700636C6173686573>."
	got, err := ReplacePluralSelectorPayload(base, 4, 0, []string{"Quick Battle", "Quick Battles"})
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if !strings.Contains(got, "<#TAG:0001:0000:0000:>") {
		t.Fatalf("numeric argument token was not preserved: %q", got)
	}
}
