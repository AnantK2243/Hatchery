package egg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Variable describes a configurable egg variable exposed in the create form.
type Variable struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	EnvVariable  string `json:"env_variable"`
	DefaultValue string `json:"default_value"`
}

// AutoFillFetch describes a JSON HTTP GET step performed during egg auto-fill.
type AutoFillFetch struct {
	URL     string            `json:"url"`
	Extract map[string]string `json:"extract"` // key (or "?key" to only set if empty) -> simple JSON path
}

// AutoFillRegex derives a value by running a regex (group 1) against another extracted value.
type AutoFillRegex struct {
	From    string `json:"from"`
	Pattern string `json:"pattern"`
}

// AutoFill defines optional, egg-driven URL/input parsing and metadata extraction.
type AutoFill struct {
	Label        string                   `json:"label"`
	Placeholder  string                   `json:"placeholder"`
	Pattern      string                   `json:"pattern"`
	Fetch        []AutoFillFetch          `json:"fetch,omitempty"`
	ExtractRegex map[string]AutoFillRegex `json:"extract_regex,omitempty"`
	Name         string                   `json:"name,omitempty"`
	MemoryMB     string                   `json:"memory_mb,omitempty"`
	ImageMatch   string                   `json:"image_match,omitempty"`
	Vars         map[string]string        `json:"vars,omitempty"`
	Summary      string                   `json:"summary,omitempty"`
}

// AutoFillResult is returned to the UI after running an egg's AutoFill definition.
type AutoFillResult struct {
	Name       string            `json:"name,omitempty"`
	MemoryMB   int               `json:"memory_mb,omitempty"`
	ImageMatch string            `json:"image_match,omitempty"`
	Vars       map[string]string `json:"vars,omitempty"`
	Summary    string            `json:"summary,omitempty"`
}

// Egg represents the supported 80/20 subset of a Pterodactyl/Pelican egg JSON.
type Egg struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	AutoFill     *AutoFill         `json:"auto_fill,omitempty"`
	Features     []string          `json:"features"`
	DockerImages map[string]string `json:"docker_images"`
	Startup      string            `json:"startup"`
	Config       struct {
		Stop  string      `json:"stop"`
		Files ConfigFiles `json:"files,omitempty"`
	} `json:"config"`
	Scripts struct {
		Installation struct {
			Script     string `json:"script"`
			Container  string `json:"container"`
			Entrypoint string `json:"entrypoint"`
		} `json:"installation"`
	} `json:"scripts"`
	Variables []Variable `json:"variables"`
}

var (
	placeholderRe = regexp.MustCompile(`\{\{(?:env\.)?([A-Za-z0-9_]+)\}\}`)
	slugRe        = regexp.MustCompile(`[^a-z0-9-]+`)
)

// Parse unmarshals an egg JSON payload and assigns its ID.
func Parse(id string, data []byte) (Egg, error) {
	var e Egg
	if err := json.Unmarshal(data, &e); err != nil {
		return Egg{}, fmt.Errorf("parse egg %q: %w", id, err)
	}
	e.ID = id
	if e.DockerImages == nil {
		e.DockerImages = map[string]string{}
	}
	return e, nil
}

// ValidateAndSlug parses raw egg JSON and derives a clean slug ID from filename or name.
func ValidateAndSlug(filename string, data []byte) (Egg, error) {
	var e Egg
	if err := json.Unmarshal(data, &e); err != nil {
		return Egg{}, fmt.Errorf("invalid egg JSON: %w", err)
	}
	if strings.TrimSpace(e.Name) == "" {
		return Egg{}, errors.New(`egg JSON is missing required field "name"`)
	}

	base := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
	if base == "" || base == "." || base == ".." {
		base = e.Name
	}
	id := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(base)), "-"), "-")
	if id == "" {
		return Egg{}, errors.New("could not derive valid egg id")
	}

	e.ID = id
	if e.DockerImages == nil {
		e.DockerImages = map[string]string{}
	}
	return e, nil
}

// Render replaces {{KEY}} and {{env.KEY}} placeholders in tmpl using vars.
// Unknown keys are left unchanged.
func Render(tmpl string, vars map[string]string) string {
	return placeholderRe.ReplaceAllStringFunc(tmpl, func(match string) string {
		sub := placeholderRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		if val, ok := vars[sub[1]]; ok {
			return val
		}
		return match
	})
}

// HasFeature reports whether the egg declares the given Pterodactyl feature (e.g. "eula").
func (e Egg) HasFeature(name string) bool {
	for _, f := range e.Features {
		if strings.EqualFold(f, name) {
			return true
		}
	}
	return false
}

