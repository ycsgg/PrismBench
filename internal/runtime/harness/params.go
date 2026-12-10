package harness

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
)

// Type aliases keeping harness package and domain package on a single schema.
type (
	HarnessParamOption = domain.HarnessParamOption
	HarnessParamAction = domain.HarnessParamAction
	HarnessParamDef    = domain.HarnessParamDef
	HarnessPresetDef   = domain.HarnessPresetDef
	Spec               = AdapterSpec
)

// ProjectedParams holds resolved parameter values and their runtime projections
// onto environment variables, CLI arguments, and config file patches.
type ProjectedParams struct {
	Resolved    map[string]any
	Env         map[string]string
	CLIArgs     []string
	ConfigPatch map[string]any
}

// ResolveAndProjectParams merges declared `spec.Params` defaults with per-trial `overrides`,
// validates types/bounds/enums, evaluates omit/conditional rules, and projects onto
// Env, CLIArgs, and ConfigPatch in deterministic sorted parameter-name order.
func ResolveAndProjectParams(spec *AdapterSpec, overrides map[string]any) (*ProjectedParams, error) {
	out := &ProjectedParams{
		Resolved:    map[string]any{},
		Env:         map[string]string{},
		ConfigPatch: map[string]any{},
	}
	if spec == nil {
		for k, v := range overrides {
			out.Resolved[k] = domain.NormalizeUntypedParamValue(v)
		}
		return out, nil
	}

	paramNames := make([]string, 0, len(spec.Params))
	for name := range spec.Params {
		paramNames = append(paramNames, name)
	}
	sort.Strings(paramNames)

	for _, name := range paramNames {
		def := spec.Params[name]
		defaultVal, err := domain.DefaultParamValue(def)
		if err != nil {
			return nil, fmt.Errorf("harness param %q invalid default: %w", name, err)
		}

		val := defaultVal
		if rawOverride, hasOverride := overrides[name]; hasOverride && rawOverride != nil {
			val, err = domain.NormalizeParamValue(def, rawOverride)
			if err != nil {
				return nil, fmt.Errorf("harness param %q: %w", name, err)
			}
		}
		out.Resolved[name] = val

		if shouldOmitParam(def, val, defaultVal) {
			continue
		}

		valStr := domain.CanonicalParamString(val)
		applyAction := func(envMap map[string]string, cliArgs []string, cfgPatch map[string]any) {
			if len(envMap) > 0 {
				keys := sortedStringKeys(envMap)
				for _, k := range keys {
					out.Env[k] = strings.ReplaceAll(envMap[k], "{{value}}", valStr)
				}
			}
			for _, arg := range cliArgs {
				out.CLIArgs = append(out.CLIArgs, strings.ReplaceAll(arg, "{{value}}", valStr))
			}
			if len(cfgPatch) > 0 {
				deepMergeMap(out.ConfigPatch, expandConfigPatchMap(cfgPatch, val, valStr))
			}
		}

		applyAction(def.Env, def.CLIArgs, def.ConfigPatch)

		switch strings.ToLower(strings.TrimSpace(def.Type)) {
		case "bool":
			if b, ok := val.(bool); ok {
				if b && def.WhenTrue != nil {
					applyAction(def.WhenTrue.Env, def.WhenTrue.CLIArgs, def.WhenTrue.ConfigPatch)
				} else if !b && def.WhenFalse != nil {
					applyAction(def.WhenFalse.Env, def.WhenFalse.CLIArgs, def.WhenFalse.ConfigPatch)
				}
			}
		case "enum":
			for _, opt := range def.Options {
				if opt.Value == valStr {
					applyAction(opt.Env, opt.CLIArgs, opt.ConfigPatch)
					break
				}
			}
		}
	}

	// Preserve any undeclared override keys in Resolved for callers that inspect them directly.
	for k, v := range overrides {
		if _, exists := out.Resolved[k]; !exists && v != nil {
			out.Resolved[k] = domain.NormalizeUntypedParamValue(v)
		}
	}

	return out, nil
}

func shouldOmitParam(def HarnessParamDef, val, defaultVal any) bool {
	if def.OmitWhenDefault && domain.CanonicalParamString(val) == domain.CanonicalParamString(defaultVal) {
		return true
	}
	if def.OmitWhenZero {
		switch v := val.(type) {
		case int:
			if v == 0 {
				return true
			}
		case bool:
			if !v {
				return true
			}
		case string:
			if v == "" || v == "0" {
				return true
			}
		}
	}
	if def.OmitWhenEmpty {
		switch v := val.(type) {
		case string:
			if v == "" {
				return true
			}
		case int:
			if v == 0 {
				return true
			}
		}
	}
	return false
}

