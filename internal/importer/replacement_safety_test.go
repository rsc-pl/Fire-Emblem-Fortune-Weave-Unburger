package importer

import (
	"strings"
	"testing"
)

func safetyTestRecord(id, jp, official string) Record {
	jpSHA := "jp-source-sha"
	enSHA := "official-source-sha"
	return Record{
		RecordID: id,
		Source: Source{
			Bank:                   "Test",
			JPSourceSHA256:         &jpSHA,
			OfficialENSourceSHA256: &enSHA,
		},
		Text: Text{
			JP:         strp(jp),
			OfficialEN: strp(official),
		},
	}
}

func TestReplacementSafetyAcceptsNativeArgumentSet(t *testing.T) {
	jp := "A<#TAG:0001:0000:0000:>B<#TAG:0001:0001:0000:>"
	official := "A<#TAG:0001:0000:0000:>B<#TAG:0001:0001:0000:>"
	// Reordered and repeated index 1: the distinct set is still {0,1}.
	effective := "B<#TAG:0001:0001:0000:>A<#TAG:0001:0000:0000:>B<#TAG:0001:0001:0000:>"
	if err := checkReplacementSafety(safetyTestRecord("t", jp, official), effective, official); err != nil {
		t.Fatalf("expected authorization: %v", err)
	}
}

func TestReplacementSafetyRejectsMissingNativeArgument(t *testing.T) {
	jp := "A<#TAG:0001:0000:0000:>B<#TAG:0001:0001:0000:>"
	official := "A<#TAG:0001:0000:0000:>B<#TAG:0001:0001:0000:>"
	effective := "A<#TAG:0001:0000:0000:>B"
	err := checkReplacementSafety(safetyTestRecord("t", jp, official), effective, official)
	if err == nil || !strings.Contains(err.Error(), "missing native argument") {
		t.Fatalf("expected a missing-argument rejection, got %v", err)
	}
}

func TestReplacementSafetyRejectsIntroducedArgument(t *testing.T) {
	jp := "A<#TAG:0001:0000:0000:>"
	official := "A<#TAG:0001:0000:0000:>"
	effective := "A<#TAG:0001:0000:0000:>B<#TAG:0001:0002:0000:>"
	err := checkReplacementSafety(safetyTestRecord("t", jp, official), effective, official)
	if err == nil || !strings.Contains(err.Error(), "introduced argument") {
		t.Fatalf("expected an introduced-argument rejection, got %v", err)
	}
}

func TestReplacementSafetyNativeBeatsOfficialHardcode(t *testing.T) {
	// official_en hardcodes the second value and drops its binding, as shipped
	// translations sometimes do. The native JP slot keeps both bindings.
	jp := "A<#TAG:0001:0000:0000:>B<#TAG:0001:0001:0000:>"
	official := "A<#TAG:0001:0000:0000:>B 1"
	effective := "A<#TAG:0001:0000:0000:>B<#TAG:0001:0001:0000:>"
	if err := checkReplacementSafety(safetyTestRecord("t", jp, official), effective, official); err != nil {
		t.Fatalf("native bindings must authorize the replacement: %v", err)
	}
}

