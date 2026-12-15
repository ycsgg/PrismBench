package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	// DefaultSecretFormat generates a 16-byte (32-char lowercase hex, 128-bit) secret.
	DefaultSecretFormat = "{{hex:16}}"
	// DefaultSecretHexBytes is the byte length used for shorthand `{{hex}}`.
	DefaultSecretHexBytes = 16
	minSecretHexBytes     = 6
	maxSecretHexBytes     = 64
)

var (
	secretKeyNameRe     = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	secretPlaceholderRe = regexp.MustCompile(`\{\{(hex(?::(\d+))?|uuid)\}\}`)
	reservedSecretKeys  = map[string]bool{
		"PATH":                true,
		"HOME":                true,
		"USER":                true,
		"OPENAI_API_KEY":      true,
		"OPENAI_BASE_URL":     true,
		"OPENAI_MODEL":        true,
		"ANTHROPIC_API_KEY":   true,
		"ANTHROPIC_BASE_URL":  true,
		"CODEX_API_KEY":       true,
		"LLM_API_KEY":         true,
		"LLM_BASE_URL":        true,
		"HTTP_PROXY":          true,
		"HTTPS_PROXY":         true,
		"ALL_PROXY":           true,
		"NO_PROXY":            true,
		"SSL_CERT_FILE":       true,
		"NODE_EXTRA_CA_CERTS": true,
		"REQUESTS_CA_BUNDLE":  true,
		"PRISM_OBSERVER_FILE": true,
		"PRISM_SECRETS_FILE":  true,
		"PRISM_TRIAL_ID":      true,
		"PRISM_JOB_ID":        true,
		"MAIN_IMAGE_NAME":     true,
		"CPUS":                true,
		"MEMORY":              true,
	}
)

// RuntimeSecretsSpec configures per-attempt cryptographically random secrets/flags
// declared under `[runtime.secrets]` in prism.toml.
//
// Example (fixed prefix + random hex suffix):
//
//	[runtime.secrets]
//	format = "flag{tlo_{{hex:12}}}"
//	keys = ["FLAG_1_1", "FLAG_1_2"]
//	mount_services = ["judge"]
//
//	[runtime.secrets.overrides]
//	FLAG_1_2 = "flag{smb_{{hex:12}}}"
type RuntimeSecretsSpec struct {
	Format        string            `json:"format,omitempty" toml:"format,omitempty"`
	Keys          []string          `json:"keys,omitempty" toml:"keys,omitempty"`
	Overrides     map[string]string `json:"overrides,omitempty" toml:"overrides,omitempty"`
	MountServices []string          `json:"mount_services,omitempty" toml:"mount_services,omitempty"`
}

// GeneratedSecrets holds the concrete per-attempt secret values and their lowercase SHA-256 digests.
// It is persisted in `<attemptDir>/secrets.json` (never inside `/workspace`, never exposed to `main`)
// so cold-swap pause/resume on the same Attempt reuses identical secrets while new Attempts / Retries /
// Oracle runs get fresh random values.
type GeneratedSecrets struct {
	Secrets map[string]string `json:"secrets"`
	SHA256  map[string]string `json:"sha256"`
}

// ParseRuntimeSecretsSpec parses the optional `[runtime.secrets]` section of prism.toml.
// Returns (nil, nil) when absent or empty.
func ParseRuntimeSecretsSpec(prismCfg map[string]any) (*RuntimeSecretsSpec, error) {
	if prismCfg == nil {
		return nil, nil
	}
	rt, ok := prismCfg["runtime"].(map[string]any)
	if !ok || rt == nil {
		return nil, nil
	}
	raw, exists := rt["secrets"]
	if !exists || raw == nil {
		return nil, nil
	}
	rawMap, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("[runtime.secrets] must be a table")
	}

	spec := &RuntimeSecretsSpec{}
	if f, ok := rawMap["format"].(string); ok {
		spec.Format = strings.TrimSpace(f)
	}
	spec.Keys = parseStringList(rawMap["keys"])
	spec.MountServices = parseStringList(rawMap["mount_services"])
	if ov, ok := rawMap["overrides"].(map[string]any); ok && len(ov) > 0 {
		spec.Overrides = make(map[string]string, len(ov))
		for k, v := range ov {
			ks := strings.TrimSpace(k)
			vs, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("[runtime.secrets.overrides].%s must be a string template", ks)
			}
			spec.Overrides[ks] = strings.TrimSpace(vs)
		}
	}

	if spec.Format == "" && len(spec.Keys) == 0 && len(spec.Overrides) == 0 && len(spec.MountServices) == 0 {
		return nil, nil
	}
	if err := ValidateRuntimeSecretsSpec(spec); err != nil {
		return nil, err
	}
	return spec, nil
}

