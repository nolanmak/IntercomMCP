package protocol

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Conformance with protocol/fixtures (spec D16).
func fixtures(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join("..", "..", "protocol", "fixtures", dir, "*.json"))
	if len(files) == 0 {
		t.Fatalf("no fixtures in %s", dir)
	}
	out := map[string][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(f)] = b
	}
	return out
}

// normalize drops null, empty and zero values so absent-vs-null and Go's
// omitempty don't count as differences.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		m := map[string]any{}
		for k, val := range x {
			n := normalize(val)
			switch nv := n.(type) {
			case nil:
				continue
			case string:
				if nv == "" {
					continue
				}
			case bool:
				if !nv {
					continue
				}
			case float64:
				if nv == 0 {
					continue
				}
			case []any:
				if len(nv) == 0 {
					continue
				}
			case map[string]any:
				if len(nv) == 0 {
					continue
				}
			}
			m[k] = n
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalize(e)
		}
		return out
	}
	return v
}

func TestValidFixturesRoundTrip(t *testing.T) {
	for name, b := range fixtures(t, "valid") {
		var f Frame
		if err := json.Unmarshal(b, &f); err != nil {
			t.Errorf("%s: parse: %v", name, err)
			continue
		}
		if err := ValidateFrame(&f); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		out, _ := json.Marshal(f)
		var a, b2 any
		_ = json.Unmarshal(b, &a)
		_ = json.Unmarshal(out, &b2)
		if !reflect.DeepEqual(normalize(a), normalize(b2)) {
			t.Errorf("%s: round trip differs\n in: %s\nout: %s", name, b, out)
		}
	}
}

func TestInvalidFixturesRejected(t *testing.T) {
	for name, b := range fixtures(t, "invalid") {
		var f Frame
		if err := json.Unmarshal(b, &f); err != nil {
			continue
		}
		if ValidateFrame(&f) == nil {
			t.Errorf("%s: should be rejected", name)
		}
	}
}

func TestExtraFieldsIgnored(t *testing.T) {
	for name, b := range fixtures(t, "extra-fields") {
		var f Frame
		if err := json.Unmarshal(b, &f); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err := ValidateFrame(&f); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
