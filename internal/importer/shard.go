package importer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

// Manifest is the universal release-builder-compatible translations manifest.
//
// Extra preserves top-level release metadata that this importer does not
// model, so a manifest recomputation never silently drops an unknown field.
type Manifest struct {
	SchemaVersion int                        `json:"schema_version"`
	Counts        ManifestCounts             `json:"counts"`
	Files         []ManifestFile             `json:"files"`
	Extra         map[string]json.RawMessage `json:"-"`
}

var manifestKnownKeys = map[string]bool{
	"schema_version": true, "counts": true, "files": true,
}

// UnmarshalJSON keeps unknown top-level manifest metadata in Extra.
func (m *Manifest) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	type plain Manifest
	var p plain
	if v, ok := raw["schema_version"]; ok {
		if err := json.Unmarshal(v, &p.SchemaVersion); err != nil {
			return err
		}
	}
	if v, ok := raw["counts"]; ok {
		if err := json.Unmarshal(v, &p.Counts); err != nil {
			return err
		}
	}
	if v, ok := raw["files"]; ok {
		if err := json.Unmarshal(v, &p.Files); err != nil {
			return err
		}
	}
	for k, v := range raw {
		if manifestKnownKeys[k] {
			continue
		}
		if p.Extra == nil {
			p.Extra = map[string]json.RawMessage{}
		}
		p.Extra[k] = append(json.RawMessage(nil), v...)
	}
	*m = Manifest(p)
	return nil
}

// MarshalJSON writes the known top-level fields in their published order and
// appends preserved unknown metadata in sorted key order.
func (m Manifest) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	writeJSONField := func(name string, v any, first bool) error {
		if !first {
			buf.WriteByte(',')
		}
		k, err := json.Marshal(name)
		if err != nil {
			return err
		}
		buf.Write(k)
		buf.WriteByte(':')
		val, err := json.Marshal(v)
		if err != nil {
			return err
		}
		buf.Write(val)
		return nil
	}
	if err := writeJSONField("schema_version", m.SchemaVersion, true); err != nil {
		return nil, err
	}
	if err := writeJSONField("counts", m.Counts, false); err != nil {
		return nil, err
	}
	if err := writeJSONField("files", m.Files, false); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(m.Extra))
	for k := range m.Extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		buf.WriteByte(',')
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(m.Extra[k])
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// ManifestCounts mirrors the counts object produced by the release builder.
type ManifestCounts struct {
	Files             int            `json:"files"`
	Records           int            `json:"records"`
	JP                int            `json:"jp"`
	OfficialEN        int            `json:"official_en"`
	RealEN            int            `json:"real_en"`
	MissingJP         int            `json:"missing_jp"`
	MissingOfficialEN int            `json:"missing_official_en"`
	ByType            map[string]int `json:"by_type"`
	ByReviewStatus    map[string]int `json:"by_review_status"`
}

// ManifestFile is one shard entry.
//
// AcceptedPrevious and Extra are release-tooling metadata carried by the
// published manifest. They are not derived from shard bytes, so a manifest
// recomputation must copy them from the previous manifest instead of dropping
// them. Extra preserves any field this importer does not yet model.
type ManifestFile struct {
	Path             string                     `json:"path"`
	SHA256           string                     `json:"sha256"`
	Records          int                        `json:"records"`
	Type             string                     `json:"type"`
	AcceptedPrevious []string                   `json:"accepted_previous,omitempty"`
	Extra            map[string]json.RawMessage `json:"-"`
}

var manifestFileKnownKeys = map[string]bool{
	"path": true, "sha256": true, "records": true, "type": true,
	"accepted_previous": true,
}

