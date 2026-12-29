package egg

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"hatchery/internal/files"
)

// FileConfig describes a single Pterodactyl/Pelican config.files entry.
type FileConfig struct {
	Parser string         `json:"parser"`
	Find   map[string]any `json:"find"`
}

// ConfigFiles maps relative file paths to their parser rules.
type ConfigFiles map[string]FileConfig

// UnmarshalJSON accepts both Pterodactyl's JSON-encoded string format and raw JSON objects.
func (c *ConfigFiles) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" || trimmed == `""` || trimmed == "{}" {
		*c = nil
		return nil
	}

	raw := data
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return nil
		}
		s = strings.TrimSpace(s)
		if s == "" || s == "{}" {
			*c = nil
			return nil
		}
		raw = []byte(s)
	}

	var parsed map[string]FileConfig
	if err := json.Unmarshal(raw, &parsed); err != nil {
		// Ignore malformed/unsupported config.files rather than rejecting the egg.
		*c = nil
		return nil
	}
	*c = ConfigFiles(parsed)
	return nil
}

var configPlaceholderRe = regexp.MustCompile(`\{\{([^}]+)\}\}`)

func renderConfigString(tmpl string, vars map[string]string) string {
	return configPlaceholderRe.ReplaceAllStringFunc(tmpl, func(match string) string {
		sub := configPlaceholderRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		key := strings.TrimSpace(sub[1])
		switch key {
		case "server.build.default.port":
			if v, ok := vars["SERVER_PORT"]; ok {
				return v
			}
		case "server.build.default.ip":
			if v, ok := vars["SERVER_IP"]; ok {
				return v
			}
			return "0.0.0.0"
		case "server.build.memory":
			if v, ok := vars["SERVER_MEMORY"]; ok {
				return v
			}
		default:
			envKey := key
			envKey = strings.TrimPrefix(envKey, "server.build.env.")
			envKey = strings.TrimPrefix(envKey, "env.")
			if v, ok := vars[envKey]; ok {
				return v
			}
		}
		return match
	})
}

func renderConfigAny(v any, vars map[string]string) string {
	switch val := v.(type) {
	case string:
		return renderConfigString(val, vars)
	case bool:
		return strconv.FormatBool(val)
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	case map[string]any:
		if rw, ok := val["replace_with"]; ok {
			return renderConfigAny(rw, vars)
		}
		return ""
	default:
		if v == nil {
			return ""
		}
		return renderConfigString(fmt.Sprint(v), vars)
	}
}

// ApplyConfigFiles patches existing config files inside dir according to cf.
// Missing files, path-traversal targets, and unsupported parsers are skipped safely.
func ApplyConfigFiles(dir string, cf ConfigFiles, vars map[string]string) error {
	if len(cf) == 0 {
		return nil
	}

	paths := make([]string, 0, len(cf))
	for rel := range cf {
		paths = append(paths, rel)
	}
	sort.Strings(paths)

	var errs []string
	for _, rel := range paths {
		fc := cf[rel]
		if len(fc.Find) == 0 {
			continue
		}
		absPath, err := files.SafePath(dir, rel)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		info, err := os.Stat(absPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			errs = append(errs, fmt.Sprintf("%s: %v", rel, err))
			continue
		}
		if info.IsDir() || info.Size() > files.MaxFileSize {
			continue
		}

		data, err := os.ReadFile(absPath)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", rel, err))
			continue
		}

		var updated []byte
		switch strings.ToLower(strings.TrimSpace(fc.Parser)) {
		case "properties":
			updated = patchProperties(data, fc.Find, vars)
		case "ini":
			updated = patchINI(data, fc.Find, vars)
		case "json":
			updated, err = patchJSON(data, fc.Find, vars)
		case "file":
			updated = patchFileLines(data, fc.Find, vars)
		default:
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", rel, err))
			continue
		}

		if err := os.WriteFile(absPath, updated, info.Mode().Perm()); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", rel, err))
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("config.files: %s", strings.Join(errs, "; "))
	}
	return nil
}

