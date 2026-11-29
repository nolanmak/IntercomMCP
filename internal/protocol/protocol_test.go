package protocol

import "testing"

func TestParseAddress(t *testing.T) {
	cases := map[string]Address{
		"web":               {Ref: "web"},
		"legion/jarvis-fix": {Machine: "legion", Ref: "jarvis-fix"},
		"NolanMak/Air/Web":  {Login: "nolanmak", Machine: "air", Ref: "web"},
		"air/@0123abcd":     {Machine: "air", Ref: "@0123abcd"},
	}
	for in, want := range cases {
		got, err := ParseAddress(in)
		if err != nil || got != want {
			t.Errorf("%q: got %+v %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "a/b/c/d", "-x", "air/@12", "UPPER CASE"} {
		if _, err := ParseAddress(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestRefMatchesID(t *testing.T) {
	if !RefMatchesID("@4e0d49bb", "4e0d49bb-73f7-403a") || RefMatchesID("@ffff0000", "4e0d49bb") {
		t.Fatal("ref matching")
	}
}

func TestAdvances(t *testing.T) {
	if !Advances(StSent, StDelivered) || Advances(StDelivered, StSent) || !Advances(StExpired, StReplied) || Advances(StReplied, StFailed) {
		t.Fatal("status ordering")
	}
}

func TestWrap(t *testing.T) {
	e := &Envelope{ID: "msg_1", Kind: KindPrompt, From: Party{Login: "u", Machine: "m", Session: "s"}, WantReply: true, Body: "hi"}
	w := Wrap(e)
	if w == "" || !contains(w, `reply="requested"`) || !contains(w, "hi") {
		t.Fatal(w)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || index(s, sub) >= 0)
}
func index(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