// UnmarshalJSON keeps unknown per-file manifest metadata in Extra so a later
// recomputation can write it back unchanged.
func (f *ManifestFile) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	type plain ManifestFile
	var p plain
	if v, ok := raw["path"]; ok {
		if err := json.Unmarshal(v, &p.Path); err != nil {
			return err
		}
	}
	if v, ok := raw["sha256"]; ok {
		if err := json.Unmarshal(v, &p.SHA256); err != nil {
			return err
		}
	}
	if v, ok := raw["records"]; ok {
		if err := json.Unmarshal(v, &p.Records); err != nil {
			return err
		}
	}
	if v, ok := raw["type"]; ok {
		if err := json.Unmarshal(v, &p.Type); err != nil {
			return err
		}
	}
	if v, ok := raw["accepted_previous"]; ok {
		if err := json.Unmarshal(v, &p.AcceptedPrevious); err != nil {
			return err
		}
	}
	for k, v := range raw {
		if manifestFileKnownKeys[k] {
			continue
		}
		if p.Extra == nil {
			p.Extra = map[string]json.RawMessage{}
		}
		p.Extra[k] = append(json.RawMessage(nil), v...)
	}
	*f = ManifestFile(p)
	return nil
}

// MarshalJSON writes the known fields in their published order and appends any
// preserved unknown metadata in sorted key order, so identical inputs produce
// identical bytes.
func (f ManifestFile) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	writeJSONField := func(name string, v any, first bool) error {
		if !first {
			buf.WriteByte(',')
		}
		k, err := json.Marshal(name)
		if err != nil {
			return err
		}
		buf.Write(k)
		buf.WriteByte(':')
		val, err := json.Marshal(v)
		if err != nil {
			return err
		}
		buf.Write(val)
		return nil
	}
	if err := writeJSONField("path", f.Path, true); err != nil {
		return nil, err
	}
	if err := writeJSONField("sha256", f.SHA256, false); err != nil {
		return nil, err
	}
	if err := writeJSONField("records", f.Records, false); err != nil {
		return nil, err
	}
	if err := writeJSONField("type", f.Type, false); err != nil {
		return nil, err
	}
	if len(f.AcceptedPrevious) > 0 {
		if err := writeJSONField("accepted_previous", f.AcceptedPrevious, false); err != nil {
			return nil, err
		}
	}
	keys := make([]string, 0, len(f.Extra))
	for k := range f.Extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		buf.WriteByte(',')
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(f.Extra[k])
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// cloneManifestMetadata returns a deep copy of the release-tooling metadata
// attached to one manifest entry.
func (f ManifestFile) cloneManifestMetadata() ManifestFile {
	out := ManifestFile{
		AcceptedPrevious: append([]string(nil), f.AcceptedPrevious...),
	}
	if f.Extra != nil {
		out.Extra = make(map[string]json.RawMessage, len(f.Extra))
		for k, v := range f.Extra {
			out.Extra[k] = append(json.RawMessage(nil), v...)
		}
	}
	return out
}

// ImportResult is the complete in-memory result of an import build.
type ImportResult struct {
	Shards          map[string][]byte
	Manifest        *Manifest
	ManifestBytes   []byte
	BankReports     []BankBuildReport
	Candidates      []SpeakerCandidate
	CandidateByBank map[string]int
	PIDOnly         []PIDObservation
	PIDOnlyByBank   map[string]int
	Totals          ImportTotals
}

// ImportTotals is the corpus-level census.
type ImportTotals struct {
	Banks                 int `json:"banks"`
	Records               int `json:"records"`
	JPRecords             int `json:"jp_records"`
	ENRecords             int `json:"en_records"`
	Aligned               int `json:"aligned"`
	JPOnly                int `json:"jp_only"`
	ENOnly                int `json:"en_only"`
	BothEmpty             int `json:"both_empty"`
	JPEmpty               int `json:"jp_empty"`
	ENEmpty               int `json:"en_empty"`
	UsageAssetReferenced  int `json:"usage_asset_referenced"`
	UsageUnverified       int `json:"usage_unverified_candidate"`
	SpeakerCandidate      int `json:"speaker_candidate_unverified"`
	SpeakerUnknown        int `json:"speaker_unknown"`
	LabelCollisions       int `json:"label_collisions"`
	LabelSetMismatchBanks int `json:"label_set_mismatch_banks"`
	BadBucketLabels       int `json:"bad_bucket_labels"`
}