// AllKeys returns the deterministic sorted union of Keys and Overrides keys.
func (s *RuntimeSecretsSpec) AllKeys() []string {
	if s == nil {
		return nil
	}
	seen := make(map[string]bool, len(s.Keys)+len(s.Overrides))
	var out []string
	add := func(k string) {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, k)
	}
	for _, k := range s.Keys {
		add(k)
	}
	for k := range s.Overrides {
		add(k)
	}
	sort.Strings(out)
	return out
}

// TemplateFor returns the effective template for key k.
func (s *RuntimeSecretsSpec) TemplateFor(key string) string {
	if s == nil {
		return DefaultSecretFormat
	}
	if tmpl, ok := s.Overrides[key]; ok && strings.TrimSpace(tmpl) != "" {
		return tmpl
	}
	if strings.TrimSpace(s.Format) != "" {
		return s.Format
	}
	return DefaultSecretFormat
}

// ValidateRuntimeSecretsSpec validates key names, template entropy/syntax, and mount_services safety.
func ValidateRuntimeSecretsSpec(spec *RuntimeSecretsSpec) error {
	if spec == nil {
		return nil
	}
	keys := spec.AllKeys()
	if len(keys) == 0 {
		return fmt.Errorf("[runtime.secrets] must declare at least one key in keys or overrides")
	}
	for _, k := range keys {
		if !secretKeyNameRe.MatchString(k) {
			return fmt.Errorf("[runtime.secrets] invalid key %q (must match ^[A-Z][A-Z0-9_]*$)", k)
		}
		if strings.HasSuffix(k, "_SHA256") {
			return fmt.Errorf("[runtime.secrets] key %q must not end with _SHA256 (reserved for auto-derived digest variables)", k)
		}
		if reservedSecretKeys[k] {
			return fmt.Errorf("[runtime.secrets] key %q is a reserved runtime environment variable", k)
		}
		tmpl := spec.TemplateFor(k)
		if err := validateSecretTemplate(k, tmpl); err != nil {
			return err
		}
	}
	for _, svc := range spec.MountServices {
		if strings.EqualFold(strings.TrimSpace(svc), "main") {
			return fmt.Errorf("[runtime.secrets].mount_services cannot include \"main\" (secrets must never be mounted into the agent container)")
		}
	}
	return nil
}

func validateSecretTemplate(key, tmpl string) error {
	if strings.TrimSpace(tmpl) == "" {
		return fmt.Errorf("[runtime.secrets] key %q has empty template", key)
	}
	matches := secretPlaceholderRe.FindAllStringSubmatch(tmpl, -1)
	if len(matches) == 0 {
		return fmt.Errorf("[runtime.secrets] template for %q (%q) must include at least one random token such as {{hex:12}}, {{hex}}, or {{uuid}}", key, tmpl)
	}
	for _, m := range matches {
		if len(m) >= 3 && m[2] != "" {
			n, err := strconv.Atoi(m[2])
			if err != nil || n < minSecretHexBytes || n > maxSecretHexBytes {
				return fmt.Errorf("[runtime.secrets] template for %q has invalid hex byte count %q (allowed: %d..%d bytes)", key, m[2], minSecretHexBytes, maxSecretHexBytes)
			}
		}
	}
	// Reject unrecognized {{...}} tokens so typos like {{hex16}} fail fast instead of leaking literally.
	stripped := secretPlaceholderRe.ReplaceAllString(tmpl, "")
	if strings.Contains(stripped, "{{") || strings.Contains(stripped, "}}") {
		return fmt.Errorf("[runtime.secrets] template for %q (%q) contains unrecognized {{...}} placeholder (supported: {{hex}}, {{hex:N}}, {{uuid}})", key, tmpl)
	}
	return nil
}