func TestReplacementSafetySelectorBinding(t *testing.T) {
	jp := "<#TAG:0001:0000:0000:> items"
	official := "<#TAG:0001:0000:0000:> <#TAG:0004:0000:000D:04006974656D05006974656D73>"
	good := "<#TAG:0001:0000:0000:> <#TAG:0004:0000:0010:0500656E7472790700656E7472696573>"
	if err := checkReplacementSafety(safetyTestRecord("t", jp, official), good, official); err != nil {
		t.Fatalf("valid selector replacement: %v", err)
	}
	// Selector index 1 has no native argument binding.
	badIndex := "<#TAG:0001:0000:0000:> <#TAG:0004:0001:000D:04006974656D05006974656D73>"
	err := checkReplacementSafety(safetyTestRecord("t", jp, official), badIndex, official)
	if err == nil || !strings.Contains(err.Error(), "plural selector index") {
		t.Fatalf("expected an unbound-selector rejection, got %v", err)
	}
	// Malformed payload is rejected even with a bound index.
	badPayload := "<#TAG:0001:0000:0000:> <#TAG:0004:0000:0005:0000010073>"
	err = checkReplacementSafety(safetyTestRecord("t", jp, official), badPayload, official)
	if err == nil || !strings.Contains(err.Error(), "group-4 selector") {
		t.Fatalf("expected a malformed-selector rejection, got %v", err)
	}
	// A shipped selector may not be dropped silently.
	dropped := "<#TAG:0001:0000:0000:> items"
	err = checkReplacementSafety(safetyTestRecord("t", jp, official), dropped, official)
	if err == nil || !strings.Contains(err.Error(), "outside the source-authorized envelope") {
		t.Fatalf("expected a selector-drop rejection, got %v", err)
	}
}

func TestReplacementSafetyStructuralEnvelope(t *testing.T) {
	official := "A<#TAG:0001:0000:0000:>B<#TAG:0000:0003:0002:0500>"
	jp := "A<#TAG:0001:0000:0000:>B"
	// Dropping an official-only formatting token that native does not have is
	// source-authorized.
	if err := checkReplacementSafety(safetyTestRecord("t", jp, official), jp, official); err != nil {
		t.Fatalf("dropping an official-only token must be authorized: %v", err)
	}
	// Introducing a token present in neither source is not.
	added := jp + "<#TAG:0000:0009:0000:>"
	err := checkReplacementSafety(safetyTestRecord("t", jp, official), added, official)
	if err == nil || !strings.Contains(err.Error(), "outside the source-authorized envelope") {
		t.Fatalf("expected an unauthorized-addition rejection, got %v", err)
	}
}

func TestReplacementSafetyRejectsMalformedControl(t *testing.T) {
	jp := "A<#TAG:0001:0000:0000:>"
	official := "A<#TAG:0001:0000:0000:>"
	err := checkReplacementSafety(safetyTestRecord("t", jp, official), "A<#CTRL:ZZ>", official)
	if err == nil {
		t.Fatal("expected malformed CTRL rejection")
	}
}

func TestReplacementSafetyExceptionIsHashPinned(t *testing.T) {
	jp := "A<#TAG:0001:0000:0000:>B<#TAG:0001:0001:0000:>"
	official := "A<#TAG:0001:0000:0000:>B"
	effective := "A<#TAG:0001:0000:0000:>B"
	rec := safetyTestRecord("pinned", jp, official)
	exceptions := []replacementSafetyException{{
		RecordID:               "pinned",
		JPSourceSHA256:         *rec.Source.JPSourceSHA256,
		OfficialENSourceSHA256: *rec.Source.OfficialENSourceSHA256,
		Reason:                 "reviewed exception",
	}}
	rep, err := evaluateReplacementSafety(rec, effective, official, exceptions)
	if err != nil {
		t.Fatalf("matching exception must authorize: %v", err)
	}
	if !rep.Authorized || rep.Exception != "reviewed exception" {
		t.Fatalf("exception evidence not recorded: %+v", rep)
	}
	if err := checkReplacementSafety(rec, effective, official); err == nil {
		t.Fatal("the production registry is empty, so the general rule must reject")
	}
	exceptions[0].JPSourceSHA256 = "different"
	if _, err := evaluateReplacementSafety(rec, effective, official, exceptions); err == nil {
		t.Fatal("a stale source hash must not authorize the exception")
	}
}

func TestReplacementSafetyRequiresSourceHashes(t *testing.T) {
	rec := safetyTestRecord("t", "A", "A")
	rec.Source.JPSourceSHA256 = nil
	if err := checkReplacementSafety(rec, "A", "A"); err == nil {
		t.Fatal("missing native hash must fail closed")
	}
}
