package importer

import (
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"fefw/internal/msbt"
)

// Source-aware replacement safety.
//
// The native Japanese slot is the authority for dynamic parameter identity.
// official_en is a shipped translation: it sometimes drops a parameter and
// hardcodes the value, so it cannot be the sole authority. English formatting
// tags (group 0/2/3/8 and the group-4 plural selector) may legitimately differ
// from Japanese; parameter tags (group 1) must preserve the native binding set.
//
// A replacement is accepted when:
//   - every native group-1 argument index is present in the replacement and no
//     other group-1 index is introduced (repetition is allowed, because English
//     may name the same dynamic value twice);
//   - every group-4 plural selector names a native argument index and carries a
//     structurally valid form list;
//   - every other control token stays inside the source-authorized envelope
//     [min(official,native) .. max(official,native)]; group-4 selectors use
//     [official .. max(official,native)] so an existing English selector cannot
//     be dropped silently.
//
// A validated exception may authorize a known, hash-pinned deviation. The
// production registry is empty: the four approved corrections are proven
// by the general rule, not by per-record whitelisting.

// replacementSafetyException authorizes one exact record identity and source
// pair. Both source hashes must match before the exception can apply.
type replacementSafetyException struct {
	RecordID               string
	JPSourceSHA256         string
	OfficialENSourceSHA256 string
	Reason                 string
}

// replacementSafetyExceptions is deliberately empty. It exists so that any
// future exception is explicit, hash-pinned and reviewable.
var replacementSafetyExceptions []replacementSafetyException

// replacementSafetyReport is the machine-readable result of one evaluation.
type replacementSafetyReport struct {
	RecordID                  string   `json:"record_id"`
	JPSourceSHA256            string   `json:"jp_source_sha256"`
	OfficialENSourceSHA256    string   `json:"official_en_source_sha256"`
	NativeArgumentIndexes     []uint16 `json:"native_argument_indexes"`
	EffectiveArgumentIndexes  []uint16 `json:"effective_argument_indexes"`
	NativeArgumentSequence    []uint16 `json:"native_argument_sequence"`
	OfficialArgumentSequence  []uint16 `json:"official_argument_sequence"`
	EffectiveArgumentSequence []uint16 `json:"effective_argument_sequence"`
	SelectorIndexes           []uint16 `json:"selector_indexes"`
	StructuralDeltas          []string `json:"structural_deltas,omitempty"`
	Exception                 string   `json:"exception,omitempty"`
	Authorized                bool     `json:"authorized"`
	Reason                    string   `json:"reason"`
}

type controlBinding struct {
	kind    string
	raw     string
	key     string
	group   uint16
	index   uint16
	length  uint16
	payload []byte
}

// checkReplacementSafety is the production entry point used by the composer.
func checkReplacementSafety(rec Record, effective, official string) error {
	_, err := evaluateReplacementSafety(rec, effective, official, replacementSafetyExceptions)
	return err
}

// evaluateReplacementSafety performs the source-aware check and returns the
// exact evidence used for the decision.
func evaluateReplacementSafety(rec Record, effective, official string, exceptions []replacementSafetyException) (replacementSafetyReport, error) {
	rep := replacementSafetyReport{RecordID: rec.RecordID}
	if rec.RecordID == "" {
		return rep, fmt.Errorf("replacement safety: record_id is empty")
	}
	if rec.Source.JPSourceSHA256 == nil || *rec.Source.JPSourceSHA256 == "" {
		return rep, fmt.Errorf("replacement safety: native JP source hash is missing for %s", rec.RecordID)
	}
	if rec.Source.OfficialENSourceSHA256 == nil || *rec.Source.OfficialENSourceSHA256 == "" {
		return rep, fmt.Errorf("replacement safety: official_en source hash is missing for %s", rec.RecordID)
	}
	rep.JPSourceSHA256 = *rec.Source.JPSourceSHA256
	rep.OfficialENSourceSHA256 = *rec.Source.OfficialENSourceSHA256
	if rec.Text.JP == nil {
		return rep, fmt.Errorf("replacement safety: native JP text is missing for %s", rec.RecordID)
	}

	eff, err := scanControlBindings(effective)
	if err != nil {
		return rep, fmt.Errorf("effective text: %w", err)
	}
	off, err := scanControlBindings(official)
	if err != nil {
		return rep, fmt.Errorf("official_en text: %w", err)
	}
	jp, err := scanControlBindings(*rec.Text.JP)
	if err != nil {
		return rep, fmt.Errorf("native JP text: %w", err)
	}

	rep.NativeArgumentSequence = argumentSequence(jp)
	rep.OfficialArgumentSequence = argumentSequence(off)
	rep.EffectiveArgumentSequence = argumentSequence(eff)
	rep.NativeArgumentIndexes = distinctArgumentIndexes(jp)
	rep.EffectiveArgumentIndexes = distinctArgumentIndexes(eff)
	rep.SelectorIndexes = selectorIndexes(eff)

	authorizeException := func(reason string) (replacementSafetyReport, error) {
		if reason, ok := matchingException(exceptions, rec); ok {
			rep.Authorized = true
			rep.Exception = reason
			rep.Reason = "validated exception: " + reason
			return rep, nil
		}
		rep.Authorized = false
		rep.Reason = reason
		return rep, fmt.Errorf("%s (jp_sha256=%s): %s", rec.RecordID, rep.JPSourceSHA256, reason)
	}

	if err := compareArgumentBindings(rep.NativeArgumentIndexes, rep.EffectiveArgumentIndexes); err != nil {
		return authorizeException(err.Error())
	}
	if err := compareSelectorBindings(eff, rep.NativeArgumentIndexes); err != nil {
		return authorizeException(err.Error())
	}
	deltas, err := compareStructuralEnvelope(eff, off, jp)
	rep.StructuralDeltas = deltas
	if err != nil {
		return authorizeException(err.Error())
	}

	rep.Authorized = true
	rep.Reason = "source-authorized replacement"
	return rep, nil
}