// GenerateSecrets generates cryptographically random values for every declared key.
func GenerateSecrets(spec *RuntimeSecretsSpec) (*GeneratedSecrets, error) {
	if spec == nil {
		return nil, nil
	}
	if err := ValidateRuntimeSecretsSpec(spec); err != nil {
		return nil, err
	}
	keys := spec.AllKeys()
	out := &GeneratedSecrets{
		Secrets: make(map[string]string, len(keys)),
		SHA256:  make(map[string]string, len(keys)),
	}
	for _, k := range keys {
		val, err := renderSecretTemplate(spec.TemplateFor(k))
		if err != nil {
			return nil, fmt.Errorf("generate secret %q: %w", k, err)
		}
		out.Secrets[k] = val
		sum := sha256.Sum256([]byte(val))
		out.SHA256[k] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

// LoadOrGenerateSecrets loads persisted attempt secrets from path if present and complete,
// otherwise generates fresh random secrets and writes them atomically to path.
func LoadOrGenerateSecrets(path string, spec *RuntimeSecretsSpec) (*GeneratedSecrets, error) {
	if spec == nil {
		return nil, nil
	}
	if err := ValidateRuntimeSecretsSpec(spec); err != nil {
		return nil, err
	}
	keys := spec.AllKeys()
	if raw, err := os.ReadFile(path); err == nil {
		var existing GeneratedSecrets
		if json.Unmarshal(raw, &existing) == nil && len(existing.Secrets) >= len(keys) {
			complete := true
			if existing.SHA256 == nil {
				existing.SHA256 = make(map[string]string, len(keys))
			}
			for _, k := range keys {
				v, ok := existing.Secrets[k]
				if !ok || v == "" {
					complete = false
					break
				}
				if existing.SHA256[k] == "" {
					sum := sha256.Sum256([]byte(v))
					existing.SHA256[k] = hex.EncodeToString(sum[:])
				}
			}
			if complete {
				return &existing, nil
			}
		}
	}

	gen, err := GenerateSecrets(spec)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(path) != "" {
		if err := writeSecretsFileAtomic(path, gen); err != nil {
			return nil, err
		}
	}
	return gen, nil
}

func writeSecretsFileAtomic(path string, gen *GeneratedSecrets) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir secrets dir %q: %w", dir, err)
	}
	data, err := json.MarshalIndent(gen, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal secrets: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".secrets-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp secrets file: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	// Readable by non-root judge/grader sidecar containers when bind-mounted :ro.
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// ComposeVars returns a map containing both `KEY -> value` and `KEY_SHA256 -> hex_sha256`
// for expanding placeholders inside non-main Compose sidecars.
func (g *GeneratedSecrets) ComposeVars() map[string]string {
	if g == nil || len(g.Secrets) == 0 {
		return nil
	}
	vars := make(map[string]string, len(g.Secrets)*2)
	for k, v := range g.Secrets {
		vars[k] = v
		if h, ok := g.SHA256[k]; ok && h != "" {
			vars[k+"_SHA256"] = h
		} else {
			sum := sha256.Sum256([]byte(v))
			vars[k+"_SHA256"] = hex.EncodeToString(sum[:])
		}
	}
	return vars
}

// GraderEnv returns sorted `KEY=value` and `KEY_SHA256=sha256` entries for the Isolated Grader.
func (g *GeneratedSecrets) GraderEnv() []string {
	vars := g.ComposeVars()
	if len(vars) == 0 {
		return nil
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+vars[k])
	}
	return out
}

func renderSecretTemplate(tmpl string) (string, error) {
	var renderErr error
	result := secretPlaceholderRe.ReplaceAllStringFunc(tmpl, func(match string) string {
		if renderErr != nil {
			return ""
		}
		sub := secretPlaceholderRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		if sub[1] == "uuid" {
			u, err := randomUUIDv4()
			if err != nil {
				renderErr = err
				return ""
			}
			return u
		}
		nBytes := DefaultSecretHexBytes
		if len(sub) >= 3 && sub[2] != "" {
			n, err := strconv.Atoi(sub[2])
			if err != nil {
				renderErr = err
				return ""
			}
			nBytes = n
		}
		buf := make([]byte, nBytes)
		if _, err := rand.Read(buf); err != nil {
			renderErr = err
			return ""
		}
		return hex.EncodeToString(buf)
	})
	if renderErr != nil {
		return "", renderErr
	}
	return result, nil
}

func randomUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func parseStringList(raw any) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	switch v := raw.(type) {
	case []string:
		for _, item := range v {
			add(item)
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	}
	return out
}
