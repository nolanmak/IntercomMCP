package main

import (
	"reflect"
	"testing"
)

func TestProbeCommands(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"agent", "whoami"}, []string{"whoami"}},
		{[]string{"agent", "send", "probe text"}, []string{"send", "probe text"}},
		{[]string{"agent", "send"}, nil},
		{[]string{"agent", "whoami", "extra"}, nil},
		{[]string{"send", "probe text"}, nil},
	} {
		if got := probeCommand(tc.args); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("probeCommand(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}
