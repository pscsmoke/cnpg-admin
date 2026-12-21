package cluster

import (
	"fmt"
	"strings"
)

// ParseEdits reads edits written as words, the way the TUI takes them:
//
//	work_mem=16MB                      set a parameter
//	postgresql.parameters.work_mem=16MB the same, with the field name a diff shows
//	-work_mem                          unset a parameter
//	resources.requests.memory=8Gi      CPU and memory ("none" removes a value)
//	storage.size=50Gi walStorage.size=20Gi
//	resourcesUpdateStrategy=inPlace     resize CPU and memory in place
//
// Values with spaces go in single or double quotes.
func ParseEdits(line string) (ConfigRequest, error) {
	var req ConfigRequest
	words, err := splitWords(line)
	if err != nil {
		return req, err
	}
	if len(words) == 0 {
		return req, fmt.Errorf("type at least one edit, such as work_mem=16MB")
	}
	res := func(v string) *string {
		if v == "none" {
			v = ""
		}
		return &v
	}
	for _, w := range words {
		if name, ok := strings.CutPrefix(w, "-"); ok {
			name = strings.TrimPrefix(name, "postgresql.parameters.")
			if name == "" || strings.Contains(name, "=") {
				return req, fmt.Errorf("%q: unset a parameter as -name", w)
			}
			req.Unset = append(req.Unset, name)
			continue
		}
		k, v, ok := strings.Cut(w, "=")
		if !ok || k == "" {
			return req, fmt.Errorf("%q: write edits as name=value, or -name to unset a parameter", w)
		}
		switch k {
		case "resources.requests.cpu":
			req.Requests.CPU = res(v)
		case "resources.requests.memory":
			req.Requests.Memory = res(v)
		case "resources.limits.cpu":
			req.Limits.CPU = res(v)
		case "resources.limits.memory":
			req.Limits.Memory = res(v)
		case "storage.size":
			req.StorageSize = v
		case "walStorage.size":
			req.WALStorageSize = v
		case "resourcesUpdateStrategy":
			req.ResourcesUpdateStrategy = v
		default:
			k = strings.TrimPrefix(k, "postgresql.parameters.")
			if req.Set == nil {
				req.Set = map[string]string{}
			}
			if _, dup := req.Set[k]; dup {
				return req, fmt.Errorf("%s is given twice", k)
			}
			req.Set[k] = v
		}
	}
	return req, nil
}

// splitWords splits on spaces, keeping quoted text together and dropping
// the quotes.
func splitWords(s string) ([]string, error) {
	var (
		words []string
		cur   strings.Builder
		quote rune
		in    bool
	)
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ' || r == '\t':
			if in {
				words = append(words, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("a quote is not closed")
	}
	if in {
		words = append(words, cur.String())
	}
	return words, nil
}

// EditText writes a parameter as ParseEdits reads it, quoting the value
// when it needs to.
func EditText(name, value string) string {
	if value == "" || strings.ContainsAny(value, " \t'\"") {
		q := "'"
		if strings.Contains(value, "'") {
			q = `"`
		}
		return name + "=" + q + value + q
	}
	return name + "=" + value
}
