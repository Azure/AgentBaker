package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
)

// Provisional minimum baked image/ANC version supported by rule targeting.
const minimumHotfixRuleVersion = "202612.10.0"

var hotfixRuleVersionPattern = regexp.MustCompile(`^[0-9]{6}\.[0-9]{2}\.(0|[1-9][0-9]*)$`)

type validatedHotfixRule struct {
	rule hotfixRule
	min  *semver.Version
	max  *semver.Version // nil denotes an exact selector at min
}

func parseHotfixRuleVersion(value string) (*semver.Version, error) {
	if !hotfixRuleVersionPattern.MatchString(value) {
		return nil, fmt.Errorf("version %q must have YYYYMM.DD.PATCH form", value)
	}
	base, _, _ := strings.Cut(value, ".")
	day := strings.Split(value, ".")[1]
	if _, err := time.Parse("200601.02", base+"."+day); err != nil {
		return nil, fmt.Errorf("version %q has an invalid date: %w", value, err)
	}
	// ANC's padded day segment is accepted by the existing semver parser.
	version, err := semver.NewVersion(value)
	if err != nil {
		return nil, fmt.Errorf("invalid ANC version %q: %w", value, err)
	}
	return version, nil
}

func validateHotfixRule(rule hotfixRule) (validatedHotfixRule, error) {
	result := validatedHotfixRule{rule: rule}
	source := rule.SourceVersions
	var err error
	if source.Exact != "" {
		if source.MinInclusive != "" || source.MaxExclusive != "" {
			return result, fmt.Errorf("source_versions must use exact or a range, not both")
		}
		result.min, err = parseHotfixRuleVersion(source.Exact)
	} else {
		if source.MinInclusive == "" || source.MaxExclusive == "" {
			return result, fmt.Errorf("source_versions requires exact or both min_inclusive and max_exclusive")
		}
		result.min, err = parseHotfixRuleVersion(source.MinInclusive)
		if err == nil {
			result.max, err = parseHotfixRuleVersion(source.MaxExclusive)
		}
		if err == nil && !result.min.LessThan(result.max) {
			return result, fmt.Errorf("min_inclusive must be less than max_exclusive")
		}
	}
	if err != nil {
		return result, fmt.Errorf("source_versions: %w", err)
	}
	floor := semver.MustParse(minimumHotfixRuleVersion)
	if result.min.LessThan(floor) {
		return result, fmt.Errorf("source_versions is below support floor %s", minimumHotfixRuleVersion)
	}
	target, err := parseHotfixRuleVersion(rule.TargetANCVersion)
	if err != nil {
		return result, fmt.Errorf("target_anc_version: %w", err)
	}
	if target.LessThan(floor) {
		return result, fmt.Errorf("target_anc_version is below support floor %s", minimumHotfixRuleVersion)
	}
	return result, nil
}

func validateHotfixRules(rules []hotfixRule) error {
	validated := make([]validatedHotfixRule, 0, len(rules))
	for i, rule := range rules {
		current, err := validateHotfixRule(rule)
		if err != nil {
			return fmt.Errorf("hotfix_rules[%d] (source_versions=%+v target_anc_version=%q): %w",
				i, rule.SourceVersions, rule.TargetANCVersion, err)
		}
		for _, previous := range validated {
			if current.containsVersion(previous.min) || previous.containsVersion(current.min) {
				return fmt.Errorf("hotfix rules overlap: source_versions=%+v target_anc_version=%q and source_versions=%+v target_anc_version=%q",
					previous.rule.SourceVersions, previous.rule.TargetANCVersion, rule.SourceVersions, rule.TargetANCVersion)
			}
		}
		validated = append(validated, current)
	}
	return nil
}

func (cfg hotfixConfig) rules() ([]hotfixRule, error) {
	data := bytes.TrimSpace(cfg.HotfixRules)
	if len(data) == 0 || data[0] != '[' {
		return nil, fmt.Errorf("hotfix_rules must be an array")
	}
	var rules []hotfixRule
	if err := json.Unmarshal(data, &rules); err != nil {
		return nil, fmt.Errorf("decode hotfix_rules: %w", err)
	}
	if err := validateHotfixRules(rules); err != nil {
		return nil, err
	}
	return rules, nil
}

func selectHotfixRuleVersion(rules []hotfixRule, source string) (string, error) {
	if err := validateHotfixRules(rules); err != nil {
		return "", err
	}
	version, err := parseHotfixRuleVersion(source)
	if err != nil {
		return "", fmt.Errorf("baked ANC version: %w", err)
	}
	if version.LessThan(semver.MustParse(minimumHotfixRuleVersion)) {
		return "", nil
	}
	for _, rule := range rules {
		validated, err := validateHotfixRule(rule)
		if err != nil {
			return "", err
		}
		if !validated.containsVersion(version) {
			continue
		}
		target, err := parseHotfixRuleVersion(rule.TargetANCVersion)
		if err != nil {
			return "", err
		}
		if target.GreaterThan(version) {
			return rule.TargetANCVersion, nil
		}
		return "", nil
	}
	return "", nil
}

func (rule validatedHotfixRule) containsVersion(version *semver.Version) bool {
	if rule.max == nil {
		return version.Equal(rule.min)
	}
	return !version.LessThan(rule.min) && version.LessThan(rule.max)
}
