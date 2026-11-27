package importer

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ModVersionFileName is the single authoritative version source at the project
// root. It is read at build time and is never written by the builder, the
// installer or the archive publisher. A bare file named "version" is not read:
// a second, competing version source would make the build ambiguous, so its
// presence is rejected by LoadModVersion instead of being silently ignored.
const ModVersionFileName = "version.txt"

// bareVersionFileName is the extension-less spelling that must never become a
// second version source. It is only used to detect that ambiguity.
const bareVersionFileName = "version"

// UNBURGER title branding. The patch may only emit one of two exact values for
// the authenticated title record: the compatibility literal or the versioned
// template. Resolution is scoped to the exact record id and never rewrites any
// other record.
const (
	UnburgerTitleRecordID = "fefw:switch2:vUNKNOWN:msbt-v3:System:MID_Title_Previlefe#1126"
	UnburgerTitleLiteral  = "Unburger Mod"
	UnburgerVersionToken  = "{{UNBURGER_VERSION}}"
	UnburgerTitleTemplate = "Unburger Mod v" + UnburgerVersionToken
)

// modVersionSemverRE accepts a strict semantic version:
// MAJOR.MINOR.PATCH with optional pre-release and build metadata.
var modVersionSemverRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-((?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*))?(?:\+([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$`)

// unresolvedPlaceholderRE matches any brace-delimited placeholder that would
// otherwise reach the game. The builder must never emit such a token.
var unresolvedPlaceholderRE = regexp.MustCompile(`\{\{[^{}]*\}\}`)

// LoadModVersion reads <projectRoot>/version.txt and returns the trimmed
// semantic version. A missing file, an empty file or an invalid value is a
// hard error: the caller must fail closed instead of inventing a version.
//
// The version is the mod version owned by the project. It is independent of
// the patch build version (BuildVersion) and of the recorded game version
// (TargetVersion), title id and region, which are never used to derive it.
func LoadModVersion(projectRoot string) (string, error) {
	if strings.TrimSpace(projectRoot) == "" {
		projectRoot = "."
	}
	// A bare "version" file beside version.txt would be a second, competing
	// source. Refuse it instead of choosing one silently.
	if _, err := os.Lstat(filepath.Join(projectRoot, bareVersionFileName)); err == nil {
		return "", fmt.Errorf("ambiguous version source: both %s and %s exist at the project root (%s); keep only %s and delete %s so the build reads exactly one version",
			ModVersionFileName, bareVersionFileName, projectRoot, ModVersionFileName, bareVersionFileName)
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("%s: inspect %s: %w", ModVersionFileName, bareVersionFileName, err)
	}
	path := filepath.Join(projectRoot, ModVersionFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("%s is missing at the project root (%s): create %s containing the UNBURGER mod version as a semantic version (for example 0.1.0) before building",
				ModVersionFileName, path, ModVersionFileName)
		}
		return "", fmt.Errorf("%s: %w", ModVersionFileName, err)
	}
	version := strings.TrimSpace(string(raw))
	if version == "" {
		return "", fmt.Errorf("%s is empty (%s): write the UNBURGER mod version as a semantic version (for example 0.1.0) before building",
			ModVersionFileName, path)
	}
	if !modVersionSemverRE.MatchString(version) {
		return "", fmt.Errorf("%s contains %q (%s), which is not a valid semantic version: expected MAJOR.MINOR.PATCH with optional -prerelease and +build metadata (for example 0.1.0 or 0.2.0-rc.1)",
			ModVersionFileName, version, path)
	}
	return version, nil
}

// ResolveUnburgerTitleText applies the UNBURGER branding rule to one effective
// text value. Only the exact title record is eligible:
//
//   - the compatibility literal is emitted unchanged;
//   - the versioned template is resolved with the supplied mod version;
//   - any other value, and any unresolved placeholder in any other record,
//     fails the build.
//
// The returned usedVersion reports whether the placeholder was actually
// substituted, so the cache key can depend on the version only for the bank
// that contains the resolved title.
func ResolveUnburgerTitleText(recordID, text, modVersion string) (resolved string, usedVersion bool, err error) {
	if recordID != UnburgerTitleRecordID {
		if found := unresolvedPlaceholderRE.FindString(text); found != "" {
			return "", false, fmt.Errorf("unresolved placeholder %q would be emitted to the game; only %s may carry %s",
				found, UnburgerTitleRecordID, UnburgerVersionToken)
		}
		return text, false, nil
	}
	switch text {
	case UnburgerTitleLiteral:
		return text, false, nil
	case UnburgerTitleTemplate:
		version := strings.TrimSpace(modVersion)
		if version == "" {
			return "", false, fmt.Errorf("cannot resolve %s: the mod version is empty", UnburgerVersionToken)
		}
		return UnburgerTitleLiteral + " v" + version, true, nil
	default:
		if found := unresolvedPlaceholderRE.FindString(text); found != "" {
			return "", false, fmt.Errorf("unresolved placeholder %q in the UNBURGER title record; use %q or %q",
				found, UnburgerTitleLiteral, UnburgerTitleTemplate)
		}
		return "", false, fmt.Errorf("unexpected UNBURGER title text %q; expected %q or %q",
			text, UnburgerTitleLiteral, UnburgerTitleTemplate)
	}
}