func compareArgumentBindings(native, effective []uint16) error {
	if equalUint16Slices(native, effective) {
		return nil
	}
	missing := differenceUint16(native, effective)
	unexpected := differenceUint16(effective, native)
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, fmt.Sprintf("missing native argument index(es) %v", missing))
	}
	if len(unexpected) > 0 {
		parts = append(parts, fmt.Sprintf("introduced argument index(es) %v", unexpected))
	}
	return fmt.Errorf("parameter identity changed: native=%v candidate=%v (%s)",
		native, effective, strings.Join(parts, "; "))
}

func compareSelectorBindings(eff []controlBinding, native []uint16) error {
	nativeSet := map[uint16]bool{}
	for _, idx := range native {
		nativeSet[idx] = true
	}
	for _, b := range eff {
		if b.group != 4 {
			continue
		}
		if !nativeSet[b.index] {
			return fmt.Errorf("plural selector index %d has no native argument binding (native=%v)", b.index, native)
		}
	}
	return nil
}

func compareStructuralEnvelope(eff, off, jp []controlBinding) ([]string, error) {
	effCounts := structuralCounts(eff)
	offCounts := structuralCounts(off)
	jpCounts := structuralCounts(jp)
	keys := map[string]bool{}
	for k := range effCounts {
		keys[k] = true
	}
	for k := range offCounts {
		keys[k] = true
	}
	for k := range jpCounts {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)

	var deltas []string
	for _, key := range sorted {
		e, o, j := effCounts[key], offCounts[key], jpCounts[key]
		min, max := o, o
		selector := strings.HasPrefix(key, "TAG:0004:")
		if selector {
			if j > max {
				max = j
			}
		} else {
			min, max = o, j
			if min > max {
				min, max = max, min
			}
		}
		if e < min || e > max {
			return deltas, fmt.Errorf("structural token %q outside the source-authorized envelope: official=%d native=%d candidate=%d allowed=[%d..%d]",
				key, o, j, e, min, max)
		}
		if e != o || j != o {
			deltas = append(deltas, fmt.Sprintf("%s official=%d native=%d candidate=%d allowed=[%d..%d]", key, o, j, e, min, max))
		}
	}
	return deltas, nil
}

func scanControlBindings(encoded string) ([]controlBinding, error) {
	raw, err := msbt.DecodeText(encoded)
	if err != nil {
		return nil, fmt.Errorf("token decode: %w", err)
	}
	if err := msbt.ValidateTextBytes(raw); err != nil {
		return nil, fmt.Errorf("text bytes: %w", err)
	}
	var out []controlBinding
	for i := 0; i < len(encoded); {
		j := strings.Index(encoded[i:], "<#")
		if j < 0 {
			break
		}
		start := i + j
		end := strings.IndexByte(encoded[start:], '>')
		if end < 0 {
			return nil, fmt.Errorf("unterminated token at byte %d", start)
		}
		end += start
		body := encoded[start+2 : end]
		b, err := parseControlBinding(body)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
		i = end + 1
	}
	return out, nil
}