func expandConfigPatchMap(src map[string]any, val any, valStr string) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = expandConfigPatchValue(v, val, valStr)
	}
	return out
}

func expandConfigPatchValue(raw any, val any, valStr string) any {
	switch v := raw.(type) {
	case string:
		if v == "{{value}}" {
			return val
		}
		return strings.ReplaceAll(v, "{{value}}", valStr)
	case map[string]any:
		return expandConfigPatchMap(v, val, valStr)
	case []any:
		cp := make([]any, len(v))
		for i, item := range v {
			cp[i] = expandConfigPatchValue(item, val, valStr)
		}
		return cp
	default:
		return raw
	}
}

func deepMergeMap(dst, src map[string]any) {
	for k, sv := range src {
		if sm, ok := sv.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				deepMergeMap(dm, sm)
				continue
			}
			cp := make(map[string]any, len(sm))
			deepMergeMap(cp, sm)
			dst[k] = cp
			continue
		}
		dst[k] = sv
	}
}

func sortedStringKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ShellQuote safely quotes a single argument for POSIX /bin/sh command lines.
// Safe bare tokens are returned unquoted; all other strings are single-quoted with '\'' escaping.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		isSafePunct := c == '_' || c == '@' || c == '%' || c == '+' || c == '=' || c == ':' || c == ',' || c == '.' || c == '/' || c == '-'
		if !isAlpha && !isDigit && !isSafePunct {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// QuoteShellArgs joins CLI args with POSIX-safe shell quoting.
func QuoteShellArgs(args []string) string {
	if len(args) == 0 {
		return ""
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = ShellQuote(a)
	}
	return strings.Join(quoted, " ")
}

func replaceHarnessArgsPlaceholder(arg, quotedArgs string) (string, bool) {
	if !strings.Contains(arg, "{{harness_args}}") {
		return arg, false
	}
	if quotedArgs == "" {
		res := strings.ReplaceAll(arg, " {{harness_args}} ", " ")
		res = strings.ReplaceAll(res, " {{harness_args}}", "")
		res = strings.ReplaceAll(res, "{{harness_args}} ", "")
		res = strings.ReplaceAll(res, "{{harness_args}}", "")
		return res, true
	}
	return strings.ReplaceAll(arg, "{{harness_args}}", quotedArgs), true
}

func isShellWrapperCmd(cmd []string) bool {
	if len(cmd) < 2 {
		return false
	}
	switch cmd[0] {
	case "/bin/sh", "sh", "/bin/bash", "bash":
		return cmd[1] == "-c"
	default:
		return false
	}
}

func isProtectedEnvKey(k string, mb ModelBinding) bool {
	if k == "" {
		return true
	}
	if k == mb.BaseURLEnv || k == mb.APIKeyEnv || k == mb.ModelEnv {
		return true
	}
	for _, slot := range mb.EffectiveModelSlots() {
		if slot.Env != "" && k == slot.Env {
			return true
		}
	}
	switch k {
	case "PRISM_TRIAL_ID", "PRISM_JOB_ID",
		"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY",
		"OPENAI_BASE_URL", "OPENAI_API_KEY", "CODEX_API_KEY",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
		"http_proxy", "https_proxy", "no_proxy", "all_proxy",
		"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS", "CURL_CA_BUNDLE",
		"TOOLBUS_SOCKET_DIR", "TOOLBUS_SOCKET", "TOOLBUS_TRACE_FILE", "TOOLBUS_TRIAL_ID",
		"PATH", "HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME":
		return true
	}
	return false
}

// applyConfigPatch merges projected config_patch entries into a .json or .toml config string.
func applyConfigPatch(configPath, content string, patch map[string]any) (string, error) {
	if len(patch) == 0 {
		return content, nil
	}
	lower := strings.ToLower(strings.TrimSpace(configPath))
	switch {
	case strings.HasSuffix(lower, ".json"):
		return applyJSONConfigPatch(content, patch)
	case strings.HasSuffix(lower, ".toml"):
		return applyTOMLConfigPatch(content, patch), nil
	default:
		return content, nil
	}
}

func applyJSONConfigPatch(content string, patch map[string]any) (string, error) {
	base := map[string]any{}
	if strings.TrimSpace(content) != "" {
		if err := json.Unmarshal([]byte(content), &base); err != nil {
			return "", fmt.Errorf("parse base json config for config_patch: %w", err)
		}
	}
	deepMergeMap(base, patch)
	encoded, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal patched json config: %w", err)
	}
	return string(encoded), nil
}