// Env converts vars into a sorted slice of "KEY=VALUE" environment entries.
func Env(vars map[string]string) []string {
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

// RunAutoFill executes the egg's declarative AutoFill rules against user input.
func (e Egg) RunAutoFill(ctx context.Context, input string) (AutoFillResult, error) {
	if e.AutoFill == nil || strings.TrimSpace(e.AutoFill.Pattern) == "" {
		return AutoFillResult{}, errors.New("egg does not define auto_fill")
	}
	re, err := regexp.Compile(e.AutoFill.Pattern)
	if err != nil {
		return AutoFillResult{}, fmt.Errorf("invalid auto_fill pattern: %w", err)
	}
	input = strings.TrimSpace(input)
	m := re.FindStringSubmatch(input)
	if m == nil {
		return AutoFillResult{}, errors.New("input does not match expected link format")
	}

	vals := map[string]string{"input": input}
	for i, name := range re.SubexpNames() {
		if i > 0 && name != "" {
			vals[name] = m[i]
		}
	}

	client := &http.Client{Timeout: 10 * time.Second}
	for _, step := range e.AutoFill.Fetch {
		endpoint := Render(step.URL, vals)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return AutoFillResult{}, err
		}
		req.Header.Set("User-Agent", "hatchery/1.0")
		resp, err := client.Do(req)
		if err != nil {
			return AutoFillResult{}, fmt.Errorf("fetch %s: %w", endpoint, err)
		}
		var doc any
		decodeErr := json.NewDecoder(resp.Body).Decode(&doc)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return AutoFillResult{}, fmt.Errorf("upstream returned %s", resp.Status)
		}
		if decodeErr != nil {
			return AutoFillResult{}, fmt.Errorf("decode %s: %w", endpoint, decodeErr)
		}

		for rawKey, pathExpr := range step.Extract {
			onlyIfEmpty := strings.HasPrefix(rawKey, "?")
			key := strings.TrimPrefix(rawKey, "?")
			if onlyIfEmpty && vals[key] != "" {
				continue
			}
			if v, ok := extractJSONPath(doc, pathExpr); ok && v != "" {
				vals[key] = v
			}
		}
	}

	for key, rule := range e.AutoFill.ExtractRegex {
		src := vals[rule.From]
		if src == "" || rule.Pattern == "" {
			continue
		}
		r, err := regexp.Compile(rule.Pattern)
		if err != nil {
			continue
		}
		if sub := r.FindStringSubmatch(src); len(sub) >= 2 {
			vals[key] = sub[1]
		}
	}

	renderClean := func(tmpl string) string {
		if tmpl == "" {
			return ""
		}
		out := Render(tmpl, vals)
		// Strip any unresolved {{...}} tokens so partial data doesn't leak raw placeholders.
		return strings.TrimSpace(placeholderRe.ReplaceAllString(out, ""))
	}

	res := AutoFillResult{
		Name:       renderClean(e.AutoFill.Name),
		ImageMatch: renderClean(e.AutoFill.ImageMatch),
		Summary:    renderClean(e.AutoFill.Summary),
	}
	if memStr := renderClean(e.AutoFill.MemoryMB); memStr != "" {
		if n, err := strconv.Atoi(memStr); err == nil && n > 0 {
			res.MemoryMB = n
		}
	}
	if len(e.AutoFill.Vars) > 0 {
		res.Vars = make(map[string]string, len(e.AutoFill.Vars))
		for k, tmpl := range e.AutoFill.Vars {
			res.Vars[k] = renderClean(tmpl)
		}
	}
	return res, nil
}

// extractJSONPath supports dot-separated fields with optional slice indexing ("arr[-1]", "arr[0]")
// or object filtering ("arr[type=runtime,name=java]").
func extractJSONPath(root any, expr string) (string, bool) {
	cur := root
	for _, seg := range splitPath(expr) {
		if cur == nil {
			return "", false
		}
		field := seg
		bracket := ""
		if idx := strings.IndexByte(seg, '['); idx >= 0 && strings.HasSuffix(seg, "]") {
			field = seg[:idx]
			bracket = seg[idx+1 : len(seg)-1]
		}
		if field != "" {
			m, ok := cur.(map[string]any)
			if !ok {
				return "", false
			}
			cur = m[field]
		}
		if bracket != "" {
			arr, ok := cur.([]any)
			if !ok || len(arr) == 0 {
				return "", false
			}
			if n, err := strconv.Atoi(bracket); err == nil {
				if n < 0 {
					n = len(arr) + n
				}
				if n < 0 || n >= len(arr) {
					return "", false
				}
				cur = arr[n]
			} else {
				var matched any
				for _, item := range arr {
					obj, ok := item.(map[string]any)
					if !ok {
						continue
					}
					if matchesFilter(obj, bracket) {
						matched = obj
						break
					}
				}
				cur = matched
			}
		}
	}
	return stringifyScalar(cur)
}

func splitPath(expr string) []string {
	var parts []string
	var cur strings.Builder
	depth := 0
	for _, r := range expr {
		switch r {
		case '[':
			depth++
			cur.WriteRune(r)
		case ']':
			if depth > 0 {
				depth--
			}
			cur.WriteRune(r)
		case '.':
			if depth == 0 {
				if cur.Len() > 0 {
					parts = append(parts, cur.String())
					cur.Reset()
				}
				continue
			}
			cur.WriteRune(r)
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}

func matchesFilter(obj map[string]any, filter string) bool {
	for _, cond := range strings.Split(filter, ",") {
		k, v, ok := strings.Cut(cond, "=")
		if !ok {
			return false
		}
		got, ok := stringifyScalar(obj[strings.TrimSpace(k)])
		if !ok || got != strings.TrimSpace(v) {
			return false
		}
	}
	return true
}

func stringifyScalar(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case float64:
		if math.Trunc(x) == x {
			return strconv.FormatInt(int64(x), 10), true
		}
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(x), true
	default:
		return "", false
	}
}
