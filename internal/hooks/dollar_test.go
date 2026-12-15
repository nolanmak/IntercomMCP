package hooks

import "testing"

func TestParseDollarSwitch(t *testing.T) {
	cases := []struct {
		prompt, target, msg string
		ok                  bool
	}{
		{"$switch claude", "claude", "", true},
		{"$switch  glm   review the diff please", "glm", "review the diff please", true},
		{"$switch back", "back", "", true},
		{"$switch", "", "", true},
		{"please $switch claude", "", "", false},
		{"/switch claude", "", "", false},
	}
	for _, c := range cases {
		target, msg, ok := parseDollarSwitch(c.prompt)
		if ok != c.ok || target != c.target || msg != c.msg {
			t.Errorf("%q: got %q %q %v", c.prompt, target, msg, ok)
		}
	}
}