type tomlPatchEntry struct {
	section string
	key     string
	val     string
}

func flattenTOMLPatch(prefix string, m map[string]any) []tomlPatchEntry {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out []tomlPatchEntry
	for _, k := range keys {
		v := m[k]
		if sub, ok := v.(map[string]any); ok {
			nextPrefix := k
			if prefix != "" {
				nextPrefix = prefix + "." + k
			}
			out = append(out, flattenTOMLPatch(nextPrefix, sub)...)
			continue
		}
		sec := prefix
		key := k
		if sec == "" {
			if dot := strings.LastIndex(k, "."); dot > 0 && dot < len(k)-1 {
				sec = k[:dot]
				key = k[dot+1:]
			}
		}
		out = append(out, tomlPatchEntry{
			section: sec,
			key:     key,
			val:     formatTOMLValue(v),
		})
	}
	return out
}

func formatTOMLValue(v any) string {
	switch val := v.(type) {
	case bool:
		if val {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case float64:
		if math.Trunc(val) == val && !math.IsNaN(val) && !math.IsInf(val, 0) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	case string:
		return strconv.Quote(val)
	case []string:
		parts := make([]string, len(val))
		for i, s := range val {
			parts[i] = strconv.Quote(s)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []any:
		parts := make([]string, len(val))
		for i, item := range val {
			parts[i] = formatTOMLValue(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		return strconv.Quote(fmt.Sprint(val))
	}
}

func applyTOMLConfigPatch(content string, patch map[string]any) string {
	entries := flattenTOMLPatch("", patch)
	if len(entries) == 0 {
		return content
	}

	var lines []string
	if content != "" {
		lines = strings.Split(strings.TrimRight(content, "\n"), "\n")
	}

	parseSectionHeader := func(line string) (string, bool) {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "[[") && strings.HasSuffix(trimmed, "]") {
			return strings.TrimSpace(trimmed[1 : len(trimmed)-1]), true
		}
		return "", false
	}

	parseLineKey := func(line string) (string, bool) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "[") {
			return "", false
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			return "", false
		}
		return strings.TrimSpace(trimmed[:eq]), true
	}

	for _, entry := range entries {
		newLine := entry.key + " = " + entry.val
		curSec := ""
		replaced := false
		secStartIdx := -1
		secEndIdx := -1
		firstSecIdx := -1

		for i, line := range lines {
			if sec, isHdr := parseSectionHeader(line); isHdr {
				if firstSecIdx == -1 {
					firstSecIdx = i
				}
				if curSec == entry.section && secStartIdx != -1 && secEndIdx == -1 {
					secEndIdx = i
				}
				curSec = sec
				if curSec == entry.section {
					secStartIdx = i
				}
				continue
			}
			if curSec == entry.section {
				if k, ok := parseLineKey(line); ok && k == entry.key {
					lines[i] = newLine
					replaced = true
					break
				}
			}
		}
		if replaced {
			continue
		}

		if entry.section == "" {
			if firstSecIdx == -1 {
				lines = append(lines, newLine)
			} else {
				// Insert before the first [section] header (skipping trailing blank lines before it).
				insertAt := firstSecIdx
				for insertAt > 0 && strings.TrimSpace(lines[insertAt-1]) == "" {
					insertAt--
				}
				lines = append(lines[:insertAt], append([]string{newLine}, lines[insertAt:]...)...)
			}
			continue
		}

		if secStartIdx != -1 {
			insertAt := len(lines)
			if secEndIdx != -1 {
				insertAt = secEndIdx
				for insertAt > secStartIdx+1 && strings.TrimSpace(lines[insertAt-1]) == "" {
					insertAt--
				}
			}
			lines = append(lines[:insertAt], append([]string{newLine}, lines[insertAt:]...)...)
			continue
		}

		// Append new [section] block at EOF.
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
			lines = append(lines, "")
		}
		lines = append(lines, "["+entry.section+"]", newLine)
	}

	return strings.Join(lines, "\n") + "\n"
}