// Build builds all deterministic shard bytes and the manifest without writing.
func Build(corp *Corpus) (*ImportResult, error) {
	res := &ImportResult{
		Shards:          map[string][]byte{},
		CandidateByBank: map[string]int{},
		PIDOnlyByBank:   map[string]int{},
	}
	ids := NewIDRegistry()
	var talk *TalkMsgRef
	if corp.Talk != nil {
		talk = &TalkMsgRef{Fn: corp.Talk.Lookup}
	}
	for _, bank := range corp.Banks {
		records, rep, candidates, pidOnly, err := BuildBankRecords(bank, talk, ids)
		if err != nil {
			return nil, err
		}
		shard := Shard{SchemaVersion: 1, Records: records}
		b, err := marshalDeterministic(shard)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", bank.Name, err)
		}
		res.Shards[rep.ShardPath] = b
		res.BankReports = append(res.BankReports, rep)
		res.Candidates = append(res.Candidates, candidates...)
		res.CandidateByBank[bank.Name] = len(candidates)
		res.PIDOnly = append(res.PIDOnly, pidOnly...)
		res.PIDOnlyByBank[bank.Name] = len(pidOnly)
		res.Totals.Banks++
		res.Totals.Records += rep.Records
		res.Totals.JPRecords += rep.JPRecords
		res.Totals.ENRecords += rep.ENRecords
		res.Totals.Aligned += rep.Aligned
		res.Totals.JPOnly += rep.JPOnly
		res.Totals.ENOnly += rep.ENOnly
		res.Totals.BothEmpty += rep.BothEmpty
		res.Totals.JPEmpty += rep.JPEmpty
		res.Totals.ENEmpty += rep.ENEmpty
		res.Totals.UsageAssetReferenced += rep.UsageAssetReferenced
		res.Totals.UsageUnverified += rep.UsageUnverified
		res.Totals.SpeakerCandidate += rep.SpeakerCandidate
		res.Totals.SpeakerUnknown += rep.SpeakerUnknown
		res.Totals.LabelCollisions += rep.LabelCollisionsJP + rep.LabelCollisionsEN
		res.Totals.BadBucketLabels += rep.BadBucketLabelsJP + rep.BadBucketLabelsEN
		if labelSetMismatch(bank) {
			res.Totals.LabelSetMismatchBanks++
		}
	}
	res.Manifest = buildManifest(res)
	b, err := marshalDeterministic(res.Manifest)
	if err != nil {
		return nil, err
	}
	res.ManifestBytes = b
	if err := checkShardPathCollisions(res.Shards); err != nil {
		return nil, err
	}
	return res, nil
}

func labelSetMismatch(bank Bank) bool {
	jp := map[string]bool{}
	for _, l := range bank.JP.Labels {
		jp[l] = true
	}
	en := map[string]bool{}
	for _, l := range bank.EN.Labels {
		en[l] = true
	}
	if len(jp) != len(en) {
		return true
	}
	for l := range jp {
		if !en[l] {
			return true
		}
	}
	return false
}

func buildManifest(res *ImportResult) *Manifest {
	m := &Manifest{
		SchemaVersion: 1,
		Counts: ManifestCounts{
			ByType:         map[string]int{},
			ByReviewStatus: map[string]int{},
		},
	}
	paths := make([]string, 0, len(res.Shards))
	for p := range res.Shards {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		b := res.Shards[p]
		var shard Shard
		if err := json.Unmarshal(b, &shard); err != nil {
			panic("importer: internal shard JSON error: " + err.Error())
		}
		typ := "unclassified"
		if len(shard.Records) > 0 {
			typ = shard.Records[0].Function
		}
		m.Files = append(m.Files, ManifestFile{Path: p, SHA256: shaBytes(b), Records: len(shard.Records), Type: typ})
		m.Counts.Files++
		m.Counts.Records += len(shard.Records)
		for _, r := range shard.Records {
			if r.Text.JP != nil {
				m.Counts.JP++
			}
			if r.Text.OfficialEN != nil {
				m.Counts.OfficialEN++
			}
			if r.Text.RealEN != nil {
				m.Counts.RealEN++
			}
			m.Counts.ByType[r.Function]++
			m.Counts.ByReviewStatus[r.Review.Status]++
		}
	}
	m.Counts.MissingJP = m.Counts.Records - m.Counts.JP
	m.Counts.MissingOfficialEN = m.Counts.Records - m.Counts.OfficialEN
	return m
}

// marshalDeterministic marshals with two-space indentation, no HTML escaping
// and a trailing newline. Go sorts map keys, so output is stable.
func marshalDeterministic(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
