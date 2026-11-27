package importer

import (
	"fmt"
	"sort"
	"strings"
)

// Library-guide shard directories
//
// The library-guide grouping rule keys a shard directory by the first four
// underscore-separated tokens of the source label. The shipped game banks
// contain label families that differ only by the letter case of that key, for
// example:
//
//	MID_LGV_Divination_Result_m01        (197 records, divination outcomes)
//	MID_LGV_Divination_result_Reaction_m04 (32 records, customer reactions)
//
// A directory name derived literally from the key therefore differs only by
// case. Such a pair cannot be represented on a case-insensitive filesystem, is
// folded by Git when core.ignorecase is set, and silently loses a shard on a
// fresh checkout. The mapping below is applied to the *directory only*: labels,
// record ids, source indexes, texts, statuses, ordering and bank identity are
// untouched, so this is a physical-layout disambiguation and not an editorial
// rename.
//
// The mapping is a fixed table so a future import is deterministic and does not
// depend on filesystem behaviour, map iteration order or the order in which
// banks are processed. Keys are matched exactly (case-sensitive) and describe
// the original game labels.
var libraryGuideDirRenames = map[string]string{
	// Lower-case "result" family (reaction / customer / main-character
	// reactions). Renamed to a case-neutral directory; the capital-"Result"
	// family below keeps its original directory name.
	"MID_LGV_Divination_result": "MID_LGV_Divination_Reactions",
}

// LibraryGuideDirName returns the shard directory name for one library-guide
// group key. The result is case-insensitively distinct from every other key
// that the same rule can produce for a bank; CheckShardPathCaseCollisions
// enforces that invariant at build time.
func LibraryGuideDirName(groupKey string) string {
	name := groupKey
	if renamed, ok := libraryGuideDirRenames[groupKey]; ok {
		name = renamed
	}
	if safe := safeName(name); safe != "" && safe != "_" {
		return safe
	}
	// Degenerate keys (empty or separator-only labels) fall back to a stable
	// token so a shard is never emitted under an empty directory name.
	return "other"
}

// libraryGuideGroupKey reproduces the rule-7a grouping key for one label: the
// first four underscore tokens, or the first two when the label is shorter.
func libraryGuideGroupKey(label string) string {
	parts := strings.Split(label, "_")
	switch {
	case len(parts) >= 4:
		return strings.Join(parts[:4], "_")
	case len(parts) >= 2:
		return strings.Join(parts[:2], "_")
	}
	return "other"
}

// CheckShardPathCaseCollisions reports shard paths that differ only by letter
// case. Two such paths cannot both exist on a case-insensitive filesystem and
// are folded by Git when core.ignorecase is set, so a build that would produce
// them fails closed instead of emitting a corpus that silently loses a shard
// on a fresh checkout. It returns the colliding groups sorted by their folded
// form; an empty result means every path is case-insensitively unique.
func CheckShardPathCaseCollisions(paths []string) [][]string {
	groups := map[string][]string{}
	for _, p := range paths {
		folded := strings.ToLower(p)
		groups[folded] = append(groups[folded], p)
	}
	var out [][]string
	for _, group := range groups {
		if len(group) < 2 {
			continue
		}
		sorted := append([]string(nil), group...)
		sort.Strings(sorted)
		out = append(out, sorted)
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// checkShardPathCollisions fails a build that would emit case-colliding shard
// paths. Every build path goes through it so the invariant is enforced by the
// builder rather than by filesystem behaviour or a later consumer.
func checkShardPathCollisions(shards map[string][]byte) error {
	paths := make([]string, 0, len(shards))
	for p := range shards {
		paths = append(paths, p)
	}
	for _, group := range CheckShardPathCaseCollisions(paths) {
		return fmt.Errorf("case-colliding shard paths: %s (a case-insensitive checkout cannot hold both)", strings.Join(group, " <> "))
	}
	return nil
}