func parseControlBinding(body string) (controlBinding, error) {
	switch {
	case strings.HasPrefix(body, "TAG:"):
		parts := strings.Split(body[4:], ":")
		if len(parts) != 4 {
			return controlBinding{}, fmt.Errorf("TAG needs 4 fields: %q", body)
		}
		group, err := parseBindingHex16(parts[0], "group")
		if err != nil {
			return controlBinding{}, err
		}
		index, err := parseBindingHex16(parts[1], "index")
		if err != nil {
			return controlBinding{}, err
		}
		length, err := parseBindingHex16(parts[2], "length")
		if err != nil {
			return controlBinding{}, err
		}
		payload, err := hex.DecodeString(parts[3])
		if err != nil {
			return controlBinding{}, fmt.Errorf("TAG payload: %w", err)
		}
		if len(payload) != int(length) {
			return controlBinding{}, fmt.Errorf("TAG declares %d payload bytes, has %d", length, len(payload))
		}
		b := controlBinding{
			kind:    "TAG",
			raw:     body,
			group:   group,
			index:   index,
			length:  length,
			payload: payload,
		}
		if group == 1 {
			if length != 0 || len(payload) != 0 {
				return controlBinding{}, fmt.Errorf("group-1 argument tag %q must not carry a payload", body)
			}
			b.key = fmt.Sprintf("TAG:%04X:%04X", group, index)
			return b, nil
		}
		if group == 4 {
			if _, err := msbt.DecodePluralSelectorPayload(payload); err != nil {
				return controlBinding{}, fmt.Errorf("group-4 selector %q: %w", body, err)
			}
			// Payload text is editable; identity is group+index.
			b.key = fmt.Sprintf("TAG:%04X:%04X", group, index)
			return b, nil
		}
		b.key = fmt.Sprintf("TAG:%04X:%04X:%04X:%s", group, index, length, strings.ToUpper(hex.EncodeToString(payload)))
		return b, nil
	case strings.HasPrefix(body, "TAGEND:"):
		parts := strings.Split(body[7:], ":")
		if len(parts) != 2 {
			return controlBinding{}, fmt.Errorf("TAGEND needs 2 fields: %q", body)
		}
		group, err := parseBindingHex16(parts[0], "group")
		if err != nil {
			return controlBinding{}, err
		}
		index, err := parseBindingHex16(parts[1], "index")
		if err != nil {
			return controlBinding{}, err
		}
		return controlBinding{
			kind:  "TAGEND",
			raw:   body,
			key:   fmt.Sprintf("TAGEND:%04X:%04X", group, index),
			group: group,
			index: index,
		}, nil
	case strings.HasPrefix(body, "CTRL:"):
		v, err := parseBindingHexByte(body[5:], "CTRL")
		if err != nil {
			return controlBinding{}, err
		}
		return controlBinding{kind: "CTRL", raw: body, key: fmt.Sprintf("CTRL:%02X", v)}, nil
	case strings.HasPrefix(body, "LIT:"):
		v, err := parseBindingHexByte(body[4:], "LIT")
		if err != nil {
			return controlBinding{}, err
		}
		return controlBinding{kind: "LIT", raw: body, key: fmt.Sprintf("LIT:%02X", v)}, nil
	default:
		return controlBinding{}, fmt.Errorf("unknown token %q", body)
	}
}

func parseBindingHex16(s, field string) (uint16, error) {
	if len(s) != 4 {
		return 0, fmt.Errorf("%s wants 4 hex digits, got %q", field, s)
	}
	var v uint16
	if _, err := fmt.Sscanf(s, "%04X", &v); err != nil {
		return 0, fmt.Errorf("%s %q: %w", field, s, err)
	}
	return v, nil
}

func parseBindingHexByte(s, field string) (byte, error) {
	if len(s) != 2 {
		return 0, fmt.Errorf("%s wants 2 hex digits, got %q", field, s)
	}
	var v byte
	if _, err := fmt.Sscanf(s, "%02X", &v); err != nil {
		return 0, fmt.Errorf("%s %q: %w", field, s, err)
	}
	return v, nil
}

func argumentSequence(bindings []controlBinding) []uint16 {
	out := []uint16{}
	for _, b := range bindings {
		if b.group == 1 {
			out = append(out, b.index)
		}
	}
	return out
}

func distinctArgumentIndexes(bindings []controlBinding) []uint16 {
	seen := map[uint16]bool{}
	out := []uint16{}
	for _, b := range bindings {
		if b.group == 1 && !seen[b.index] {
			seen[b.index] = true
			out = append(out, b.index)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func selectorIndexes(bindings []controlBinding) []uint16 {
	out := []uint16{}
	for _, b := range bindings {
		if b.group == 4 {
			out = append(out, b.index)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func structuralCounts(bindings []controlBinding) map[string]int {
	out := map[string]int{}
	for _, b := range bindings {
		if b.group == 1 {
			continue
		}
		out[b.key]++
	}
	return out
}

func matchingException(exceptions []replacementSafetyException, rec Record) (string, bool) {
	jp := ""
	if rec.Source.JPSourceSHA256 != nil {
		jp = *rec.Source.JPSourceSHA256
	}
	off := ""
	if rec.Source.OfficialENSourceSHA256 != nil {
		off = *rec.Source.OfficialENSourceSHA256
	}
	for _, ex := range exceptions {
		if ex.RecordID == rec.RecordID && ex.JPSourceSHA256 == jp && ex.OfficialENSourceSHA256 == off && ex.Reason != "" {
			return ex.Reason, true
		}
	}
	return "", false
}

func equalUint16Slices(a, b []uint16) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func differenceUint16(a, b []uint16) []uint16 {
	inB := map[uint16]bool{}
	for _, v := range b {
		inB[v] = true
	}
	out := []uint16{}
	for _, v := range a {
		if !inB[v] {
			out = append(out, v)
		}
	}
	return out
}

// controlTokens returns the raw token bodies in order. It is retained for
// callers that only need the token text view.
func controlTokens(encoded string) ([]string, error) {
	bindings, err := scanControlBindings(encoded)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, b.raw)
	}
	return out, nil
}
