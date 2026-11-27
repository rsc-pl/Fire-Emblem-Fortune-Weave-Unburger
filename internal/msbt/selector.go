package msbt

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Plural selector tags (LMS group 4) carry an ordered list of natural-language
// forms. The runtime selects one form from the list using the numeric argument
// named by the tag index. The payload is a sequence of little-endian uint16
// byte lengths followed by the UTF-8 form bytes:
//
//	<u16 len><form bytes><u16 len><form bytes>...
//
// This file implements the canonical token form used in the public corpus:
//
//	<#TAG:0004:<index>:<payload byte length>:<payload hex>>
//
// It deliberately does not change the selected argument: only the form list is
// rewritten, so the numeric binding stays intact.

// EncodePluralSelectorToken serializes one group-4 selector token from a form
// list. Forms must be non-empty valid UTF-8 strings of at most 65535 bytes.
func EncodePluralSelectorToken(group, index uint16, forms []string) (string, error) {
	payload, err := encodePluralSelectorPayload(forms)
	if err != nil {
		return "", err
	}
	return formatTagToken(group, index, payload), nil
}

// DecodePluralSelectorPayload parses a group-4 selector payload into its form
// list. The payload must be consumed exactly; trailing or truncated bytes are
// rejected.
func DecodePluralSelectorPayload(payload []byte) ([]string, error) {
	var forms []string
	for off := 0; off < len(payload); {
		if off+2 > len(payload) {
			return nil, fmt.Errorf("selector payload truncated at byte %d: missing form length", off)
		}
		n := int(binary.LittleEndian.Uint16(payload[off : off+2]))
		off += 2
		if n == 0 {
			return nil, fmt.Errorf("selector payload contains an empty form at byte %d", off-2)
		}
		if off+n > len(payload) {
			return nil, fmt.Errorf("selector payload declares %d bytes at offset %d but only %d remain", n, off, len(payload)-off)
		}
		form := payload[off : off+n]
		if !utf8.Valid(form) {
			return nil, fmt.Errorf("selector payload form at byte %d is not valid UTF-8", off)
		}
		forms = append(forms, string(form))
		off += n
	}
	if len(forms) == 0 {
		return nil, fmt.Errorf("selector payload has no forms")
	}
	return forms, nil
}

// ReplacePluralSelectorPayload replaces exactly one group-4 selector token's
// form list while preserving the tag group, tag index, surrounding text and
// every other control token. The numeric argument tokens are asserted to be
// unchanged.
func ReplacePluralSelectorPayload(encoded string, group, index uint16, forms []string) (string, error) {
	if _, err := DecodeText(encoded); err != nil {
		return "", fmt.Errorf("selector source: %w", err)
	}
	token, err := EncodePluralSelectorToken(group, index, forms)
	if err != nil {
		return "", err
	}
	spans, err := scanTagSpans(encoded)
	if err != nil {
		return "", err
	}
	matches := 0
	start, end := -1, -1
	for _, sp := range spans {
		if sp.group == group && sp.index == index {
			matches++
			start, end = sp.start, sp.end
		}
	}
	if matches == 0 {
		return "", fmt.Errorf("selector token TAG:%04X:%04X not found", group, index)
	}
	if matches > 1 {
		return "", fmt.Errorf("selector token TAG:%04X:%04X is ambiguous (%d matches)", group, index, matches)
	}
	beforeArgs := argumentTokenBodies(encoded)
	replaced := encoded[:start] + token + encoded[end:]
	if _, err := DecodeText(replaced); err != nil {
		return "", fmt.Errorf("selector replacement: %w", err)
	}
	afterArgs := argumentTokenBodies(replaced)
	if strings.Join(beforeArgs, "\x00") != strings.Join(afterArgs, "\x00") {
		return "", fmt.Errorf("selector replacement changed the numeric argument tokens")
	}
	return replaced, nil
}

func encodePluralSelectorPayload(forms []string) ([]byte, error) {
	if len(forms) == 0 {
		return nil, fmt.Errorf("selector needs at least one form")
	}
	var payload []byte
	for i, form := range forms {
		if form == "" {
			return nil, fmt.Errorf("selector form %d is empty", i)
		}
		if !utf8.ValidString(form) {
			return nil, fmt.Errorf("selector form %d is not valid UTF-8", i)
		}
		if len(form) > 0xFFFF {
			return nil, fmt.Errorf("selector form %d is %d bytes, maximum is 65535", i, len(form))
		}
		var n [2]byte
		binary.LittleEndian.PutUint16(n[:], uint16(len(form)))
		payload = append(payload, n[:]...)
		payload = append(payload, form...)
	}
	return payload, nil
}

func formatTagToken(group, index uint16, payload []byte) string {
	return fmt.Sprintf("<#TAG:%04X:%04X:%04X:%s>", group, index, len(payload), strings.ToUpper(hex.EncodeToString(payload)))
}

type tagSpan struct {
	start, end int
	group      uint16
	index      uint16
	length     uint16
	payload    []byte
}

func scanTagSpans(s string) ([]tagSpan, error) {
	var out []tagSpan
	for i := 0; i < len(s); {
		j := strings.Index(s[i:], "<#TAG:")
		if j < 0 {
			break
		}
		start := i + j
		closeRel := strings.IndexByte(s[start:], '>')
		if closeRel < 0 {
			return nil, fmt.Errorf("unterminated TAG token at byte %d", start)
		}
		end := start + closeRel + 1
		body := s[start+6 : end-1]
		parts := strings.Split(body, ":")
		if len(parts) != 4 {
			return nil, fmt.Errorf("TAG token needs 4 fields at byte %d", start)
		}
		group, err := parseTagHex16(parts[0], "group")
		if err != nil {
			return nil, err
		}
		index, err := parseTagHex16(parts[1], "index")
		if err != nil {
			return nil, err
		}
		n, err := parseTagHex16(parts[2], "length")
		if err != nil {
			return nil, err
		}
		payload, err := hex.DecodeString(parts[3])
		if err != nil {
			return nil, fmt.Errorf("TAG payload hex: %w", err)
		}
		if len(payload) != int(n) {
			return nil, fmt.Errorf("TAG declares %d payload bytes, has %d", n, len(payload))
		}
		out = append(out, tagSpan{start: start, end: end, group: group, index: index, length: n, payload: payload})
		i = end
	}
	return out, nil
}

func parseTagHex16(s, field string) (uint16, error) {
	if len(s) != 4 {
		return 0, fmt.Errorf("TAG %s wants 4 hex digits, got %q", field, s)
	}
	v, err := strconv.ParseUint(s, 16, 16)
	if err != nil {
		return 0, fmt.Errorf("TAG %s %q: %w", field, s, err)
	}
	return uint16(v), nil
}

func argumentTokenBodies(s string) []string {
	spans, err := scanTagSpans(s)
	if err != nil {
		return nil
	}
	var out []string
	for _, sp := range spans {
		if sp.group == 1 {
			out = append(out, fmt.Sprintf("TAG:%04X:%04X:%04X:%s", sp.group, sp.index, sp.length, strings.ToUpper(hex.EncodeToString(sp.payload))))
		}
	}
	return out
}