func patchProperties(data []byte, find map[string]any, vars map[string]string) []byte {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	seen := make(map[string]bool, len(find))

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "!") {
			continue
		}
		sep := strings.IndexAny(line, "=:")
		if sep <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:sep])
		if val, ok := find[key]; ok {
			lines[i] = key + "=" + renderConfigAny(val, vars)
			seen[key] = true
		}
	}

	missing := make([]string, 0)
	for k := range find {
		if !seen[k] {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)

	// Avoid inserting blank line before appended keys if file already ends with newline.
	hadTrailingNL := len(lines) > 0 && lines[len(lines)-1] == ""
	if hadTrailingNL {
		lines = lines[:len(lines)-1]
	}
	for _, k := range missing {
		lines = append(lines, k+"="+renderConfigAny(find[k], vars))
	}
	if hadTrailingNL || len(missing) > 0 {
		lines = append(lines, "")
	}
	return []byte(strings.Join(lines, "\n"))
}

func patchINI(data []byte, find map[string]any, vars map[string]string) []byte {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	seen := make(map[string]bool, len(find))
	currentSection := ""

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, ";") || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			currentSection = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			continue
		}
		sep := strings.Index(line, "=")
		if sep <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:sep])
		fullKey := key
		if currentSection != "" {
			fullKey = currentSection + "." + key
		}

		matchedKey := ""
		if _, ok := find[fullKey]; ok {
			matchedKey = fullKey
		} else if _, ok := find[key]; ok {
			matchedKey = key
		}
		if matchedKey != "" {
			lines[i] = key + "=" + renderConfigAny(find[matchedKey], vars)
			seen[matchedKey] = true
		}
	}

	missing := make([]string, 0)
	for k := range find {
		if !seen[k] {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)

	hadTrailingNL := len(lines) > 0 && lines[len(lines)-1] == ""
	if hadTrailingNL {
		lines = lines[:len(lines)-1]
	}
	for _, k := range missing {
		val := renderConfigAny(find[k], vars)
		if dot := strings.Index(k, "."); dot > 0 {
			sec := k[:dot]
			key := k[dot+1:]
			inserted := false
			for i, line := range lines {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") &&
					strings.TrimSpace(trimmed[1:len(trimmed)-1]) == sec {
					lines = append(lines[:i+1], append([]string{key + "=" + val}, lines[i+1:]...)...)
					inserted = true
					break
				}
			}
			if !inserted {
				lines = append(lines, "["+sec+"]", key+"="+val)
			}
		} else {
			lines = append(lines, k+"="+val)
		}
	}
	if hadTrailingNL || len(missing) > 0 {
		lines = append(lines, "")
	}
	return []byte(strings.Join(lines, "\n"))
}

func patchJSON(data []byte, find map[string]any, vars map[string]string) ([]byte, error) {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if root == nil {
		root = make(map[string]any)
	}

	keys := make([]string, 0, len(find))
	for k := range find {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, path := range keys {
		setJSONPath(root, strings.Split(path, "."), find[path], vars)
	}

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func setJSONPath(obj map[string]any, parts []string, rawVal any, vars map[string]string) {
	cur := obj
	for i := 0; i < len(parts)-1; i++ {
		part := parts[i]
		next, ok := cur[part].(map[string]any)
		if !ok {
			next = make(map[string]any)
			cur[part] = next
		}
		cur = next
	}
	leaf := parts[len(parts)-1]
	existing := cur[leaf]

	switch val := rawVal.(type) {
	case bool, float64:
		cur[leaf] = val
	default:
		s := renderConfigAny(rawVal, vars)
		switch existing.(type) {
		case float64:
			if n, err := strconv.ParseFloat(s, 64); err == nil {
				cur[leaf] = n
				return
			}
		case bool:
			if b, err := strconv.ParseBool(s); err == nil {
				cur[leaf] = b
				return
			}
		}
		cur[leaf] = s
	}
}

func patchFileLines(data []byte, find map[string]any, vars map[string]string) []byte {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	keys := make([]string, 0, len(find))
	for k := range find {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		for _, match := range keys {
			if strings.HasPrefix(trimmed, match) {
				lines[i] = renderConfigAny(find[match], vars)
				break
			}
		}
	}
	return []byte(strings.Join(lines, "\n"))
}
